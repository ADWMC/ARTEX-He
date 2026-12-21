package intercept

import (
	"context"
	"fmt"
	"time"

	"github.com/Autumn-27/artex/db"
)

// CheckAssetBlocks applies the asset block rules (the global rules and, for a
// task scope, the task's own) to the targets and URLs a tool call declares. It
// is the deny-rule half of the target gate for callers that run with the gate
// off (the default direct-execution path): a matching rule blocks the call and
// records a denied row exactly as it does when the gate is on, while no
// approval request is opened, no pin or grant is consulted and no name is
// resolved.
//
// A rule store that cannot be read fails closed with TargetGateUnavailable. A
// call that declares no target returns at once without reading the store.
func (i *Interceptor) CheckAssetBlocks(ctx context.Context, scope TargetScope, toolName string, input []byte) TargetResult {
	if i == nil || i.targets == nil {
		return TargetResult{}
	}
	declared := extractDeclared(toolName, input)
	if len(declared.targets) == 0 && len(declared.urls) == 0 {
		return TargetResult{}
	}
	ref := db.TargetScopeRef{}
	if scope.TaskID != "" || scope.ConversationID != 0 {
		if r, err := scope.ref(); err == nil {
			ref = r
		}
	}
	c := &targetCheck{i: i, ctx: ctx, ref: ref, tool: toolName, input: input, urls: declared.urls}
	rules, err := i.targets.BlockRules(ref)
	if err != nil {
		first := Target{}
		if len(declared.targets) > 0 {
			first = declared.targets[0]
		}
		ct := &checkedTarget{Target: first}
		_, res := c.block(TargetGateUnavailable, "gate_unavailable", ct, "the asset rules could not be read: "+err.Error())
		return res
	}
	if rule, u, hit := db.MatchAssetInterceptRules(rules, nil, nil, declared.urls); hit {
		ct := &checkedTarget{}
		if t, ok := NormalizeTarget(u); ok {
			ct.Target = t
		}
		_, res := c.block(TargetRuleBlocked, "rule_blocked", ct, fmt.Sprintf("%s is blocked by an asset rule. %s", u, rule.Reason()))
		return res
	}
	for _, t := range declared.targets {
		ct := &checkedTarget{Target: t}
		if t.Kind != TargetDomain {
			ct.ips, ct.resolver, ct.resolvedAt = []string{t.Host}, literalResolver, time.Now().UTC()
		}
		if rule, hit := blockRule(rules, ct); hit {
			_, res := c.block(TargetRuleBlocked, "rule_blocked", ct, fmt.Sprintf("%s is blocked by an asset rule. %s", t, rule.Reason()))
			return res
		}
	}
	return TargetResult{}
}
