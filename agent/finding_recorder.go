package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/pluginrt"
)

// ErrFindingSuppressed is returned when a finding.record plugin suppresses persistence.
var ErrFindingSuppressed = errors.New("finding suppressed by plugin")

// FindingRecorder is injected by the host; agents never synthesize or copy
// evidence bodies themselves. Its implementation owns the atomic write.
type FindingRecorder interface {
	Record(context.Context, db.RecordFindingInput, []db.TrafficRef) (*db.RecordedFinding, error)
}

// TrafficCaptureChecker is implemented by a FindingRecorder that owns the live
// traffic capture (the host's evidence store). Plan() hands it to prove_goal so
// a finding's bound traffic_ref must still exist in that capture. Without it,
// finding proofs are refused (#124, P4.3).
type TrafficCaptureChecker interface {
	TrafficExists(ctx context.Context, trafficID string) (bool, error)
}

// WrapFindingRecorder decorates base with pluginrt.HookFindingRecord while
// preserving TrafficCaptureChecker when base implements it.
func WrapFindingRecorder(base FindingRecorder, rt *pluginrt.Runtime) FindingRecorder {
	if base == nil || rt == nil {
		return base
	}
	if checker, ok := base.(TrafficCaptureChecker); ok {
		return &pluginFindingRecorderWithChecker{
			pluginFindingRecorder: pluginFindingRecorder{base: base, rt: rt},
			checker:               checker,
		}
	}
	return &pluginFindingRecorder{base: base, rt: rt}
}

type pluginFindingRecorder struct {
	base FindingRecorder
	rt   *pluginrt.Runtime
}

type pluginFindingRecorderWithChecker struct {
	pluginFindingRecorder
	checker TrafficCaptureChecker
}

func (p *pluginFindingRecorderWithChecker) TrafficExists(ctx context.Context, trafficID string) (bool, error) {
	return p.checker.TrafficExists(ctx, trafficID)
}

func (p *pluginFindingRecorder) Record(ctx context.Context, in db.RecordFindingInput, refs []db.TrafficRef) (*db.RecordedFinding, error) {
	draft, err := pluginrt.RunWaterfall(p.rt, ctx, pluginrt.TaskScope(in.TaskID), pluginrt.HookFindingRecord, pluginrt.FindingDraft{
		TaskID:    in.TaskID,
		VulnClass: in.VulnClass,
		Name:      in.Name,
		Severity:  in.Severity,
		Summary:   in.Summary,
	})
	if err != nil {
		return nil, fmt.Errorf("finding.record plugin hook: %w", err)
	}
	if draft.Suppress {
		if draft.SuppressNote != "" {
			return nil, fmt.Errorf("%w: %s", ErrFindingSuppressed, draft.SuppressNote)
		}
		return nil, ErrFindingSuppressed
	}
	in.VulnClass = draft.VulnClass
	in.Name = draft.Name
	in.Severity = draft.Severity
	in.Summary = draft.Summary
	if slices.Contains(draft.Tags, "duplicate") && !strings.Contains(in.Summary, "[duplicate]") {
		in.Summary = strings.TrimSpace(in.Summary + " [duplicate]")
	}
	return p.base.Record(ctx, in, refs)
}

func (t *ToolSet) SetFindingRecorder(r FindingRecorder)   { t.findingRecorder = r }
func (w *Worker) SetFindingRecorder(r FindingRecorder)    { w.findingRecorder = r }
func (p *Planner) SetFindingRecorder(r FindingRecorder)   { p.findingRecorder = r }
func (m *MainAgent) SetFindingRecorder(r FindingRecorder) { m.findingRecorder = r }
