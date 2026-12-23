package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/llmpool"
	"github.com/Autumn-27/artex/pluginrt"
	"github.com/Autumn-27/artex/plugins/cachebreak"
	"github.com/Autumn-27/artex/plugins/findingdedup"
)

// initPlugins builds the plugin runtime, registers built-in plugins, and reconciles
// persisted state from PostgreSQL. Failures to read plugin tables (e.g. before
// migration 0037 runs) log a warning and leave optional plugins off.
func (s *Server) initPlugins() {
	rt := pluginrt.New()
	for _, m := range []pluginrt.Manifest{
		cachebreak.Manifest(),
		findingdedup.Manifest(),
	} {
		if err := rt.Register(m); err != nil {
			log.Printf("[plugins] register %s failed: %v", m.ID, err)
		}
	}
	s.plugins = rt
	llmpool.SetPluginRuntime(rt)
	agent.SetPluginRuntime(rt)
	s.reconcilePluginsFromDB()
}

func (s *Server) reconcilePluginsFromDB() {
	if s.plugins == nil {
		return
	}
	enabled := map[string]bool{}
	configs := map[string]map[string]any{}
	safeMode := false

	if s.m != nil && s.m.pg != nil {
		sm, err := s.m.pg.GetPluginsSafeMode()
		if err != nil {
			log.Printf("[plugins] warning: read safe mode failed (defaulting to false): %v", err)
		} else {
			safeMode = sm
		}
		rows, err := s.m.pg.ListPluginRows(s.ctx)
		if err != nil {
			log.Printf("[plugins] warning: list plugin rows failed (leaving plugins off): %v", err)
		} else {
			for _, row := range rows {
				enabled[row.ID] = row.Enabled
				if row.Config != nil {
					configs[row.ID] = row.Config
				}
			}
		}
	}
	s.plugins.Reconcile(s.ctx, enabled, configs, safeMode)
}

func (s *Server) pluginList(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"plugins":          []pluginrt.Status{},
			"safe_mode":        false,
			"disabled_by_env":  pluginrt.DisabledByEnv(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins":         s.plugins.List(),
		"safe_mode":       s.plugins.SafeMode(),
		"disabled_by_env": pluginrt.DisabledByEnv(),
	})
}

type pluginUpdateReq struct {
	Enabled *bool          `json:"enabled"`
	Config  map[string]any `json:"config"`
	Force   bool           `json:"force"`
}

func (s *Server) pluginUpdate(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "plugin runtime unavailable")
		return
	}
	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	id := r.PathValue("id")
	st, ok := s.plugins.StatusOf(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "plugin not found")
		return
	}
	var req pluginUpdateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	nextEnabled := st.State == pluginrt.StateActive
	if req.Enabled != nil {
		nextEnabled = *req.Enabled
	}
	nextCfg := st.Config
	if req.Config != nil {
		nextCfg = req.Config
	}
	if st.Schema != nil {
		if err := st.Schema.Validate(nextCfg); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if !nextEnabled && st.State == pluginrt.StateActive && !req.Force {
		inUse, err := s.plugins.CheckInUse(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		if inUse > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  "plugin is currently in use",
				"in_use": inUse,
			})
			return
		}
	}
	if err := s.m.pg.UpsertPluginRow(r.Context(), id, nextEnabled, nextCfg); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reconcilePluginsFromDB()
	updated, _ := s.plugins.StatusOf(id)
	writeJSON(w, http.StatusOK, updated)
}

type safeModeReq struct {
	Enabled bool `json:"enabled"`
}

func (s *Server) pluginSafeMode(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil {
		writeErr(w, http.StatusServiceUnavailable, "plugin runtime unavailable")
		return
	}
	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	var req safeModeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.m.pg.SetPluginsSafeMode(req.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reconcilePluginsFromDB()
	writeJSON(w, http.StatusOK, map[string]any{
		"safe_mode":       s.plugins.SafeMode(),
		"disabled_by_env": pluginrt.DisabledByEnv(),
		"plugins":         s.plugins.List(),
	})
}

type taskPluginUpdateReq struct {
	PluginID string         `json:"plugin_id"`
	Enabled  *bool          `json:"enabled"`
	Config   map[string]any `json:"config"`
}

func (s *Server) taskPluginsUpdate(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil || s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "plugin runtime or database unavailable")
		return
	}
	taskID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid task id")
		return
	}
	var req taskPluginUpdateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	st, ok := s.plugins.StatusOf(req.PluginID)
	if !ok {
		writeErr(w, http.StatusNotFound, "plugin not found")
		return
	}
	if req.Enabled == nil {
		if err := s.m.pg.DeleteTaskPlugin(r.Context(), taskID, req.PluginID); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"task_id": taskID, "plugin_id": req.PluginID, "override": nil})
		return
	}
	if req.Config != nil && st.Schema != nil {
		if err := st.Schema.Validate(req.Config); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.m.pg.UpsertTaskPlugin(r.Context(), taskID, req.PluginID, *req.Enabled, req.Config); err != nil {
		if errors.Is(err, pluginrt.ErrInvalidConfig) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := s.m.pg.ListTaskPlugins(r.Context(), taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task_id": taskID, "overrides": rows})
}

func (s *Server) pluginTraces(w http.ResponseWriter, r *http.Request) {
	if s.plugins == nil || s.plugins.TraceBuffer() == nil {
		writeJSON(w, http.StatusOK, map[string]any{"traces": []pluginrt.TraceEntry{}})
		return
	}
	q := r.URL.Query()
	var filter pluginrt.TraceFilter
	filter.PluginID = q.Get("plugin_id")
	filter.Outcome = pluginrt.TraceOutcome(q.Get("outcome"))
	if rawTask := q.Get("task_id"); rawTask != "" {
		tid, err := strconv.ParseInt(rawTask, 10, 64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid task_id")
			return
		}
		filter.TaskID = tid
	}
	if rawLimit := q.Get("limit"); rawLimit != "" {
		lim, err := strconv.Atoi(rawLimit)
		if err != nil || lim <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid limit")
			return
		}
		filter.Limit = lim
	}
	traces := s.plugins.TraceBuffer().Query(filter)
	if traces == nil {
		traces = []pluginrt.TraceEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"traces": traces})
}
