package db

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRotateSecretKeyAtomicallyReencryptsAndInvalidatesSessions(t *testing.T) {
	// Use a dedicated scratch database and restore the package-level secret box
	// so rotating to a random key never affects other tests sharing testSecretKey.
	prevBox := activeSecretBox.Load()
	prevTrace := trafficTraceKey.Load()
	t.Cleanup(func() {
		activeSecretBox.Store(prevBox)
		trafficTraceKey.Store(prevTrace)
	})

	d, err := Open(scratchDSN(t, "rotate_secrets"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	keyDir := t.TempDir()
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	if _, err := rand.Read(keyA); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(keyB); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "secret.key"), []byte(base64.StdEncoding.EncodeToString(keyA)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SECRET_KEY", "")
	if err := d.InitSecrets(keyDir); err != nil {
		t.Fatalf("InitSecrets(keyA): %v", err)
	}

	// Insert encrypted secrets across tables and settings.
	task, err := d.CreateTask("rotate-fixture", "verify key rotation", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if _, err := d.UpsertTaskCredential(task.ID, TaskCredentialInput{
		Domain: "rotate.example.test", Username: "alice", Password: "super-secret-rotate-pw", Source: "user",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting("global_proxy", "http://u:rotate-proxy-pass@127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.SetSetting("global_proxy", "") })
	poolEntry, err := d.CreateProxyPoolEntry("rotate-pool", "http://u:rotate-pool-pass@pool.example.test:3128", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteProxyPoolEntry(poolEntry.ID) })

	// A live session of any user is revoked in the rotation transaction.
	artex, err := d.GetUserByUsername("ARTEX")
	if err != nil || artex == nil {
		t.Fatalf("ARTEX user: %v, %v", artex, err)
	}
	sessID := fmt.Sprintf("rotate-session-%d", time.Now().UnixNano())
	if _, err := d.CreateSession(sessID, artex.ID, time.Now().Add(time.Hour), "", ""); err != nil {
		t.Fatal(err)
	}

	rotated, newVer, err := d.RotateSecretKey(context.Background(), keyA, keyB, true)
	if err != nil {
		t.Fatalf("RotateSecretKey: %v", err)
	}
	if rotated < 2 {
		t.Fatalf("rotated=%d, want >= 2", rotated)
	}
	if newVer < 1 {
		t.Fatalf("newPwdVersion=%d, want >= 1", newVer)
	}
	if sess, err := d.GetSession(sessID); err != nil || sess == nil || sess.RevokedAt == nil {
		t.Fatalf("session after rotation = %+v err=%v, want revoked", sess, err)
	}

	// Old key A must now fail InitSecrets check.
	if err := d.InitSecrets(keyDir); err == nil {
		t.Fatal("InitSecrets with old keyA succeeded after rotation; expected failure")
	}

	// New key B must pass InitSecrets and decrypt every secret cleanly.
	if err := os.WriteFile(filepath.Join(keyDir, "secret.key"), []byte(base64.StdEncoding.EncodeToString(keyB)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.InitSecrets(keyDir); err != nil {
		t.Fatalf("InitSecrets(keyB): %v", err)
	}
	creds, err := d.TaskCredentials(task.ID)
	if err != nil || len(creds) != 1 || creds[0].Password != "super-secret-rotate-pw" {
		t.Fatalf("credentials after rotation = %+v err=%v", creds, err)
	}
	proxyVal, ok, err := d.GetSetting("global_proxy")
	if err != nil || !ok || proxyVal != "http://u:rotate-proxy-pass@127.0.0.1:8080" {
		t.Fatalf("global_proxy after rotation = %q ok=%v err=%v", proxyVal, ok, err)
	}

	// The pool address reads back, and its uniqueness hash follows the new key.
	if e, err := d.GetProxyPoolEntry(poolEntry.ID); err != nil || e.Address != poolEntry.Address {
		t.Fatalf("pool entry after rotation = %+v err=%v", e, err)
	}
	if _, err := d.CreateProxyPoolEntry("rotate-pool-dup", poolEntry.Address, true); !errors.Is(err, ErrProxyPoolDuplicate) {
		t.Fatalf("duplicate pool address after rotation: %v", err)
	}
}

func TestTaskTargetGateDefaultsOffWhenScoped(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	defer d.Close()

	checkStored := func(name string, task *Task, wantGate, wantOptOut bool) {
		t.Helper()
		var gate, optOut bool
		if err := d.QueryRow(`SELECT target_gate, target_gate_opt_out FROM tasks WHERE id=$1`, task.ID).Scan(&gate, &optOut); err != nil {
			t.Fatalf("%s: query task: %v", name, err)
		}
		if task.TargetGate != wantGate || gate != wantGate {
			t.Fatalf("%s: TargetGate=%v stored=%v, want %v", name, task.TargetGate, gate, wantGate)
		}
		if optOut != wantOptOut {
			t.Fatalf("%s: target_gate_opt_out=%v, want %v", name, optOut, wantOptOut)
		}
	}
	on, off := true, false

	// Unscoped task defaults OFF and is not an explicit opt-out.
	unscoped, err := d.CreateTaskWithOptions("unscoped", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(unscoped.ID) })
	checkStored("unscoped default", unscoped, false, false)

	// Task scoped with InterceptRules also defaults OFF, not an explicit opt-out.
	rules := []TaskInterceptRuleInput{{Enabled: true, Action: "allow", Kind: "exact_domain", Pattern: "scoped.example.test"}}
	byRules, err := d.CreateTaskWithOptions("scoped-rules", "goal", TaskCreateOptions{InterceptRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(byRules.ID) })
	checkStored("scoped rules default", byRules, false, false)

	// An explicit true pointer still turns the gate ON.
	gated, err := d.CreateTaskWithOptions("scoped-gated", "goal", TaskCreateOptions{InterceptRules: rules, TargetGate: &on})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(gated.ID) })
	checkStored("scoped explicit on", gated, true, false)

	// Explicit false on a scoped task is an explicit opt-out and stays OFF.
	optedOut, err := d.CreateTaskWithOptions("scoped-optout", "goal", TaskCreateOptions{InterceptRules: rules, TargetGate: &off})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(optedOut.ID) })
	checkStored("scoped explicit off", optedOut, false, true)

	// Task scoped with CompanyIDs also defaults OFF.
	compName := fmt.Sprintf("Scoped Target Gate Co %d", time.Now().UnixNano())
	compID, _, _, _, _, err := d.Companies().CreateCompanyWithScope(compName, "", []ScopeInput{{Kind: "domain", Value: "co.example.test"}}, "test", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Companies().DeleteCompany(compID) })
	byCompany, err := d.CreateTaskWithOptions("scoped-company", "goal", TaskCreateOptions{CompanyIDs: []int64{compID}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(byCompany.ID) })
	checkStored("scoped company default", byCompany, false, false)
}
