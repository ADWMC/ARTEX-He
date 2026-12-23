// Package cachebreak provides a built-in plugin that detects prompt prefix
// and tool-description mutations responsible for LLM cache read drops.
package cachebreak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Autumn-27/artex/pluginrt"
)

const (
	PluginID    = "cache-break"
	maxSessions = 256
)

// Settings configures the cache-break detector.
type Settings struct {
	MinDropRatio float64 `json:"min_drop_ratio" title:"Min Drop Ratio" description:"Alert when cache_read/input_tokens drops below this ratio of the prior turn" min:"0.1" max:"1"`
	MinInputToks int     `json:"min_input_tokens" title:"Min Input Tokens" description:"Ignore tiny requests below this token threshold" min:"0" max:"200000"`
}

type sessionState struct {
	prefixHash   string
	toolHashes   map[string]string
	lastHitRatio float64
	hasRatio     bool
	lastReasons  []string
}

// Manifest returns the plugin manifest for cache-break.
func Manifest() pluginrt.Manifest {
	return pluginrt.Manifest{
		ID:       PluginID,
		API:      "^1",
		Name:     "Cache Break Detector",
		Summary:  "Pinpoints system prefix and tool description changes that invalidate LLM prompt caches.",
		Category: "cache",
		Impacts:  []string{"llm"},
		Settings: Settings{
			MinDropRatio: 0.7,
			MinInputToks: 2048,
		},
		Apply: apply,
	}
}

func apply(c *pluginrt.Ctx) error {
	cfg := c.Config()
	minDrop := asFloat(cfg["min_drop_ratio"], 0.7)
	minToks := asInt(cfg["min_input_tokens"], 2048)

	var (
		mu       sync.Mutex
		sessions = map[string]*sessionState{}
		order    []string
	)
	getOrCreate := func(id string) *sessionState {
		if st, ok := sessions[id]; ok {
			return st
		}
		if len(order) >= maxSessions {
			evict := order[0]
			order = order[1:]
			delete(sessions, evict)
		}
		st := &sessionState{toolHashes: map[string]string{}}
		sessions[id] = st
		order = append(order, id)
		return st
	}

	c.OnDispose(func() {
		mu.Lock()
		clear(sessions)
		order = nil
		mu.Unlock()
	})

	pluginrt.RegisterWaterfall(c, pluginrt.HookLLMRequest, 100, func(ctx context.Context, req pluginrt.LLMRequestDraft, next pluginrt.Next[pluginrt.LLMRequestDraft]) (pluginrt.LLMRequestDraft, error) {
		if req.SessionID != "" {
			prefixHash := shortHash(req.SystemPrefix)
			curTools := make(map[string]string, len(req.ToolDescriptions))
			for name, desc := range req.ToolDescriptions {
				curTools[name] = shortHash(desc)
			}

			mu.Lock()
			st := getOrCreate(req.SessionID)
			var reasons []string
			if st.prefixHash != "" && req.SystemPrefix != "" && st.prefixHash != prefixHash {
				reasons = append(reasons, "system_prefix changed")
			}
			if len(st.toolHashes) > 0 && len(curTools) > 0 {
				var changedTools []string
				for name, h := range curTools {
					if prev, ok := st.toolHashes[name]; ok && prev != h {
						changedTools = append(changedTools, name)
					} else if !ok {
						changedTools = append(changedTools, "+"+name)
					}
				}
				for name := range st.toolHashes {
					if _, ok := curTools[name]; !ok {
						changedTools = append(changedTools, "-"+name)
					}
				}
				if len(changedTools) > 0 {
					slices.Sort(changedTools)
					reasons = append(reasons, "tools changed: "+strings.Join(changedTools, ", "))
				}
			}
			if req.SystemPrefix != "" {
				st.prefixHash = prefixHash
			}
			if len(curTools) > 0 {
				st.toolHashes = curTools
			}
			st.lastReasons = reasons
			mu.Unlock()

			if len(reasons) > 0 {
				c.Trace(pluginrt.TraceEntry{
					PluginID:  PluginID,
					Hook:      pluginrt.HookLLMRequest.Name,
					TaskID:    req.TaskID,
					SessionID: req.SessionID,
					Outcome:   pluginrt.TracePassthrough,
					Summary:   "prefix drift: " + strings.Join(reasons, "; "),
				})
			}
		}
		return next(ctx, req)
	})

	pluginrt.RegisterWaterfall(c, pluginrt.HookLLMResponse, 100, func(ctx context.Context, resp pluginrt.LLMResponseDraft, next pluginrt.Next[pluginrt.LLMResponseDraft]) (pluginrt.LLMResponseDraft, error) {
		denom := totalPromptTokens(resp)
		if resp.SessionID != "" && denom >= minToks {
			ratio := float64(resp.CacheRead) / float64(denom)
			mu.Lock()
			st := getOrCreate(resp.SessionID)
			prevRatio := st.lastHitRatio
			hadPrev := st.hasRatio
			reasons := slices.Clone(st.lastReasons)
			st.lastHitRatio = ratio
			st.hasRatio = true
			mu.Unlock()

			if hadPrev && prevRatio > 0 && ratio < prevRatio*minDrop {
				msg := fmt.Sprintf("cache_read ratio dropped %.0f%% -> %.0f%% (%d/%d)", prevRatio*100, ratio*100, resp.CacheRead, denom)
				if len(reasons) > 0 {
					msg += " | " + strings.Join(reasons, "; ")
				}
				c.Trace(pluginrt.TraceEntry{
					PluginID:  PluginID,
					Hook:      pluginrt.HookLLMResponse.Name,
					TaskID:    resp.TaskID,
					SessionID: resp.SessionID,
					Outcome:   pluginrt.TracePassthrough,
					Summary:   msg,
				})
			}
		}
		return next(ctx, resp)
	})

	return nil
}

// totalPromptTokens computes the unified cache hit-rate denominator matching both
// OpenAI-style usage (InputTokens includes cached tokens) and Anthropic-style
// usage (InputTokens excludes CacheRead and CacheWrite).
func totalPromptTokens(resp pluginrt.LLMResponseDraft) int {
	if resp.InputTokens >= resp.CacheRead+resp.CacheWrite {
		return resp.InputTokens
	}
	return resp.InputTokens + resp.CacheRead + resp.CacheWrite
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func asFloat(v any, def float64) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return def
	}
}

func asInt(v any, def int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return def
	}
}
