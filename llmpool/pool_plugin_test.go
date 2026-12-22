package llmpool

import (
	"context"
	"testing"

	"github.com/Autumn-27/artex/pluginrt"
	"github.com/Autumn-27/norma/llm"
)

func TestPoolRouteSelectPluginInvariants(t *testing.T) {
	t.Cleanup(func() { SetPluginRuntime(nil) })

	m1 := &Member{ID: 1, Name: "p1", Model: "m1", Rank: 100}
	m2 := &Member{ID: 2, Name: "p2", Model: "m2", Rank: 50}
	pool := New([]*Member{m1, m2}, nil)

	// Plugin reverses order and tries to inject unknown ID 999 -> only eligible IDs pass in new order.
	rt := pluginrt.New()
	_ = rt.Register(pluginrt.Manifest{
		ID: "reverse",
		Apply: func(c *pluginrt.Ctx) error {
			pluginrt.RegisterWaterfall(c, pluginrt.HookRouteSelect, 10, func(ctx context.Context, sel pluginrt.RouteSelection, next pluginrt.Next[pluginrt.RouteSelection]) (pluginrt.RouteSelection, error) {
				sel.Candidates = []pluginrt.RouteCandidate{
					{ID: 999, Name: "injected"},
					{ID: 2, Name: "p2"},
					{ID: 1, Name: "p1"},
				}
				return next(ctx, sel)
			})
			return nil
		},
	})
	rt.Reconcile(context.Background(), map[string]bool{"reverse": true}, nil, false)
	SetPluginRuntime(rt)

	got := pool.order(llm.CompletionRequest{})
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 1 {
		t.Fatalf("expected [2 1] without injected ID, got %+v", got)
	}

	// Plugin returning empty list must still fall back to head member.
	rtEmpty := pluginrt.New()
	_ = rtEmpty.Register(pluginrt.Manifest{
		ID: "drop-all",
		Apply: func(c *pluginrt.Ctx) error {
			pluginrt.RegisterWaterfall(c, pluginrt.HookRouteSelect, 10, func(ctx context.Context, sel pluginrt.RouteSelection, next pluginrt.Next[pluginrt.RouteSelection]) (pluginrt.RouteSelection, error) {
				sel.Candidates = nil
				return sel, nil
			})
			return nil
		},
	})
	rtEmpty.Reconcile(context.Background(), map[string]bool{"drop-all": true}, nil, false)
	SetPluginRuntime(rtEmpty)

	fallback := pool.order(llm.CompletionRequest{})
	if len(fallback) != 1 || fallback[0].ID != 1 {
		t.Fatalf("expected fallback [1], got %+v", fallback)
	}
}
