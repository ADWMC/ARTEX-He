package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// CompactModeEnv selects the context compaction implementation:
//   - "" / "norma": built-in Norma compaction (default)
//   - "v2": hysteresis tool-result pruning + prefix-reusing 8-section summary
const CompactModeEnv = "ARTEX_COMPACT_MODE"

const (
	compactV2TriggerRatio  = 0.80
	compactV2TargetRatio   = 0.60
	compactV2PruneMinChars = 8192
	compactV2PruneHead     = 4096
	compactV2PruneTail     = 1024
	compactV2KeepRecent    = 8
	compactV2MaxSnapshots  = 256
	compactV2PruneMarker   = "\n\n[... tool result middle pruned ...]\n\n"
)

// compactV2Enabled reports whether ARTEX_COMPACT_MODE=v2 is active.
func compactV2Enabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(CompactModeEnv)), "v2")
}

// parentPrefixSnapshot stores the most recent System/DynamicBoundary/Tools
// prefix per session so CompactV2 replays the exact cached prefix.
type parentPrefixSnapshot struct {
	system          []string
	dynamicBoundary int
	tools           []llm.ToolSchema
}

var (
	parentPrefixMu    sync.Mutex
	parentPrefixBySID = map[string]parentPrefixSnapshot{}
	parentPrefixOrder []string
)

func recordParentPrefixSnapshot(sid string, req llm.CompletionRequest) {
	if sid == "" || !compactV2Enabled() {
		return
	}
	snap := parentPrefixSnapshot{
		system:          slices.Clone(req.System),
		dynamicBoundary: req.DynamicBoundary,
		tools:           slices.Clone(req.Tools),
	}
	parentPrefixMu.Lock()
	if _, exists := parentPrefixBySID[sid]; !exists {
		if len(parentPrefixOrder) >= compactV2MaxSnapshots {
			evict := parentPrefixOrder[0]
			parentPrefixOrder = parentPrefixOrder[1:]
			delete(parentPrefixBySID, evict)
		}
		parentPrefixOrder = append(parentPrefixOrder, sid)
	}
	parentPrefixBySID[sid] = snap
	parentPrefixMu.Unlock()
}

func loadParentPrefixSnapshot(sid string) (parentPrefixSnapshot, bool) {
	if sid == "" {
		return parentPrefixSnapshot{}, false
	}
	parentPrefixMu.Lock()
	defer parentPrefixMu.Unlock()
	snap, ok := parentPrefixBySID[sid]
	return snap, ok
}

// CompactV2 implements harness.Compactor with:
//  1. Hysteresis tool-result pruning (never mutates history below triggerTokens).
//  2. Prefix-reusing LLM compaction (replays parent System/DynamicBoundary/Tools).
//  3. Pentest-specific 8-section summary with <analysis> stripping and dedup rules.
type CompactV2 struct {
	prov          llm.Provider
	sessionID     string
	triggerTokens int
	targetTokens  int
	keepRecent    int
	maxTokens     int
	onWarn        func(string)
}

// NewCompactV2 creates a CompactV2 compactor sized to contextWindow tokens.
func NewCompactV2(prov llm.Provider, sessionID string, contextWindow int, onWarn func(string)) *CompactV2 {
	if contextWindow <= 0 {
		contextWindow = defaultWindowK * 1000
	}
	return &CompactV2{
		prov:          prov,
		sessionID:     sessionID,
		triggerTokens: int(float64(contextWindow) * compactV2TriggerRatio),
		targetTokens:  int(float64(contextWindow) * compactV2TargetRatio),
		keepRecent:    compactV2KeepRecent,
		maxTokens:     compactionMaxTokens,
		onWarn:        onWarn,
	}
}

// enableCompactV2 attaches CompactV2 to opts when ARTEX_COMPACT_MODE=v2 and no
// custom Compactor (such as noa) is already installed.
func enableCompactV2(opts *agentcore.Options, prov llm.Provider, sessionID string, contextWindow int, onWarn func(string)) {
	if opts == nil || opts.Compactor != nil || !compactV2Enabled() || prov == nil {
		return
	}
	opts.Compactor = NewCompactV2(prov, sessionID, contextWindow, onWarn)
	opts.Compaction = nil
}

