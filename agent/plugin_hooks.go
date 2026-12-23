package agent

import (
	"context"
	"iter"
	"strings"
	"sync/atomic"

	"github.com/Autumn-27/artex/pluginrt"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

var providerPlugins atomic.Pointer[pluginrt.Runtime]

// SetPluginRuntime installs (or with nil clears) the plugin runtime used for
// llm.request and llm.response hooks on providers built by Config.NewProvider.
func SetPluginRuntime(rt *pluginrt.Runtime) {
	providerPlugins.Store(rt)
}

func wrapProviderPlugins(inner llm.Provider, model string) llm.Provider {
	if inner == nil {
		return nil
	}
	return &pluginProvider{inner: inner, model: model}
}

type pluginProvider struct {
	inner llm.Provider
	model string
}

func (p *pluginProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	sid := transcript.SessionIDFrom(ctx)
	recordParentPrefixSnapshot(sid, req)
	rt := providerPlugins.Load()
	if rt == nil {
		return p.inner.Complete(ctx, req)
	}
	runInfo := RunInfoFrom(ctx)
	scope := pluginrt.TaskScope(runInfo.TaskID)
	fireLLMRequestHook(rt, ctx, scope, runInfo.TaskID, sid, p.model, req)
	msg, stop, usage, err := p.inner.Complete(ctx, req)
	if err == nil {
		_, _ = pluginrt.RunWaterfall(rt, ctx, scope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
			SessionID:    sid,
			TaskID:       runInfo.TaskID,
			Model:        p.model,
			InputTokens:  usage.InputTokens,
			OutputTokens: usage.OutputTokens,
			CacheRead:    usage.CacheReadTokens,
			CacheWrite:   usage.CacheWriteTokens,
			StopReason:   stop,
			Streaming:    false,
		})
	}
	return msg, stop, usage, err
}

func (p *pluginProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	sid := transcript.SessionIDFrom(ctx)
	recordParentPrefixSnapshot(sid, req)
	rt := providerPlugins.Load()
	if rt == nil {
		return p.inner.Stream(ctx, req)
	}
	runInfo := RunInfoFrom(ctx)
	scope := pluginrt.TaskScope(runInfo.TaskID)
	fireLLMRequestHook(rt, ctx, scope, runInfo.TaskID, sid, p.model, req)
	return func(yield func(llm.StreamEvent, error) bool) {
		var (
			usage llm.Usage
			stop  string
			sawOK bool
		)
		// Forward every event untouched (never hold back SEMessageStart) so
		// llmpool.Pool.Stream's safe failover window stays intact.
		for ev, err := range p.inner.Stream(ctx, req) {
			if err == nil {
				if ev.Usage.InputTokens > usage.InputTokens {
					usage.InputTokens = ev.Usage.InputTokens
				}
				if ev.Usage.OutputTokens > usage.OutputTokens {
					usage.OutputTokens = ev.Usage.OutputTokens
				}
				if ev.Usage.CacheReadTokens > usage.CacheReadTokens {
					usage.CacheReadTokens = ev.Usage.CacheReadTokens
				}
				if ev.Usage.CacheWriteTokens > usage.CacheWriteTokens {
					usage.CacheWriteTokens = ev.Usage.CacheWriteTokens
				}
				if ev.StopReason != "" {
					stop = ev.StopReason
				}
				sawOK = true
			}
			if !yield(ev, err) {
				break
			}
		}
		if sawOK {
			_, _ = pluginrt.RunWaterfall(rt, ctx, scope, pluginrt.HookLLMResponse, pluginrt.LLMResponseDraft{
				SessionID:    sid,
				TaskID:       runInfo.TaskID,
				Model:        p.model,
				InputTokens:  usage.InputTokens,
				OutputTokens: usage.OutputTokens,
				CacheRead:    usage.CacheReadTokens,
				CacheWrite:   usage.CacheWriteTokens,
				StopReason:   stop,
				Streaming:    true,
			})
		}
	}
}

func fireLLMRequestHook(rt *pluginrt.Runtime, ctx context.Context, scope pluginrt.ScopeKey, taskID int64, sid, model string, req llm.CompletionRequest) {
	toolDescs := make(map[string]string, len(req.Tools))
	for _, t := range req.Tools {
		toolDescs[t.Name] = t.Description
	}
	sysPrefix := strings.Join(req.System, "\n\n")
	if req.DynamicBoundary > 0 && req.DynamicBoundary <= len(req.System) {
		sysPrefix = strings.Join(req.System[:req.DynamicBoundary], "\n\n")
	}
	_, _ = pluginrt.RunWaterfall(rt, ctx, scope, pluginrt.HookLLMRequest, pluginrt.LLMRequestDraft{
		SessionID:        sid,
		TaskID:           taskID,
		Model:            model,
		SystemPrefix:     sysPrefix,
		ToolDescriptions: toolDescs,
		MaxTokens:        req.MaxTokens,
	})
}
