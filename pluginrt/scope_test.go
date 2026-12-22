package pluginrt

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestScopeCycleDetection(t *testing.T) {
	rt := New()
	a := TaskScope(1)
	b := SessionScope("s1")
	c := SessionScope("s2")

	if err := rt.BindScopeParent(b, a); err != nil {
		t.Fatalf("bind b->a: %v", err)
	}
	if err := rt.BindScopeParent(c, b); err != nil {
		t.Fatalf("bind c->b: %v", err)
	}
	if err := rt.BindScopeParent(a, c); !errors.Is(err, ErrScopeCycle) {
		t.Fatalf("expected ErrScopeCycle for a->c, got %v", err)
	}
	if err := rt.BindScopeParent(a, a); !errors.Is(err, ErrScopeCycle) {
		t.Fatalf("expected ErrScopeCycle for self-loop, got %v", err)
	}
	if err := rt.BindScopeParent(GlobalScope, a); !errors.Is(err, ErrScopeCycle) {
		t.Fatalf("expected ErrScopeCycle for global parent, got %v", err)
	}
}

func TestScopeInheritanceAndUnbind(t *testing.T) {
	rt := New()
	task := TaskScope(42)
	sess := SessionScope("sess-42")
	_ = rt.BindScopeParent(sess, task)

	key := HookKey[[]string]{Name: "test.trace"}
	_ = rt.Register(Manifest{
		ID: "scoper",
		Apply: func(c *Ctx) error {
			RegisterWaterfall(c, key, 10, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "global"))
			})
			RegisterWaterfall(c.WithScope(task), key, 20, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "task"))
			})
			RegisterWaterfall(c.WithScope(sess), key, 30, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "session"))
			})
			return nil
		},
	})
	rt.Reconcile(context.Background(), map[string]bool{"scoper": true}, nil, false)

	got, err := RunWaterfall(rt, context.Background(), sess, key, nil)
	if err != nil {
		t.Fatalf("RunWaterfall: %v", err)
	}
	if !slices.Equal(got, []string{"global", "task", "session"}) {
		t.Fatalf("unexpected inheritance order: %v", got)
	}

	rt.UnbindScope(sess)
	got, err = RunWaterfall(rt, context.Background(), sess, key, nil)
	if err != nil {
		t.Fatalf("RunWaterfall after unbind: %v", err)
	}
	if !slices.Equal(got, []string{"global", "session"}) {
		t.Fatalf("expected task scope removed after UnbindScope, got %v", got)
	}
}
