package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/pluginrt"
)

type fakeFindingRecorder struct {
	lastIn db.RecordFindingInput
	calls  int
}

func (f *fakeFindingRecorder) Record(_ context.Context, in db.RecordFindingInput, _ []db.TrafficRef) (*db.RecordedFinding, error) {
	f.lastIn = in
	f.calls++
	return &db.RecordedFinding{FindingID: 1}, nil
}

func (f *fakeFindingRecorder) TrafficExists(_ context.Context, id string) (bool, error) {
	return id == "tr-1", nil
}

func TestWrapFindingRecorderPreservesCheckerAndHooks(t *testing.T) {
	base := &fakeFindingRecorder{}
	rt := pluginrt.New()
	_ = rt.Register(pluginrt.Manifest{
		ID: "tagger",
		Apply: func(c *pluginrt.Ctx) error {
			pluginrt.RegisterWaterfall(c, pluginrt.HookFindingRecord, 10, func(ctx context.Context, d pluginrt.FindingDraft, next pluginrt.Next[pluginrt.FindingDraft]) (pluginrt.FindingDraft, error) {
				if d.Name == "drop-me" {
					d.Suppress = true
					d.SuppressNote = "duplicate"
					return d, nil
				}
				d.Tags = append(d.Tags, "duplicate")
				return next(ctx, d)
			})
			return nil
		},
	})
	rt.Reconcile(context.Background(), map[string]bool{"tagger": true}, nil, false)

	wrapped := WrapFindingRecorder(base, rt)
	checker, ok := wrapped.(TrafficCaptureChecker)
	if !ok {
		t.Fatal("wrapped recorder must preserve TrafficCaptureChecker")
	}
	if exists, err := checker.TrafficExists(context.Background(), "tr-1"); err != nil || !exists {
		t.Fatalf("expected TrafficExists(tr-1)=true, got (%v, %v)", exists, err)
	}

	if _, err := wrapped.Record(context.Background(), db.RecordFindingInput{TaskID: 1, Name: "keep-me", Summary: "orig"}, nil); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if base.calls != 1 || !strings.Contains(base.lastIn.Summary, "[duplicate]") {
		t.Fatalf("expected tagged summary persisted, got calls=%d summary=%q", base.calls, base.lastIn.Summary)
	}

	if _, err := wrapped.Record(context.Background(), db.RecordFindingInput{TaskID: 1, Name: "drop-me"}, nil); !errors.Is(err, ErrFindingSuppressed) {
		t.Fatalf("expected ErrFindingSuppressed, got %v", err)
	}
	if base.calls != 1 {
		t.Fatalf("suppressed finding must not hit base recorder, calls=%d", base.calls)
	}
}
