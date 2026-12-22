package findingdedup

import (
	"context"
	"slices"
	"testing"

	"github.com/Autumn-27/artex/pluginrt"
)

func TestFindingDedupTagAndSuppressModes(t *testing.T) {
	ctx := context.Background()
	first := pluginrt.FindingDraft{TaskID: 1, VulnClass: "XSS", Name: "Reflected XSS #1", Endpoint: "https://example.com/search?q=1", Parameter: "q"}
	second := pluginrt.FindingDraft{TaskID: 1, VulnClass: "xss", Name: "Reflected XSS #2", Endpoint: "https://EXAMPLE.COM/search?q=2", Parameter: "Q"}
	otherTask := pluginrt.FindingDraft{TaskID: 2, VulnClass: "xss", Name: "Task 2 XSS", Endpoint: "https://example.com/search", Parameter: "q"}

	// Default mode = tag (never silently drops findings).
	rt := pluginrt.New()
	_ = rt.Register(Manifest())
	rt.Reconcile(ctx, map[string]bool{PluginID: true}, nil, false)

	got1, _ := pluginrt.RunWaterfall(rt, ctx, pluginrt.TaskScope(1), pluginrt.HookFindingRecord, first)
	if got1.Suppress || slices.Contains(got1.Tags, "duplicate") {
		t.Fatalf("first finding must pass untouched, got %+v", got1)
	}
	got2, _ := pluginrt.RunWaterfall(rt, ctx, pluginrt.TaskScope(1), pluginrt.HookFindingRecord, second)
	if got2.Suppress || !slices.Contains(got2.Tags, "duplicate") {
		t.Fatalf("expected duplicate tag on second finding, got %+v", got2)
	}
	gotOther, _ := pluginrt.RunWaterfall(rt, ctx, pluginrt.TaskScope(2), pluginrt.HookFindingRecord, otherTask)
	if slices.Contains(gotOther.Tags, "duplicate") {
		t.Fatalf("different task must not collide, got %+v", gotOther)
	}

	// Suppress mode blocks duplicates cleanly.
	rt.Reconcile(ctx, map[string]bool{PluginID: true}, map[string]map[string]any{
		PluginID: {"mode": "suppress"},
	}, false)
	_, _ = pluginrt.RunWaterfall(rt, ctx, pluginrt.TaskScope(1), pluginrt.HookFindingRecord, first)
	suppressed, _ := pluginrt.RunWaterfall(rt, ctx, pluginrt.TaskScope(1), pluginrt.HookFindingRecord, second)
	if !suppressed.Suppress || suppressed.SuppressNote == "" {
		t.Fatalf("expected duplicate suppressed in suppress mode, got %+v", suppressed)
	}
}
