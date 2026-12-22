package guard

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/pluginrt"
)

func TestGuardPluginCannotBypassDenyFloorAndCanBlockAllowedCall(t *testing.T) {
	ic := intercept.New(nil)
	ic.SetRulesForTest([]db.InterceptRule{{
		ID: 1, Name: "deny mkfs", Enabled: true, Priority: 10,
		MatchTarget: "tool_input", MatchType: "string", Action: "deny",
		Pattern: "mkfs", Message: "host anti-destruction floor",
	}})
	g := NewWithInterceptor(ic)

	rt := pluginrt.New()
	pluginCalled := false
	_ = rt.Register(pluginrt.Manifest{
		ID: "blocker",
		Apply: func(c *pluginrt.Ctx) error {
			pluginrt.RegisterWaterfall(c, pluginrt.HookToolPreUse, 10, func(ctx context.Context, call pluginrt.ToolCallDraft, next pluginrt.Next[pluginrt.ToolCallDraft]) (pluginrt.ToolCallDraft, error) {
				pluginCalled = true
				if call.ToolName == "blocked_by_plugin" {
					call.Blocked = true
					call.Reason = "denied by test plugin"
					return call, nil
				}
				call.Blocked = false
				return next(ctx, call)
			})
			return nil
		},
	})
	rt.Reconcile(context.Background(), map[string]bool{"blocker": true}, nil, false)
	g.SetPluginRuntime(rt)

	ctx := intercept.WithTargetScope(context.Background(), intercept.TargetScope{
		TaskID:  "1",
		Enabled: func() bool { return false },
	})

	// Built-in deny floor must block before plugins even run.
	blocked, _, _ := g.Hooks().PreToolUse(ctx, "Bash", json.RawMessage(`{"command":"mkfs.ext4 /dev/sda"}`))
	if !blocked {
		t.Fatal("expected deny floor to block despite plugin")
	}
	if pluginCalled {
		t.Fatal("plugin hook must not execute when a deny floor already rejected the call")
	}

	// Plugin may still block an otherwise-allowed call.
	plugBlocked, _, _ := g.Hooks().PreToolUse(ctx, "blocked_by_plugin", json.RawMessage(`{}`))
	if !plugBlocked || !pluginCalled {
		t.Fatalf("expected plugin to run and block allowed call, blocked=%v called=%v", plugBlocked, pluginCalled)
	}
}
