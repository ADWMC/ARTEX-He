package db

import (
	"strings"
	"testing"
)

// TestBuiltinRulePolicyLists pins the disabled/kept built-in rule names without
// a database: the exact names the v1-v7 and persistence seeds write, no
// duplicates, and no overlap between the disabled and kept lists.
func TestBuiltinRulePolicyLists(t *testing.T) {
	wantDisabled := map[string]bool{
		"[built-in] Persistent change: custom tool":                           true,
		"[built-in] Persistent change: MCP server":                            true,
		"[built-in] Persistent change: skill":                                 true,
		"[built-in] Pipe into a shell":                                        true,
		"[built-in] Unsafe deserialization":                                   true,
		"[built-in] Python import path from the workspace":                    true,
		"[built-in] Install from a target path or index":                      true,
		"[built-in] Workspace command helper":                                 true,
		"[built-in] Recursive force delete rm -rf":                            true,
		"[built-in] SQL DROP DATABASE / TABLE / SCHEMA":                       true,
		"[built-in] SQL TRUNCATE":                                             true,
		"[built-in] MongoDB drop / dropDatabase":                              true,
		"[built-in] Redis FLUSHALL / FLUSHDB":                                 true,
		"[built-in] curl / wget sending DELETE requests":                      true,
		"[built-in] Python HTTP client DELETE (requests/httpx/aiohttp)":       true,
		"[built-in] Declaring the HTTP DELETE method in scripts (JS/generic)": true,
		"[built-in] Bulk clear / wipe endpoint paths":                         true,
		"[built-in] Delete-style endpoint paths":                              true,
	}
	kept := map[string]bool{}
	for _, name := range mustKeepEnabledBuiltinRules {
		if kept[name] {
			t.Errorf("duplicate kept rule %q", name)
		}
		kept[name] = true
	}
	seen := map[string]bool{}
	for _, name := range disabledBuiltinInterceptRuleNames {
		if !strings.HasPrefix(name, "[built-in] ") {
			t.Errorf("disabled rule %q is not an exact built-in name", name)
		}
		if seen[name] {
			t.Errorf("duplicate disabled rule %q", name)
		}
		seen[name] = true
		if kept[name] {
			t.Errorf("rule %q is in both the disabled and kept lists", name)
		}
		if !wantDisabled[name] {
			t.Errorf("unexpected disabled rule %q", name)
		}
	}
	for name := range wantDisabled {
		if !seen[name] {
			t.Errorf("required disabled rule %q is missing", name)
		}
	}
}

// mustKeepEnabledBuiltinRules lists the host anti-destruction built-in intercept
// rules that the built-in rule policy always keeps enabled.
var mustKeepEnabledBuiltinRules = []string{
	"[built-in] Delete critical system directories",
	"[built-in] Disk formatting mkfs",
	"[built-in] Overwrite disk device dd",
	"[built-in] Fork bomb",
	"[built-in] Shutdown / reboot",
	"[built-in] Kill all processes",
	"[built-in] Disk wipe shred / wipe",
	"[built-in] Flush firewall rules",
	"[built-in] Destructive system commands",
}

func builtinRuleState(t *testing.T, d *DB, name string) (int, bool) {
	t.Helper()
	var count int
	var enabled bool
	if err := d.QueryRow(`SELECT count(*), COALESCE(bool_or(enabled), false) FROM intercept_rules WHERE name=$1`, name).Scan(&count, &enabled); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return count, enabled
}

