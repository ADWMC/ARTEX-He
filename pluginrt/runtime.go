// Package pluginrt provides an in-process plugin runtime with declarative
// service dependencies, hierarchical scopes, deterministic waterfall hooks,
// schema-driven settings, panic containment, and redacted tracing.
//
// Core invariants:
//   - pluginrt never imports concrete plugins, DB packages, or JS runtimes.
//   - Runtime never holds its mutex while invoking Apply, OnDispose, InUse, or hooks.
//   - Hook dispatch reads an immutable atomic snapshot (lock-free hot path).
package pluginrt

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// APIMajor is the plugin API version exposed by this runtime.
const APIMajor = 1

// EnvDisable turns off all non-essential plugins regardless of persisted state.
const EnvDisable = "ARTEX_PLUGINS"

// State is the lifecycle state of a registered plugin.
type State string

const (
	StateOff      State = "off"
	StatePending  State = "pending"
	StateActive   State = "active"
	StateFailed   State = "failed"
	StateDisposed State = "disposed"
)

var (
	ErrDuplicatePlugin  = errors.New("pluginrt: duplicate plugin ID")
	ErrInvalidPluginID  = errors.New("pluginrt: invalid plugin ID")
	ErrPluginNotFound   = errors.New("pluginrt: plugin not found")
	ErrDuplicateService = errors.New("pluginrt: service already provided")
	ErrIncompatibleAPI  = errors.New("pluginrt: incompatible plugin API range")
	ErrPluginInUse      = errors.New("pluginrt: plugin is currently in use")
	ErrInvalidConfig    = errors.New("pluginrt: invalid plugin configuration")
)

var pluginIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Part declares a UI contribution point mounted by the host frontend.
type Part struct {
	Slot  string `json:"slot"`
	Key   string `json:"key"`
	Title string `json:"title,omitempty"`
}

// Manifest declares a plugin's identity, dependencies, config schema, and entry point.
type Manifest struct {
	ID        string
	API       string // caret range such as "^1" or "^1.0"
	Name      string
	Summary   string
	Category  string
	Requires  []string
	Provides  []string
	Essential bool
	SetAt     string
	Impacts   []string
	Settings  any
	Defaults  map[string]any
	Parts     []Part
	InUse     func(ctx context.Context) (int, error)
	Apply     func(*Ctx) error
}

