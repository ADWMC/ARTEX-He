package pluginrt

import (
	"context"
	"slices"
	"testing"
)

func TestWaterfallDeterministicOrderAndPanicFailOpen(t *testing.T) {
	rt := New()
	key := HookKey[[]string]{Name: "test.order"}

	_ = rt.Register(Manifest{
		ID: "b-plugin",
		Apply: func(c *Ctx) error {
			RegisterWaterfall(c, key, 10, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "b"))
			})
			return nil
		},
	})
	_ = rt.Register(Manifest{
		ID: "a-plugin",
		Apply: func(c *Ctx) error {
			RegisterWaterfall(c, key, 10, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "a"))
			})
			return nil
		},
	})
	_ = rt.Register(Manifest{
		ID: "c-panic",
		Apply: func(c *Ctx) error {
			RegisterWaterfall(c, key, 15, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				panic("hook blew up")
			})
			return nil
		},
	})
	_ = rt.Register(Manifest{
		ID: "d-after",
		Apply: func(c *Ctx) error {
			RegisterWaterfall(c, key, 20, func(ctx context.Context, v []string, next Next[[]string]) ([]string, error) {
				return next(ctx, append(v, "d"))
			})
			return nil
		},
	})

	rt.Reconcile(context.Background(), map[string]bool{
		"b-plugin": true,
		"a-plugin": true,
		"c-panic":  true,
		"d-after":  true,
	}, nil, false)

	got, err := RunWaterfall(rt, context.Background(), GlobalScope, key, nil)
	if err != nil {
		t.Fatalf("expected fail-open nil err, got %v", err)
	}
	if !slices.Equal(got, []string{"a", "b", "d"}) {
		t.Fatalf("expected deterministic [a b d], got %v", got)
	}
	if rt.TraceBuffer().ErrorCount("c-panic") != 1 {
		t.Fatalf("expected 1 error trace for c-panic, got %d", rt.TraceBuffer().ErrorCount("c-panic"))
	}
}

func TestRunWaterfallFastPathNilAndDisabled(t *testing.T) {
	key := HookKey[string]{Name: "test.empty"}
	if got, err := RunWaterfall(nil, context.Background(), GlobalScope, key, "orig"); err != nil || got != "orig" {
		t.Fatalf("nil runtime altered value: %q %v", got, err)
	}

	rt := New()
	if got, err := RunWaterfall(rt, context.Background(), GlobalScope, key, "orig"); err != nil || got != "orig" {
		t.Fatalf("empty runtime altered value: %q %v", got, err)
	}
}