// Pre leaves msgs untouched below triggerTokens so rolling prefix caches stay intact.
// Once triggered, it applies hysteresis head+tail pruning first and only invokes the
// LLM summarizer if pressure remains above targetTokens.
func (c *CompactV2) Pre(ctx context.Context, msgs []llm.Message, lastInputTokens int) []llm.Message {
	if len(msgs) <= c.keepRecent {
		return msgs
	}
	est := lastInputTokens
	if est <= 0 {
		est = estimateMessagesTokens(msgs)
	}
	if est < c.triggerTokens {
		return msgs
	}
	pruned, changed := pruneToolResultsHysteresis(msgs, c.keepRecent)
	if changed && estimateMessagesTokens(pruned) <= c.targetTokens {
		return pruned
	}
	out, ok := c.summarize(ctx, pruned)
	if !ok {
		if changed {
			return pruned
		}
		return msgs
	}
	return out
}

// Reactive runs compaction after a provider context-overflow error.
func (c *CompactV2) Reactive(ctx context.Context, msgs []llm.Message) ([]llm.Message, bool) {
	if len(msgs) == 0 {
		return msgs, false
	}
	pruned, prunedOK := pruneToolResultsHysteresis(msgs, max(2, c.keepRecent/2))
	if prunedOK && estimateMessagesTokens(pruned) <= c.targetTokens {
		return pruned, true
	}
	out, ok := c.summarize(ctx, pruned)
	if !ok {
		return pruned, prunedOK
	}
	return out, true
}

// IsOverflow recognizes common provider context-length errors.
func (c *CompactV2) IsOverflow(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "context length") ||
		strings.Contains(s, "context_length_exceeded") ||
		strings.Contains(s, "maximum context") ||
		strings.Contains(s, "too many tokens") ||
		strings.Contains(s, "prompt is too long")
}

func (c *CompactV2) summarize(ctx context.Context, msgs []llm.Message) ([]llm.Message, bool) {
	if c.prov == nil {
		return msgs, false
	}
	cut := safeCompactCutpoint(msgs, c.keepRecent)
	if cut <= 0 {
		return msgs, false
	}
	prefix := msgs[:cut]
	tail := msgs[cut:]

	sid := c.sessionID
	if sid == "" {
		sid = transcript.SessionIDFrom(ctx)
	}
	req := llm.CompletionRequest{
		Messages:  append(slices.Clone(prefix), llm.UserText(compactV2Instruction)),
		MaxTokens: c.maxTokens,
		Thinking:  "disabled",
	}
	if snap, ok := loadParentPrefixSnapshot(sid); ok {
		req.System = snap.system
		req.DynamicBoundary = snap.dynamicBoundary
		req.Tools = snap.tools
	} else {
		req.System = []string{compactV2FallbackSystem}
	}

	msg, _, _, err := c.prov.Complete(ctx, req)
	if err != nil {
		c.warn(fmt.Sprintf("compact-v2 summarization failed, keeping history: %v", err))
		return msgs, false
	}
	summary := extractSummaryBlock(msg.Text())
	if strings.TrimSpace(summary) == "" {
		c.warn("compact-v2 returned empty summary, keeping history")
		return msgs, false
	}
	out := make([]llm.Message, 0, 1+len(tail))
	out = append(out, llm.UserText("<compacted-summary>\n"+summary+"\n</compacted-summary>"))
	out = append(out, tail...)
	return out, true
}

func (c *CompactV2) warn(msg string) {
	if c.onWarn != nil {
		c.onWarn(msg)
		return
	}
	slog.Warn("[compact-v2] " + msg)
}

