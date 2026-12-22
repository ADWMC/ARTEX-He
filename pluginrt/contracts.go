package pluginrt

import "encoding/json"

// Shared hook keys and stdlib-only payloads so ARTEX packages can subscribe
// without creating import cycles or pulling external SDK types into pluginrt.
var (
	HookPromptAssemble = HookKey[PromptAssembly]{Name: "prompt.assemble"}
	HookLLMRequest     = HookKey[LLMRequestDraft]{Name: "llm.request"}
	HookLLMStreamEvent = HookKey[LLMStreamEventDraft]{Name: "llm.stream_event"}
	HookLLMResponse    = HookKey[LLMResponseDraft]{Name: "llm.response"}
	HookRouteSelect    = HookKey[RouteSelection]{Name: "llm.route_select"}
	HookToolPreUse     = HookKey[ToolCallDraft]{Name: "tool.pre_use"}
	HookToolPostUse    = HookKey[ToolResultDraft]{Name: "tool.post_use"}
	HookFindingRecord  = HookKey[FindingDraft]{Name: "finding.record"}
	HookNotifyFilter   = HookKey[NotifyDraft]{Name: "notify.filter"}
	EventTask          = EventKey[TaskEvent]{Name: "task.event"}
)

// PromptSection is one ordered prompt fragment. Static sections stay before DynamicBoundary.
type PromptSection struct {
	ID      string `json:"id"`
	Order   int    `json:"order"`
	Static  bool   `json:"static"`
	Content string `json:"content"`
}

// PromptAssembly represents an agent's assembled prompt and visible tool descriptions.
type PromptAssembly struct {
	AgentKey  string            `json:"agent_key"`
	TaskID    int64             `json:"task_id,omitempty"`
	Sections  []PromptSection   `json:"sections"`
	ToolNames []string          `json:"tool_names,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

// LLMRequestDraft carries cache- and routing-relevant metadata before a model call.
type LLMRequestDraft struct {
	SessionID        string            `json:"session_id,omitempty"`
	TaskID           int64             `json:"task_id,omitempty"`
	Profile          string            `json:"profile,omitempty"`
	Model            string            `json:"model,omitempty"`
	SystemPrefix     string            `json:"system_prefix,omitempty"`
	ToolDescriptions map[string]string `json:"tool_descriptions,omitempty"`
	MaxTokens        int               `json:"max_tokens,omitempty"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
}

// LLMStreamEventDraft represents a single post-failover stream event.
type LLMStreamEventDraft struct {
	SessionID string `json:"session_id,omitempty"`
	TaskID    int64  `json:"task_id,omitempty"`
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Drop      bool   `json:"drop,omitempty"`
}

// LLMResponseDraft summarizes one completed LLM call for observability and post-processing.
type LLMResponseDraft struct {
	SessionID    string `json:"session_id,omitempty"`
	TaskID       int64  `json:"task_id,omitempty"`
	Profile      string `json:"profile,omitempty"`
	Model        string `json:"model,omitempty"`
	InputTokens  int    `json:"input_tokens,omitempty"`
	OutputTokens int    `json:"output_tokens,omitempty"`
	CacheRead    int    `json:"cache_read,omitempty"`
	CacheWrite   int    `json:"cache_write,omitempty"`
	StopReason   string `json:"stop_reason,omitempty"`
	Streaming    bool   `json:"streaming,omitempty"`
}

// RouteCandidate describes one eligible LLM pool member passed to llm.route_select.
type RouteCandidate struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Model        string `json:"model"`
	Format       string `json:"format"`
	Rank         int    `json:"rank"`
	WindowTokens int    `json:"window_tokens"`
}

// RouteSelection allows plugins to reorder or filter LLM pool candidates.
// The pool caller enforces non-empty head fallback even if a plugin drops all items.
type RouteSelection struct {
	TaskID         int64            `json:"task_id,omitempty"`
	EstimatedInput int              `json:"estimated_input,omitempty"`
	Candidates     []RouteCandidate `json:"candidates"`
}

// ToolCallDraft runs strictly inside mandatory safety floors (deny & asset blocks).
type ToolCallDraft struct {
	TaskID   int64           `json:"task_id,omitempty"`
	AgentKey string          `json:"agent_key,omitempty"`
	ToolName string          `json:"tool_name"`
	Input    json.RawMessage `json:"input"`
	Blocked  bool            `json:"blocked,omitempty"`
	Reason   string          `json:"reason,omitempty"`
}

// ToolResultDraft lets plugins redact, trim, or annotate tool output.
type ToolResultDraft struct {
	TaskID   int64  `json:"task_id,omitempty"`
	AgentKey string `json:"agent_key,omitempty"`
	ToolName string `json:"tool_name"`
	Content  string `json:"content"`
	IsError  bool   `json:"is_error,omitempty"`
}

// FindingDraft allows clustering, tagging, or suppressing duplicate findings before persistence.
type FindingDraft struct {
	TaskID       int64    `json:"task_id"`
	VulnClass    string   `json:"vulnclass"`
	Name         string   `json:"name"`
	Severity     string   `json:"severity"`
	Endpoint     string   `json:"endpoint,omitempty"`
	Parameter    string   `json:"parameter,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Suppress     bool     `json:"suppress,omitempty"`
	SuppressNote string   `json:"suppress_note,omitempty"`
}

// NotifyDraft filters or enriches notification snapshots before existing channels deliver them.
type NotifyDraft struct {
	Kind      string `json:"kind"`
	TaskID    int64  `json:"task_id"`
	FindingID int64  `json:"finding_id,omitempty"`
	VulnClass string `json:"vulnclass,omitempty"`
	Severity  string `json:"severity,omitempty"`
	Name      string `json:"name,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Drop      bool   `json:"drop,omitempty"`
	DropNote  string `json:"drop_note,omitempty"`
}

// TaskEvent carries task lifecycle notifications for event subscribers.
type TaskEvent struct {
	TaskID  int64  `json:"task_id"`
	Kind    string `json:"kind"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}
