package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/artex/pluginrt"
	"github.com/Autumn-27/artex/plugins/cachebreak"
	"github.com/Autumn-27/artex/plugins/findingdedup"
)

func TestPluginListAndTracesHandlers(t *testing.T) {
	rt := pluginrt.New()
	_ = rt.Register(cachebreak.Manifest())
	_ = rt.Register(findingdedup.Manifest())
	rt.TraceBuffer().Record(pluginrt.TraceEntry{
		PluginID: cachebreak.PluginID,
		Hook:     pluginrt.HookLLMResponse.Name,
		TaskID:   7,
		Outcome:  pluginrt.TracePassthrough,
		Summary:  "cache_read ratio dropped 80% -> 10%",
	})
	s := &Server{plugins: rt}

	rec := httptest.NewRecorder()
	s.pluginList(rec, httptest.NewRequest(http.MethodGet, "/api/plugins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Plugins []pluginrt.Status `json:"plugins"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Plugins) != 2 {
		t.Fatalf("expected 2 starter plugins, got %d", len(listResp.Plugins))
	}

	tRec := httptest.NewRecorder()
	s.pluginTraces(tRec, httptest.NewRequest(http.MethodGet, "/api/plugins/traces?task_id=7", nil))
	if tRec.Code != http.StatusOK {
		t.Fatalf("expected 200 traces, got %d: %s", tRec.Code, tRec.Body.String())
	}
	var traceResp struct {
		Traces []pluginrt.TraceEntry `json:"traces"`
	}
	if err := json.Unmarshal(tRec.Body.Bytes(), &traceResp); err != nil {
		t.Fatalf("decode traces: %v", err)
	}
	if len(traceResp.Traces) != 1 || traceResp.Traces[0].TaskID != 7 {
		t.Fatalf("unexpected traces: %+v", traceResp.Traces)
	}

	badRec := httptest.NewRecorder()
	s.pluginTraces(badRec, httptest.NewRequest(http.MethodGet, "/api/plugins/traces?task_id=nope", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid task_id, got %d", badRec.Code)
	}
}