// pruneToolResultsHysteresis trims oversized tool_result text blocks older than
// keepRecent down to head+marker+tail without touching recent turns.
func pruneToolResultsHysteresis(msgs []llm.Message, keepRecent int) ([]llm.Message, bool) {
	cutoff := len(msgs) - keepRecent
	if cutoff <= 0 {
		return msgs, false
	}
	var (
		out     []llm.Message
		changed bool
	)
	for i := range cutoff {
		m := msgs[i]
		var newBlocks []llm.ContentBlock
		msgChanged := false
		for j, b := range m.Content {
			if b.Type != llm.BlockToolResult {
				continue
			}
			for k, inner := range b.Content {
				if inner.Type != llm.BlockText || len(inner.Text) <= compactV2PruneMinChars {
					continue
				}
				if !msgChanged {
					newBlocks = slices.Clone(m.Content)
					msgChanged = true
				}
				innerCopy := slices.Clone(newBlocks[j].Content)
				innerCopy[k].Text = pruneMiddle(inner.Text)
				newBlocks[j].Content = innerCopy
			}
		}
		if msgChanged {
			if !changed {
				out = slices.Clone(msgs)
				changed = true
			}
			out[i] = llm.Message{Role: m.Role, Content: newBlocks}
		}
	}
	if !changed {
		return msgs, false
	}
	return out, true
}

func pruneMiddle(s string) string {
	if len(s) <= compactV2PruneHead+compactV2PruneTail+len(compactV2PruneMarker) {
		return s
	}
	return s[:compactV2PruneHead] + compactV2PruneMarker + s[len(s)-compactV2PruneTail:]
}

// safeCompactCutpoint returns the latest index <= len(msgs)-keepRecent where no
// tool_use block is left unpaired without its matching tool_result.
func safeCompactCutpoint(msgs []llm.Message, keepRecent int) int {
	target := len(msgs) - keepRecent
	if target <= 0 {
		return 0
	}
	for cut := target; cut > 0; cut-- {
		if !hasOpenToolCall(msgs[:cut]) {
			return cut
		}
	}
	return 0
}

func hasOpenToolCall(prefix []llm.Message) bool {
	open := map[string]bool{}
	for _, m := range prefix {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolUse:
				if b.ID != "" {
					open[b.ID] = true
				}
			case llm.BlockToolResult:
				delete(open, b.ToolUseID)
			}
		}
	}
	return len(open) > 0
}

func estimateMessagesTokens(msgs []llm.Message) int {
	chars := 0
	for _, m := range msgs {
		for _, b := range m.Content {
			chars += len(b.Text) + len(b.Thinking) + len(b.Input)
			for _, inner := range b.Content {
				chars += len(inner.Text)
			}
		}
	}
	return chars / 4
}

var (
	analysisBlockRe = regexp.MustCompile(`(?is)<analysis>.*?</analysis>`)
	summaryBlockRe  = regexp.MustCompile(`(?is)<summary>(.*?)</summary>`)
)

// extractSummaryBlock strips internal <analysis> scratchpad text (including
// unclosed <analysis> blocks truncated by max_tokens) and extracts the
// <summary> body when present.
func extractSummaryBlock(raw string) string {
	cleaned := analysisBlockRe.ReplaceAllString(raw, "")
	if idx := strings.Index(strings.ToLower(cleaned), "<analysis>"); idx >= 0 {
		// Truncated mid-<analysis>: discard the unclosed scratchpad rather than
		// injecting partial reasoning into compacted history.
		cleaned = cleaned[:idx]
	}
	if m := summaryBlockRe.FindStringSubmatch(cleaned); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(cleaned)
}

const compactV2FallbackSystem = "Summarize the authorized penetration testing session accurately. Do not call tools."

const compactV2Instruction = `CRITICAL: Do NOT call any tools and do NOT continue the task. Respond with text only.

First write a brief <analysis>...</analysis> verifying timeline, exact URLs, credentials, and dead ends. It will be stripped automatically.
Then write <summary>...</summary> using EXACTLY these 8 sections (write "(none)" if empty; never omit a section). If a previous <compacted-summary> appears above, do NOT copy it verbatim—keep facts that remain true, drop obsolete items, and merge new progress:

## Primary Goal and Scope
## Target Surface and Exact Facts
## Confirmed Findings and Evidence
## Dead Ends and Failed Attempts
## Tooling Errors and Workarounds
## Pending Work
## Current Work
## Next Step`
