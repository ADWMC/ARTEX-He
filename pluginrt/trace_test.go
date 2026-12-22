package pluginrt

import (
	"strings"
	"testing"
)

func TestTraceRedactionTruncationAndRingWrap(t *testing.T) {
	buf := NewTraceBuffer(2)
	buf.Record(TraceEntry{
		PluginID:      "p1",
		Hook:          "llm.request",
		Outcome:       TraceError,
		BeforeExcerpt: "Authorization: Bearer super-secret-token\napi_key=sk-123456\n-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----",
	})
	buf.Record(TraceEntry{
		PluginID:      "p2",
		Hook:          "llm.response",
		Outcome:       TraceModified,
		AfterExcerpt:  strings.Repeat("x", MaxTraceExcerptBytes+50),
	})
	buf.Record(TraceEntry{
		PluginID: "p1",
		Hook:     "tool.post_use",
		Outcome:  TraceTimeout,
		Summary:  "cookie: session=abcdef",
	})

	all := buf.Query(TraceFilter{})
	if len(all) != 2 {
		t.Fatalf("expected ring wrap to cap at 2, got %d", len(all))
	}
	if all[0].PluginID != "p1" || !strings.Contains(all[0].Summary, RedactedMarker) || strings.Contains(all[0].Summary, "abcdef") {
		t.Fatalf("expected newest entry redacted, got %+v", all[0])
	}
	if !strings.HasSuffix(all[1].AfterExcerpt, "...[truncated]") {
		t.Fatalf("expected long excerpt truncated, got len=%d", len(all[1].AfterExcerpt))
	}
	if buf.ErrorCount("p1") != 2 {
		t.Fatalf("expected error count 2 for p1, got %d", buf.ErrorCount("p1"))
	}

	redacted := RedactExcerpt("Authorization: Bearer tok123\napi_key=sk-999\n-----BEGIN PRIVATE KEY-----\nsecret\n-----END PRIVATE KEY-----")
	for _, leaked := range []string{"tok123", "sk-999", "secret"} {
		if strings.Contains(redacted, leaked) {
			t.Fatalf("secret %q leaked in %q", leaked, redacted)
		}
	}
}
