package cachebreak

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/pluginrt"
)

func TestCacheBreakDetectsToolChangeAndRatioDrop(t *testing.T) {
	rt := pluginrt.New()
	if err := rt.Register(Manifest()); err != nil {
		t.Fatalf("register: %v", err)
	}
	rt.Reconcile(context.Background(), map[string]bool{PluginID: true}, nil, false)

	ctx := context.Background()
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMRequest, pluginrt.LLMRequestDraft{
		SessionID:        "s1",
		SystemPrefix:     "stable prefix",
		ToolDescriptions: map[string]string{"report_finding": "desc v1"},
	})
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
		SessionID:   "s1",
		InputTokens: 10000,
		CacheRead:   8000,
	})

	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMRequest, pluginrt.LLMRequestDraft{
		SessionID:        "s1",
		SystemPrefix:     "stable prefix",
		ToolDescriptions: map[string]string{"report_finding": "desc v2"},
	})
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
		SessionID:   "s1",
		InputTokens: 10000,
		CacheRead:   1000,
	})

	traces := rt.TraceBuffer().Query(pluginrt.TraceFilter{PluginID: PluginID})
	if len(traces) < 2 {
		t.Fatalf("expected request drift and response drop traces, got %d: %+v", len(traces), traces)
	}
	if !strings.Contains(traces[0].Summary, "report_finding") || !strings.Contains(traces[0].Summary, "dropped") {
		t.Fatalf("expected drop trace attributing report_finding, got %q", traces[0].Summary)
	}

	// Moderate crash (98% -> 56%, as seen in live tool-mutation tests) must alert under default 0.7 threshold.
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
		SessionID:   "s2",
		InputTokens: 10000,
		CacheRead:   9800,
	})
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.GlobalScope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
		SessionID:   "s2",
		InputTokens: 10000,
		CacheRead:   5600,
	})
	s2Traces := rt.TraceBuffer().Query(pluginrt.TraceFilter{PluginID: PluginID})
	if !strings.Contains(s2Traces[0].Summary, "98% -> 56%") {
		t.Fatalf("expected 98%% -> 56%% drop alert under default 0.7 ratio, got %q", s2Traces[0].Summary)
	}
}
