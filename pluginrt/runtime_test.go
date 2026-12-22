package pluginrt

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestReconcileLifecycleDependenciesAndLIFODispose(t *testing.T) {
	rt := New()
	var events []string

	if err := rt.Register(Manifest{
		ID:       "base",
		API:      "^1",
		Provides: []string{"svc.base"},
		Apply: func(c *Ctx) error {
			events = append(events, "apply:base")
			if err := c.Provide("svc.base", "v1"); err != nil {
				return err
			}
			c.OnDispose(func() { events = append(events, "dispose:base") })
			return nil
		},
	}); err != nil {
		t.Fatalf("register base: %v", err)
	}
	if err := rt.Register(Manifest{
		ID:       "consumer",
		API:      "^1",
		Requires: []string{"svc.base"},
		Apply: func(c *Ctx) error {
			if v, ok := c.Service("svc.base"); !ok || v != "v1" {
				t.Fatalf("expected svc.base=v1, got %v %v", v, ok)
			}
			events = append(events, "apply:consumer")
			c.OnDispose(func() { events = append(events, "dispose:consumer") })
			return nil
		},
	}); err != nil {
		t.Fatalf("register consumer: %v", err)
	}

	ctx := context.Background()
	rt.Reconcile(ctx, map[string]bool{"base": true, "consumer": true}, nil, false)
	if !slices.Equal(events, []string{"apply:base", "apply:consumer"}) {
		t.Fatalf("unexpected apply order: %v", events)
	}

	// Disabling base must cascade-dispose consumer first (LIFO).
	events = nil
	rt.Reconcile(ctx, map[string]bool{"base": false, "consumer": true}, nil, false)
	if !slices.Equal(events, []string{"dispose:consumer", "dispose:base"}) {
		t.Fatalf("expected LIFO cascade dispose, got %v", events)
	}
	st, _ := rt.StatusOf("consumer")
	if st.State != StatePending || !slices.Equal(st.Missing, []string{"svc.base"}) {
		t.Fatalf("expected consumer pending on svc.base, got state=%s missing=%v", st.State, st.Missing)
	}
}

func TestReconcilePanicIsolationAndRollback(t *testing.T) {
	rt := New()
	rolledBack := false

	_ = rt.Register(Manifest{
		ID: "bad",
		Apply: func(c *Ctx) error {
			c.OnDispose(func() { rolledBack = true })
			panic("boom")
		},
	})
	_ = rt.Register(Manifest{
		ID: "good",
		Apply: func(c *Ctx) error {
			return nil
		},
	})

	rt.Reconcile(context.Background(), map[string]bool{"bad": true, "good": true}, nil, false)
	if !rolledBack {
		t.Fatal("expected panicking plugin's registered OnDispose to roll back")
	}
	badSt, _ := rt.StatusOf("bad")
	if badSt.State != StateFailed {
		t.Fatalf("expected bad=failed, got %s", badSt.State)
	}
	goodSt, _ := rt.StatusOf("good")
	if goodSt.State != StateActive {
		t.Fatalf("expected good=active despite bad panic, got %s", goodSt.State)
	}
}

func TestReconcileSafeModeAndEnvKillSwitch(t *testing.T) {
	rt := New()
	_ = rt.Register(Manifest{ID: "essential", Essential: true, Apply: func(*Ctx) error { return nil }})
	_ = rt.Register(Manifest{ID: "optional", Apply: func(*Ctx) error { return nil }})

	ctx := context.Background()
	rt.Reconcile(ctx, map[string]bool{"essential": true, "optional": true}, nil, true)
	if st, _ := rt.StatusOf("optional"); st.State != StateOff {
		t.Fatalf("expected optional off in safeMode, got %s", st.State)
	}
	if st, _ := rt.StatusOf("essential"); st.State != StateActive {
		t.Fatalf("expected essential active in safeMode, got %s", st.State)
	}

	t.Setenv(EnvDisable, "off")
	rt.Reconcile(ctx, map[string]bool{"essential": true, "optional": true}, nil, false)
	if st, _ := rt.StatusOf("optional"); st.State != StateOff {
		t.Fatalf("expected optional off when ARTEX_PLUGINS=off, got %s", st.State)
	}
}

func TestCheckInUseGuard(t *testing.T) {
	rt := New()
	_ = rt.Register(Manifest{
		ID:    "busy",
		InUse: func(context.Context) (int, error) { return 2, nil },
		Apply: func(*Ctx) error { return nil },
	})
	_ = rt.Register(Manifest{
		ID:    "errcheck",
		InUse: func(context.Context) (int, error) { return 0, errors.New("db unavailable") },
		Apply: func(*Ctx) error { return nil },
	})
	rt.Reconcile(context.Background(), map[string]bool{"busy": true, "errcheck": true}, nil, false)

	n, err := rt.CheckInUse(context.Background(), "busy")
	if err != nil || n != 2 {
		t.Fatalf("expected (2, nil), got (%d, %v)", n, err)
	}
	if _, err := rt.CheckInUse(context.Background(), "errcheck"); !errors.Is(err, ErrPluginInUse) {
		t.Fatalf("expected ErrPluginInUse on InUse query error, got %v", err)
	}
}

func TestIncompatibleAPIRejected(t *testing.T) {
	rt := New()
	_ = rt.Register(Manifest{ID: "future", API: "^2", Apply: func(*Ctx) error { return nil }})
	rt.Reconcile(context.Background(), map[string]bool{"future": true}, nil, false)
	st, _ := rt.StatusOf("future")
	if st.State != StateFailed {
		t.Fatalf("expected failed on incompatible API, got %s", st.State)
	}
}