// Status is the externally visible snapshot of one plugin.
type Status struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Summary    string         `json:"summary"`
	Category   string         `json:"category,omitempty"`
	State      State          `json:"state"`
	Essential  bool           `json:"essential,omitempty"`
	SetAt      string         `json:"set_at,omitempty"`
	Impacts    []string       `json:"impacts,omitempty"`
	Requires   []string       `json:"requires,omitempty"`
	Provides   []string       `json:"provides,omitempty"`
	Missing    []string       `json:"missing,omitempty"`
	Parts      []Part         `json:"parts,omitempty"`
	Schema     *JSONSchema    `json:"schema,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
	Error      string         `json:"error,omitempty"`
	ErrorCount int64          `json:"error_count"`
}

type pluginRecord struct {
	manifest Manifest
	schema   *JSONSchema
	defaults map[string]any
	state    State
	errText  string
	missing  []string
	config   map[string]any
	disposes []func()
	services []string
	parts    []Part
	hooks    []registeredHook
	events   []registeredEvent
	order    int // application sequence for LIFO cascade dispose
}

// snapshot is the immutable runtime view read lock-free on hook dispatch.
type snapshot struct {
	hooks    map[string][]registeredHook
	events   map[string][]registeredEvent
	parents  map[ScopeKey]ScopeKey
	disabled bool
}

// Runtime manages plugin registration, dependency reconciliation, scopes, hooks, and traces.
type Runtime struct {
	mu       sync.Mutex
	plugins  map[string]*pluginRecord
	services map[string]string // service name -> provider plugin ID
	svcVals  map[string]any
	parents  map[ScopeKey]ScopeKey
	safeMode bool
	applySeq int
	snap     atomic.Pointer[snapshot]
	trace    *TraceBuffer
}

// DisabledByEnv reports whether ARTEX_PLUGINS explicitly disables non-essential plugins.
func DisabledByEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvDisable)))
	return v == "off" || v == "false" || v == "0" || v == "disabled"
}

// New creates an empty Runtime with a default bounded trace buffer.
func New() *Runtime {
	r := &Runtime{
		plugins:  map[string]*pluginRecord{},
		services: map[string]string{},
		svcVals:  map[string]any{},
		parents:  map[ScopeKey]ScopeKey{},
		trace:    NewTraceBuffer(DefaultTraceCapacity),
	}
	r.publishSnapshotLocked()
	return r
}

// TraceBuffer returns the runtime's bounded redacted trace buffer.
func (r *Runtime) TraceBuffer() *TraceBuffer {
	if r == nil {
		return nil
	}
	return r.trace
}

// Register adds a plugin manifest before or between Reconcile passes.
func (r *Runtime) Register(m Manifest) error {
	if !pluginIDRe.MatchString(m.ID) {
		return fmt.Errorf("%w: %q", ErrInvalidPluginID, m.ID)
	}
	if m.Apply == nil {
		return fmt.Errorf("pluginrt: plugin %q missing Apply", m.ID)
	}
	if m.API == "" {
		m.API = "^1"
	}
	var (
		schema   *JSONSchema
		defaults map[string]any
		err      error
	)
	if m.Settings != nil {
		schema, defaults, err = BuildSchema(m.Settings)
		if err != nil {
			return fmt.Errorf("pluginrt: plugin %q schema: %w", m.ID, err)
		}
	}
	if defaults == nil {
		defaults = map[string]any{}
	}
	for k, v := range m.Defaults {
		defaults[k] = v
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.plugins[m.ID]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicatePlugin, m.ID)
	}
	r.plugins[m.ID] = &pluginRecord{
		manifest: m,
		schema:   schema,
		defaults: defaults,
		state:    StateOff,
		config:   cloneMap(defaults),
	}
	return nil
}

// SafeMode reports whether global safe mode or the env kill switch is active.
func (r *Runtime) SafeMode() bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.safeMode
}

// SetSafeMode updates the in-memory safe-mode flag; callers run Reconcile to apply it.
func (r *Runtime) SetSafeMode(on bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.safeMode = on
	r.publishSnapshotLocked()
	r.mu.Unlock()
}

// CheckInUse invokes the plugin's InUse guard when active and force is false.
func (r *Runtime) CheckInUse(ctx context.Context, id string) (int, error) {
	r.mu.Lock()
	rec, ok := r.plugins[id]
	if !ok {
		r.mu.Unlock()
		return 0, fmt.Errorf("%w: %q", ErrPluginNotFound, id)
	}
	fn := rec.manifest.InUse
	active := rec.state == StateActive
	r.mu.Unlock()

	if !active || fn == nil {
		return 0, nil
	}
	n, err := callInUseSafe(ctx, fn)
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %v", ErrPluginInUse, id, err)
	}
	return n, nil
}

func callInUseSafe(ctx context.Context, fn func(context.Context) (int, error)) (n int, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("InUse panicked: %v", p)
		}
	}()
	return fn(ctx)
}

// Reconcile brings registered plugins to desired state:
//  1. Safe mode or ARTEX_PLUGINS=off disables all non-essential plugins.
//  2. Plugins being turned off (and their transitive dependents) dispose in LIFO order.
//  3. Remaining enabled plugins start in deterministic ID order once dependencies resolve.
func (r *Runtime) Reconcile(ctx context.Context, enabled map[string]bool, configs map[string]map[string]any, safeMode bool) {
	if r == nil {
		return
	}
	killAll := safeMode || DisabledByEnv()

	r.mu.Lock()
	r.safeMode = safeMode
	want := make(map[string]bool, len(r.plugins))
	for id, rec := range r.plugins {
		on := enabled[id]
		if killAll && !rec.manifest.Essential {
			on = false
		}
		if rec.manifest.Essential && enabled == nil {
			on = true
		}
		want[id] = on
	}

	// Collect active plugins that must stop: explicitly disabled, config changed,
	// or transitively dependent on a stopping plugin.
	stopSet := map[string]bool{}
	for id, rec := range r.plugins {
		if rec.state != StateActive {
			continue
		}
		if !want[id] {
			stopSet[id] = true
			continue
		}
		if rawCfg, ok := configs[id]; ok {
			merged := mergeConfig(rec.defaults, rawCfg)
			if !maps.Equal(rec.config, merged) {
				stopSet[id] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		stoppingSvcs := map[string]bool{}
		for id := range stopSet {
			for _, svc := range r.plugins[id].services {
				stoppingSvcs[svc] = true
			}
		}
		for id, rec := range r.plugins {
			if rec.state != StateActive || stopSet[id] {
				continue
			}
			for _, req := range rec.manifest.Requires {
				if stoppingSvcs[req] {
					stopSet[id] = true
					changed = true
					break
				}
			}
		}
	}

	// Sort stopping plugins by reverse application sequence (LIFO).
	stopping := make([]*pluginRecord, 0, len(stopSet))
	for id := range stopSet {
		stopping = append(stopping, r.plugins[id])
	}
	slices.SortFunc(stopping, func(a, b *pluginRecord) int {
		return b.order - a.order
	})
	var disposeQueue [][]func()
	for _, rec := range stopping {
		disposeQueue = append(disposeQueue, r.detachRecordLocked(rec, StateOff))
	}
	r.publishSnapshotLocked()
	r.mu.Unlock()

	for _, fns := range disposeQueue {
		runDisposesSafe(fns)
	}

	// Activate enabled plugins until fixed point in lexicographical ID order.
	r.mu.Lock()
	ids := slices.Sorted(maps.Keys(r.plugins))
	r.mu.Unlock()

	for {
		progressed := false
		for _, id := range ids {
			if !want[id] {
				r.mu.Lock()
				rec := r.plugins[id]
				if rec.state == StatePending || rec.state == StateFailed {
					rec.state = StateOff
					rec.missing = nil
					rec.errText = ""
				}
				r.mu.Unlock()
				continue
			}

			r.mu.Lock()
			rec := r.plugins[id]
			if rec.state == StateActive {
				r.mu.Unlock()
				continue
			}
			cfg := mergeConfig(rec.defaults, configs[id])
			if rec.state == StateFailed && maps.Equal(rec.config, cfg) {
				r.mu.Unlock()
				continue
			}
			if !compatibleAPI(rec.manifest.API, APIMajor) {
				rec.config = cfg
				rec.state = StateFailed
				rec.errText = fmt.Errorf("%w: %s", ErrIncompatibleAPI, rec.manifest.API).Error()
				r.mu.Unlock()
				continue
			}
			if rec.schema != nil {
				if err := rec.schema.Validate(cfg); err != nil {
					rec.config = cfg
					rec.state = StateFailed
					rec.errText = err.Error()
					r.mu.Unlock()
					continue
				}
			}
			var missing []string
			for _, req := range rec.manifest.Requires {
				if _, ok := r.services[req]; !ok {
					missing = append(missing, req)
				}
			}
			if len(missing) > 0 {
				rec.state = StatePending
				rec.missing = missing
				r.mu.Unlock()
				continue
			}
			rec.config = cfg
			rec.missing = nil
			rec.errText = ""
			pctx := &Ctx{
				rt:       r,
				pluginID: id,
				config:   cloneMap(cfg),
				ctx:      ctx,
			}
			applyFn := rec.manifest.Apply
			r.mu.Unlock()

			applyErr := callApplySafe(applyFn, pctx)
			if applyErr != nil {
				runDisposesSafe(pctx.disposes)
				r.mu.Lock()
				rec.state = StateFailed
				rec.errText = applyErr.Error()
				r.mu.Unlock()
				continue
			}

			r.mu.Lock()
			if err := r.commitPluginLocked(rec, pctx); err != nil {
				disposes := pctx.disposes
				rec.state = StateFailed
				rec.errText = err.Error()
				r.mu.Unlock()
				runDisposesSafe(disposes)
				continue
			}
			r.publishSnapshotLocked()
			r.mu.Unlock()
			progressed = true
		}
		if !progressed {
			break
		}
	}
}

func (r *Runtime) commitPluginLocked(rec *pluginRecord, pctx *Ctx) error {
	for name := range pctx.services {
		if existing, exists := r.services[name]; exists && existing != rec.manifest.ID {
			return fmt.Errorf("%w: %q (provided by %q)", ErrDuplicateService, name, existing)
		}
	}
	r.applySeq++
	rec.order = r.applySeq
	rec.state = StateActive
	rec.disposes = pctx.disposes
	rec.parts = append(rec.parts[:0], pctx.parts...)
	rec.hooks = append(rec.hooks[:0], pctx.hooks...)
	rec.events = append(rec.events[:0], pctx.events...)
	rec.services = rec.services[:0]
	for name, val := range pctx.services {
		r.services[name] = rec.manifest.ID
		r.svcVals[name] = val
		rec.services = append(rec.services, name)
	}
	return nil
}

func (r *Runtime) detachRecordLocked(rec *pluginRecord, next State) []func() {
	for _, svc := range rec.services {
		if r.services[svc] == rec.manifest.ID {
			delete(r.services, svc)
			delete(r.svcVals, svc)
		}
	}
	disposes := rec.disposes
	rec.disposes = nil
	rec.services = nil
	rec.parts = nil
	rec.hooks = nil
	rec.events = nil
	rec.missing = nil
	rec.state = next
	return disposes
}

func (r *Runtime) publishSnapshotLocked() {
	hooks := map[string][]registeredHook{}
	events := map[string][]registeredEvent{}
	for _, rec := range r.plugins {
		if rec.state != StateActive {
			continue
		}
		for _, h := range rec.hooks {
			hooks[h.hookName] = append(hooks[h.hookName], h)
		}
		for _, e := range rec.events {
			events[e.eventName] = append(events[e.eventName], e)
		}
	}
	for name, list := range hooks {
		slices.SortFunc(list, compareHooks)
		hooks[name] = list
	}
	for name, list := range events {
		slices.SortFunc(list, compareEvents)
		events[name] = list
	}
	parents := make(map[ScopeKey]ScopeKey, len(r.parents))
	maps.Copy(parents, r.parents)
	r.snap.Store(&snapshot{
		hooks:    hooks,
		events:   events,
		parents:  parents,
		disabled: r.safeMode || DisabledByEnv(),
	})
}

func callApplySafe(fn func(*Ctx) error, c *Ctx) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("Apply panicked: %v", p)
		}
	}()
	return fn(c)
}

func runDisposesSafe(fns []func()) {
	for i := len(fns) - 1; i >= 0; i-- {
		func(fn func()) {
			defer func() { _ = recover() }()
			fn()
		}(fns[i])
	}
}

// StatusOf returns a masked snapshot for a single plugin.
func (r *Runtime) StatusOf(id string) (Status, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.plugins[id]
	if !ok {
		return Status{}, false
	}
	return r.recordStatusLocked(rec), true
}

// List returns masked snapshots for all registered plugins sorted by ID.
func (r *Runtime) List() []Status {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := slices.Sorted(maps.Keys(r.plugins))
	out := make([]Status, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.recordStatusLocked(r.plugins[id]))
	}
	return out
}

func (r *Runtime) recordStatusLocked(rec *pluginRecord) Status {
	m := rec.manifest
	parts := rec.parts
	if len(parts) == 0 {
		parts = m.Parts
	}
	var errCount int64
	if r.trace != nil {
		errCount = r.trace.ErrorCount(m.ID)
	}
	return Status{
		ID:         m.ID,
		Name:       m.Name,
		Summary:    m.Summary,
		Category:   m.Category,
		State:      rec.state,
		Essential:  m.Essential,
		SetAt:      m.SetAt,
		Impacts:    slices.Clone(m.Impacts),
		Requires:   slices.Clone(m.Requires),
		Provides:   slices.Clone(m.Provides),
		Missing:    slices.Clone(rec.missing),
		Parts:      slices.Clone(parts),
		Schema:     rec.schema,
		Config:     maskConfig(rec.schema, rec.config),
		Error:      rec.errText,
		ErrorCount: errCount,
	}
}

// Ctx is passed to a plugin's Apply function. Registrations made through it are
// automatically attached to the plugin's lifecycle and disposed in LIFO order.
type Ctx struct {
	rt       *Runtime
	pluginID string
	scope    ScopeKey
	config   map[string]any
	ctx      context.Context

	disposes []func()
	services map[string]any
	parts    []Part
	hooks    []registeredHook
	events   []registeredEvent
	root     *Ctx // non-nil on scoped child views so registrations attach to owner
}

func (c *Ctx) owner() *Ctx {
	if c.root != nil {
		return c.root
	}
	return c
}

// Context returns the context supplied to Reconcile.
func (c *Ctx) Context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// PluginID returns the owning plugin's ID.
func (c *Ctx) PluginID() string { return c.pluginID }

// Config returns a copy of the validated configuration map.
func (c *Ctx) Config() map[string]any { return cloneMap(c.config) }

// OnDispose registers a cleanup callback executed in LIFO order on teardown.
func (c *Ctx) OnDispose(fn func()) {
	if fn == nil {
		return
	}
	o := c.owner()
	o.disposes = append(o.disposes, fn)
}

// Provide registers a named service value for dependent plugins.
func (c *Ctx) Provide(name string, svc any) error {
	o := c.owner()
	if o.services == nil {
		o.services = map[string]any{}
	}
	if _, exists := o.services[name]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateService, name)
	}
	o.services[name] = svc
	return nil
}

// Service looks up an already-active service provided by another plugin.
func (c *Ctx) Service(name string) (any, bool) {
	c.rt.mu.Lock()
	defer c.rt.mu.Unlock()
	val, ok := c.rt.svcVals[name]
	return val, ok
}

// Contribute registers a UI part contribution.
func (c *Ctx) Contribute(p Part) {
	o := c.owner()
	o.parts = append(o.parts, p)
}

// WithScope returns a child Ctx that attaches hooks to scope while keeping
// lifecycle ownership with the original plugin.
func (c *Ctx) WithScope(scope ScopeKey) *Ctx {
	return &Ctx{
		rt:       c.rt,
		pluginID: c.pluginID,
		scope:    scope,
		config:   c.config,
		ctx:      c.ctx,
		root:     c.owner(),
	}
}

// Trace records a redacted observability entry in the runtime ring buffer.
func (c *Ctx) Trace(entry TraceEntry) {
	if c.rt == nil || c.rt.trace == nil {
		return
	}
	if entry.PluginID == "" {
		entry.PluginID = c.pluginID
	}
	c.rt.trace.Record(entry)
}

// compatibleAPI checks caret ranges like "^1" or "^1.2" against APIMajor.
func compatibleAPI(spec string, major int) bool {
	s := strings.TrimSpace(spec)
	if s == "" {
		return true
	}
	s = strings.TrimPrefix(s, "^")
	parts := strings.SplitN(s, ".", 2)
	m, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	return m == major
}

func mergeConfig(defaults, override map[string]any) map[string]any {
	out := cloneMap(defaults)
	for k, v := range override {
		out[k] = v
	}
	return out
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}
