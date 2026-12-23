package agent

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/pluginrt"
	"github.com/Autumn-27/artex/plugins/cachebreak"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

type usageScriptProvider struct {
	usages []llm.Usage
	idx    int
}

func (u *usageScriptProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	us := u.usages[u.idx]
	u.idx++
	return llm.Message{}, "end_turn", us, nil
}

func (u *usageScriptProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	us := u.usages[u.idx]
	u.idx++
	return func(yield func(llm.StreamEvent, error) bool) {
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: us}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: us}, nil)
	}
}

func TestPluginProviderDrivesCacheBreakDetection(t *testing.T) {
	rt := pluginrt.New()
	if err := rt.Register(cachebreak.Manifest()); err != nil {
		t.Fatalf("register cachebreak: %v", err)
	}
	rt.Reconcile(context.Background(), map[string]bool{cachebreak.PluginID: true}, nil, false)
	SetPluginRuntime(rt)
	t.Cleanup(func() { SetPluginRuntime(nil) })

	prov := wrapProviderPlugins(&usageScriptProvider{
		usages: []llm.Usage{
			{InputTokens: 10000, CacheReadTokens: 9000},
			{InputTokens: 10000, CacheReadTokens: 1000},
		},
	}, "test-model")

	ctx := transcript.WithSessionID(context.Background(), "sess-cb-1")
	_, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
		System:          []string{"stable prefix", "volatile tail"},
		DynamicBoundary: 1,
		Tools:           []llm.ToolSchema{{Name: "Bash", Description: "v1"}},
	})
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	for _, err := range prov.Stream(ctx, llm.CompletionRequest{
		System:          []string{"stable prefix", "volatile tail 2"},
		DynamicBoundary: 1,
		Tools:           []llm.ToolSchema{{Name: "Bash", Description: "v2"}},
	}) {
		if err != nil {
			t.Fatalf("turn 2 stream: %v", err)
		}
	}

	traces := rt.TraceBuffer().Query(pluginrt.TraceFilter{PluginID: cachebreak.PluginID})
	if len(traces) < 2 {
		t.Fatalf("expected drift + drop traces, got %d: %+v", len(traces), traces)
	}
	if !strings.Contains(traces[0].Summary, "Bash") || !strings.Contains(traces[0].Summary, "dropped") {
		t.Fatalf("expected Bash cache-drop attribution, got %q", traces[0].Summary)
	}
}
