package pluginrt

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// HookKey uniquely identifies a typed waterfall hook.
type HookKey[T any] struct {
	Name string
}

// EventKey uniquely identifies a typed event hook.
type EventKey[T any] struct {
	Name string
}

// Next invokes the next handler in the waterfall chain.
type Next[T any] func(ctx context.Context, val T) (T, error)

// WaterfallHandler may inspect, rewrite, wrap, or short-circuit a hook payload.
type WaterfallHandler[T any] func(ctx context.Context, val T, next Next[T]) (T, error)

// EventHandler observes an emitted event without mutating the caller's path.
type EventHandler[T any] func(ctx context.Context, ev T)

type registeredHook struct {
	hookName string
	pluginID string
	scope    ScopeKey
	order    int
	fn       any
}

type registeredEvent struct {
	eventName string
	pluginID  string
	scope     ScopeKey
	order     int
	fn        any
}

func compareHooks(a, b registeredHook) int {
	if a.order != b.order {
		return a.order - b.order
	}
	return strings.Compare(a.pluginID, b.pluginID)
}

func compareEvents(a, b registeredEvent) int {
	if a.order != b.order {
		return a.order - b.order
	}
	return strings.Compare(a.pluginID, b.pluginID)
}

// RegisterWaterfall attaches a typed waterfall handler to c's scope and owner plugin.
func RegisterWaterfall[T any](c *Ctx, key HookKey[T], order int, fn WaterfallHandler[T]) {
	if c == nil || fn == nil || key.Name == "" {
		return
	}
	o := c.owner()
	o.hooks = append(o.hooks, registeredHook{
		hookName: key.Name,
		pluginID: c.pluginID,
		scope:    c.scope,
		order:    order,
		fn:       fn,
	})
}

// RegisterEvent attaches a typed event handler to c's scope and owner plugin.
func RegisterEvent[T any](c *Ctx, key EventKey[T], order int, fn EventHandler[T]) {
	if c == nil || fn == nil || key.Name == "" {
		return
	}
	o := c.owner()
	o.events = append(o.events, registeredEvent{
		eventName: key.Name,
		pluginID:  c.pluginID,
		scope:     c.scope,
		order:     order,
		fn:        fn,
	})
}

// RunWaterfall executes matching handlers in deterministic (order ASC, pluginID ASC)
// order across scope and its ancestors up to GlobalScope.
//
// Zero-allocation fast path: when r is nil, disabled, or no handler matches key.Name,
// val is returned untouched. A panicking handler is isolated: it records an error
// trace and falls through to next(ctx, val).
func RunWaterfall[T any](r *Runtime, ctx context.Context, scope ScopeKey, key HookKey[T], val T) (T, error) {
	if r == nil {
		return val, nil
	}
	snap := r.snap.Load()
	if snap == nil || snap.disabled {
		return val, nil
	}
	all := snap.hooks[key.Name]
	if len(all) == 0 {
		return val, nil
	}
	matched := filterHooks(snap.parents, scope, all)
	if len(matched) == 0 {
		return val, nil
	}
	var dispatch func(idx int, ctx context.Context, cur T) (T, error)
	dispatch = func(idx int, ctx context.Context, cur T) (T, error) {
		if idx >= len(matched) {
			return cur, nil
		}
		h := matched[idx]
		fn, ok := h.fn.(WaterfallHandler[T])
		if !ok {
			return dispatch(idx+1, ctx, cur)
		}
		return invokeWaterfallSafe(r, h, key.Name, ctx, cur, func(nctx context.Context, nv T) (T, error) {
			return dispatch(idx+1, nctx, nv)
		}, fn)
	}
	return dispatch(0, ctx, val)
}

func invokeWaterfallSafe[T any](
	r *Runtime,
	h registeredHook,
	hookName string,
	ctx context.Context,
	val T,
	next Next[T],
	fn WaterfallHandler[T],
) (out T, err error) {
	start := time.Now()
	nextCalled := false
	wrappedNext := func(nctx context.Context, nv T) (T, error) {
		nextCalled = true
		return next(nctx, nv)
	}
	defer func() {
		if p := recover(); p != nil {
			r.trace.Record(TraceEntry{
				PluginID:   h.pluginID,
				Hook:       hookName,
				DurationMS: time.Since(start).Milliseconds(),
				Outcome:    TraceError,
				Err:        fmt.Sprintf("panic: %v", p),
			})
			if !nextCalled {
				out, err = next(ctx, val)
				return
			}
			out, err = val, nil
		}
	}()
	return fn(ctx, val, wrappedNext)
}

// EmitEvent invokes matching event handlers in deterministic order with panic isolation.
func EmitEvent[T any](r *Runtime, ctx context.Context, scope ScopeKey, key EventKey[T], ev T) {
	if r == nil {
		return
	}
	snap := r.snap.Load()
	if snap == nil || snap.disabled {
		return
	}
	all := snap.events[key.Name]
	if len(all) == 0 {
		return
	}
	chain := scopeChain(snap.parents, scope)
	allowed := scopeSet(chain)
	for _, e := range all {
		if !allowed[e.scope] {
			continue
		}
		fn, ok := e.fn.(EventHandler[T])
		if !ok {
			continue
		}
		invokeEventSafe(r, e, key.Name, ctx, ev, fn)
	}
}

func invokeEventSafe[T any](r *Runtime, e registeredEvent, eventName string, ctx context.Context, ev T, fn EventHandler[T]) {
	start := time.Now()
	defer func() {
		if p := recover(); p != nil {
			r.trace.Record(TraceEntry{
				PluginID:   e.pluginID,
				Hook:       eventName,
				DurationMS: time.Since(start).Milliseconds(),
				Outcome:    TraceError,
				Err:        fmt.Sprintf("panic: %v", p),
			})
		}
	}()
	fn(ctx, ev)
}

func filterHooks(parents map[ScopeKey]ScopeKey, scope ScopeKey, all []registeredHook) []registeredHook {
	if scope == GlobalScope {
		var out []registeredHook
		for _, h := range all {
			if h.scope == GlobalScope {
				out = append(out, h)
			}
		}
		return out
	}
	allowed := scopeSet(scopeChain(parents, scope))
	var out []registeredHook
	for _, h := range all {
		if allowed[h.scope] {
			out = append(out, h)
		}
	}
	return out
}

func scopeSet(chain []ScopeKey) map[ScopeKey]bool {
	m := make(map[ScopeKey]bool, len(chain))
	for _, s := range chain {
		m[s] = true
	}
	return m
}
