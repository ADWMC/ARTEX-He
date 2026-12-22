package pluginrt

import (
	"errors"
	"fmt"
)

// ScopeKey identifies a hierarchical plugin registration scope.
// Empty string is the global root scope.
type ScopeKey string

const GlobalScope ScopeKey = ""

// ErrScopeCycle is returned when BindScopeParent would create a parent cycle.
var ErrScopeCycle = errors.New("pluginrt: scope parent binding creates a cycle")

// AgentScope returns the scope key for an agent role.
func AgentScope(agentKey string) ScopeKey {
	if agentKey == "" {
		return GlobalScope
	}
	return ScopeKey("agent:" + agentKey)
}

// TaskScope returns the scope key for a task ID (GlobalScope when taskID <= 0).
func TaskScope(taskID int64) ScopeKey {
	if taskID <= 0 {
		return GlobalScope
	}
	return ScopeKey(fmt.Sprintf("task:%d", taskID))
}

// SessionScope returns the scope key for a session ID.
func SessionScope(sessionID string) ScopeKey {
	if sessionID == "" {
		return GlobalScope
	}
	return ScopeKey("session:" + sessionID)
}

// BindScopeParent binds child -> parent in the scope inheritance tree and
// rejects bindings that would introduce a cycle.
func (r *Runtime) BindScopeParent(child, parent ScopeKey) error {
	if child == GlobalScope {
		return fmt.Errorf("%w: global scope cannot have a parent", ErrScopeCycle)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if child == parent {
		return fmt.Errorf("%w: %q -> %q", ErrScopeCycle, child, parent)
	}
	for cur := parent; cur != GlobalScope; cur = r.parents[cur] {
		if cur == child {
			return fmt.Errorf("%w: %q -> %q", ErrScopeCycle, child, parent)
		}
	}
	r.parents[child] = parent
	r.publishSnapshotLocked()
	return nil
}

// UnbindScope removes child's parent binding to prevent memory growth when
// tasks or sessions terminate.
func (r *Runtime) UnbindScope(child ScopeKey) {
	if r == nil || child == GlobalScope {
		return
	}
	r.mu.Lock()
	if _, ok := r.parents[child]; ok {
		delete(r.parents, child)
		r.publishSnapshotLocked()
	}
	r.mu.Unlock()
}

// scopeChain returns the visible scopes from child up to GlobalScope.
func scopeChain(parents map[ScopeKey]ScopeKey, start ScopeKey) []ScopeKey {
	if start == GlobalScope {
		return []ScopeKey{GlobalScope}
	}
	chain := []ScopeKey{start}
	seen := map[ScopeKey]bool{start: true}
	for cur := parents[start]; cur != GlobalScope && !seen[cur]; cur = parents[cur] {
		seen[cur] = true
		chain = append(chain, cur)
	}
	chain = append(chain, GlobalScope)
	return chain
}
