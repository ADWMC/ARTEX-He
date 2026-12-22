package pluginrt

import (
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultTraceCapacity bounds in-memory trace entries to avoid unbounded growth.
	DefaultTraceCapacity = 500
	// MaxTraceExcerptBytes caps before/after payload excerpts per trace entry.
	MaxTraceExcerptBytes = 4096
	// RedactedMarker replaces secrets in traces and masked config responses.
	RedactedMarker = "[REDACTED]"
)

// TraceOutcome categorizes the result of a plugin hook invocation.
type TraceOutcome string

const (
	TraceModified    TraceOutcome = "modified"
	TracePassthrough TraceOutcome = "passthrough"
	TraceBlocked     TraceOutcome = "blocked"
	TraceError       TraceOutcome = "error"
	TraceTimeout     TraceOutcome = "timeout"
)

// TraceEntry is one redacted observability record emitted by a plugin or runtime guard.
type TraceEntry struct {
	ID            int64        `json:"id"`
	Timestamp     time.Time    `json:"ts"`
	PluginID      string       `json:"plugin_id"`
	Hook          string       `json:"hook"`
	TaskID        int64        `json:"task_id,omitempty"`
	SessionID     string       `json:"session_id,omitempty"`
	DurationMS    int64        `json:"duration_ms"`
	Outcome       TraceOutcome `json:"outcome"`
	Summary       string       `json:"summary,omitempty"`
	BeforeExcerpt string       `json:"before_excerpt,omitempty"`
	AfterExcerpt  string       `json:"after_excerpt,omitempty"`
	Err           string       `json:"err,omitempty"`
}

// TraceFilter narrows TraceBuffer.Query results.
type TraceFilter struct {
	PluginID string
	TaskID   int64
	Outcome  TraceOutcome
	Limit    int
}

// TraceBuffer is a thread-safe bounded ring buffer with mandatory secret redaction.
type TraceBuffer struct {
	mu      sync.Mutex
	entries []TraceEntry
	cap     int
	nextIdx int
	count   int
	seq     atomic.Int64
	errors  map[string]int64
}

// NewTraceBuffer allocates a bounded ring buffer.
func NewTraceBuffer(capacity int) *TraceBuffer {
	if capacity <= 0 {
		capacity = DefaultTraceCapacity
	}
	return &TraceBuffer{
		entries: make([]TraceEntry, capacity),
		cap:     capacity,
		errors:  map[string]int64{},
	}
}

// Record redacts, truncates, and stores e in the ring buffer.
func (b *TraceBuffer) Record(e TraceEntry) {
	if b == nil {
		return
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	e.ID = b.seq.Add(1)
	e.Summary = RedactExcerpt(e.Summary)
	e.BeforeExcerpt = RedactExcerpt(e.BeforeExcerpt)
	e.AfterExcerpt = RedactExcerpt(e.AfterExcerpt)
	e.Err = RedactExcerpt(e.Err)

	b.mu.Lock()
	b.entries[b.nextIdx] = e
	b.nextIdx = (b.nextIdx + 1) % b.cap
	if b.count < b.cap {
		b.count++
	}
	if e.Outcome == TraceError || e.Outcome == TraceTimeout {
		b.errors[e.PluginID]++
	}
	b.mu.Unlock()
}

// Query returns matching entries ordered newest-first.
func (b *TraceBuffer) Query(f TraceFilter) []TraceEntry {
	if b == nil {
		return nil
	}
	limit := f.Limit
	if limit <= 0 || limit > b.cap {
		limit = b.cap
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	var out []TraceEntry
	for i := range b.count {
		idx := (b.nextIdx - 1 - i + b.cap) % b.cap
		e := b.entries[idx]
		if f.PluginID != "" && e.PluginID != f.PluginID {
			continue
		}
		if f.TaskID != 0 && e.TaskID != f.TaskID {
			continue
		}
		if f.Outcome != "" && e.Outcome != f.Outcome {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// ErrorCount returns cumulative error/timeout events recorded for pluginID.
func (b *TraceBuffer) ErrorCount(pluginID string) int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.errors[pluginID]
}

// ResetErrors clears the error counter for pluginID (or all plugins when empty).
func (b *TraceBuffer) ResetErrors(pluginID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if pluginID == "" {
		clear(b.errors)
	} else {
		delete(b.errors, pluginID)
	}
	b.mu.Unlock()
}

var (
	secretHeaderRe = regexp.MustCompile(`(?i)\b(authorization|cookie|set-cookie|x-api-key|api[_-]?key|token|password|passwd|secret)\s*[:=]\s*("[^"]*"|'[^']*'|[^\s,;]+)`)
	bearerRe       = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._\-+/=]+`)
	pemRe          = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

// RedactExcerpt masks common credential patterns and truncates to MaxTraceExcerptBytes.
func RedactExcerpt(s string) string {
	if s == "" {
		return ""
	}
	out := pemRe.ReplaceAllString(s, RedactedMarker)
	out = bearerRe.ReplaceAllString(out, "Bearer "+RedactedMarker)
	out = secretHeaderRe.ReplaceAllStringFunc(out, func(m string) string {
		if idx := strings.IndexAny(m, ":="); idx >= 0 {
			return m[:idx+1] + " " + RedactedMarker
		}
		return RedactedMarker
	})
	if len(out) > MaxTraceExcerptBytes {
		return out[:MaxTraceExcerptBytes] + "...[truncated]"
	}
	return out
}
