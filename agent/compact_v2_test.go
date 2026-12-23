package agent

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

type captureCompactProvider struct {
	lastReq llm.CompletionRequest
	reply   string
	err     error
	calls   int
}

func (c *captureCompactProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	c.calls++
	c.lastReq = req
	if c.err != nil {
		return llm.Message{}, "", llm.Usage{}, c.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(c.reply)}}, "end_turn", llm.Usage{}, nil
}

func (c *captureCompactProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func TestCompactV2BelowTriggerLeavesMessagesUntouched(t *testing.T) {
	prov := &captureCompactProvider{}
	c := NewCompactV2(prov, "sess-below", 10000, nil)
	big := strings.Repeat("A", compactV2PruneMinChars+500)
	msgs := make([]llm.Message, 10)
	msgs[0] = llm.UserText("start")
	msgs[1] = llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("t1", big, false)}}
	for i := 2; i < 10; i++ {
		msgs[i] = llm.UserText("msg")
	}

	got := c.Pre(context.Background(), msgs, 1000)
	if prov.calls != 0 {
		t.Fatalf("expected 0 LLM calls below trigger, got %d", prov.calls)
	}
	if len(got[1].Content[0].Content[0].Text) != len(big) {
		t.Fatal("below trigger must never prune history (protects prefix cache)")
	}
}

func TestCompactV2HysteresisPrunesWithoutCallingLLM(t *testing.T) {
	prov := &captureCompactProvider{}
	c := NewCompactV2(prov, "sess-prune", 10000, nil)
	big := strings.Repeat("B", compactV2PruneMinChars+4000)
	msgs := make([]llm.Message, 10)
	msgs[0] = llm.UserText("start")
	msgs[1] = llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("t1", big, false)}}
	for i := 2; i < 10; i++ {
		msgs[i] = llm.UserText("msg")
	}

	got := c.Pre(context.Background(), msgs, 8500)
	if prov.calls != 0 {
		t.Fatalf("expected pruning alone to skip LLM call, got %d", prov.calls)
	}
	prunedText := got[1].Content[0].Content[0].Text
	if !strings.Contains(prunedText, "[... tool result middle pruned ...]") {
		t.Fatalf("expected middle-prune marker, got len=%d", len(prunedText))
	}
	if len(prunedText) >= len(big) {
		t.Fatalf("expected pruned len < %d, got %d", len(big), len(prunedText))
	}
}

func TestCompactV2ReplaysParentPrefixStripsAnalysisAndFailsSafe(t *testing.T) {
	t.Setenv(CompactModeEnv, "v2")
	sid := "sess-prefix-reuse-test"
	wantSystem := []string{"static-sys", "dyn-tail"}
	wantTools := []llm.ToolSchema{{Name: "Bash", Description: "run"}}
	recordParentPrefixSnapshot(sid, llm.CompletionRequest{
		System:          wantSystem,
		DynamicBoundary: 1,
		Tools:           wantTools,
	})

	prov := &captureCompactProvider{
		reply: "<analysis>scratchpad secret reasoning</analysis>\n<summary>\n## Primary Goal and Scope\ntest goal\n</summary>",
	}
	c := NewCompactV2(prov, sid, 4000, nil)
	c.keepRecent = 2

	msgs := []llm.Message{
		llm.UserText("goal"),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "u1", Name: "Bash"}}},
		{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("u1", "ok", false)}},
		llm.UserText("recent-1"),
		llm.UserText("recent-2"),
	}

	got := c.Pre(context.Background(), msgs, 5000)
	if prov.calls != 1 {
		t.Fatalf("expected 1 summary call, got %d", prov.calls)
	}
	if prov.lastReq.Thinking != "disabled" || prov.lastReq.DynamicBoundary != 1 || !slices.Equal(prov.lastReq.System, wantSystem) || len(prov.lastReq.Tools) != 1 {
		t.Fatalf("summary call did not replay parent prefix: %+v", prov.lastReq)
	}
	summaryText := got[0].Text()
	if strings.Contains(summaryText, "scratchpad") || !strings.Contains(summaryText, "## Primary Goal and Scope") {
		t.Fatalf("expected <analysis> stripped and <summary> kept, got %q", summaryText)
	}
	if len(got) != 3 || got[1].Text() != "recent-1" || got[2].Text() != "recent-2" {
		t.Fatalf("unexpected tail preservation: %+v", got)
	}

	// Failure must return original history untouched.
	prov.err = errors.New("boom")
	orig := c.Pre(context.Background(), msgs, 5000)
	if len(orig) != len(msgs) {
		t.Fatalf("expected original history on LLM error, got len=%d want=%d", len(orig), len(msgs))
	}
}

func TestExtractSummaryBlockRejectsUnclosedAnalysis(t *testing.T) {
	if got := extractSummaryBlock("<analysis>truncated scratchpad without close"); got != "" {
		t.Fatalf("expected empty summary for unclosed <analysis>, got %q", got)
	}
	if got := extractSummaryBlock("<analysis>ok</analysis>\n<summary>clean</summary>"); got != "clean" {
		t.Fatalf("expected extracted summary, got %q", got)
	}
}