// A fresh database seeds the noisy/ask built-in rules disabled, keeps the host
// anti-destruction rules enabled, and keeps all four built-in asset block rules
// enabled.
func TestBuiltinRulePolicyFreshInstall(t *testing.T) {
	d, err := Open(scratchDSN(t, "rule_policy_fresh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	for _, name := range disabledBuiltinInterceptRuleNames {
		count, enabled := builtinRuleState(t, d, name)
		if count != 1 {
			t.Errorf("%s: %d rows, want 1", name, count)
		}
		if enabled {
			t.Errorf("%s: enabled=true, want seeded disabled", name)
		}
	}
	for _, name := range mustKeepEnabledBuiltinRules {
		count, enabled := builtinRuleState(t, d, name)
		if count != 1 {
			t.Errorf("%s: %d rows, want 1", name, count)
		}
		if !enabled {
			t.Errorf("%s: enabled=false, want enabled", name)
		}
	}

	wantAssetPatterns := []string{".gov", ".gov.cn", ".edu", ".edu.cn"}
	for _, pattern := range wantAssetPatterns {
		var count int
		var enabled, builtin bool
		if err := d.QueryRow(`SELECT count(*), COALESCE(bool_or(enabled), false), COALESCE(bool_or(builtin), false) FROM asset_intercept_rules WHERE pattern=$1`, pattern).Scan(&count, &enabled, &builtin); err != nil {
			t.Fatalf("asset rule %q: %v", pattern, err)
		}
		if count != 1 || !enabled || !builtin {
			t.Errorf("asset rule %q: count=%d enabled=%v builtin=%v, want one enabled built-in row", pattern, count, enabled, builtin)
		}
	}
}

// The v8 seed turns the noisy/ask built-in rules off on a database that already
// ran v1-v7 and the persistence seed. It matches exact built-in names, so a
// user-created rule is untouched, a deleted rule is not recreated, and the
// one-shot settings flag keeps a later operator re-enable.
func TestSeedDefaultInterceptRulesV8DisablesExistingRules(t *testing.T) {
	d, err := Open(scratchDSN(t, "rule_policy_v8"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	// Simulate an older database where the seeds had inserted these rows enabled.
	for _, name := range disabledBuiltinInterceptRuleNames {
		if _, err := d.Exec(`UPDATE intercept_rules SET enabled=true WHERE name=$1`, name); err != nil {
			t.Fatalf("enable %s: %v", name, err)
		}
	}
	custom, err := d.CreateInterceptRule("custom DROP probe", "tool_input", "regex", `(?i)DROP\s+TABLE`, "deny", "custom user rule", 80, true, false, 60, "deny")
	if err != nil {
		t.Fatalf("create custom rule: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteInterceptRule(custom.ID) })
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_default_rules_v8'`); err != nil {
		t.Fatal(err)
	}
	if err := d.seedDefaultInterceptRulesV8(); err != nil {
		t.Fatal(err)
	}
	for _, name := range disabledBuiltinInterceptRuleNames {
		count, enabled := builtinRuleState(t, d, name)
		if count != 1 {
			t.Errorf("%s: %d rows, want 1", name, count)
		}
		if enabled {
			t.Errorf("%s: still enabled after v8", name)
		}
	}
	for _, name := range mustKeepEnabledBuiltinRules {
		count, enabled := builtinRuleState(t, d, name)
		if count != 1 || !enabled {
			t.Errorf("%s: count=%d enabled=%v, want kept enabled", name, count, enabled)
		}
	}
	var customEnabled bool
	if err := d.QueryRow(`SELECT enabled FROM intercept_rules WHERE id=$1`, custom.ID).Scan(&customEnabled); err != nil {
		t.Fatalf("custom rule: %v", err)
	}
	if !customEnabled {
		t.Error("a user-created rule was disabled by v8")
	}
	if v, _, _ := d.GetSetting("intercept_default_rules_v8"); v != "done" {
		t.Errorf("intercept_default_rules_v8 = %q, want done", v)
	}

	// The flag gates the seed: a later operator re-enable is not undone, and a
	// deleted built-in rule is not recreated.
	const reenabled = "[built-in] Pipe into a shell"
	const deleted = "[built-in] Redis FLUSHALL / FLUSHDB"
	if _, err := d.Exec(`UPDATE intercept_rules SET enabled=true WHERE name=$1`, reenabled); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM intercept_rules WHERE name=$1`, deleted); err != nil {
		t.Fatal(err)
	}
	if err := d.seedDefaultInterceptRulesV8(); err != nil {
		t.Fatal(err)
	}
	if _, enabled := builtinRuleState(t, d, reenabled); !enabled {
		t.Error("a second run undid the operator's re-enable")
	}
	if count, _ := builtinRuleState(t, d, deleted); count != 0 {
		t.Errorf("v8 recreated a deleted rule: %d rows", count)
	}
}
