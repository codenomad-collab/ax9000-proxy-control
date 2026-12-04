package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestRuntimeBudgetPreservesLedgerAndSurvivesRestart(t *testing.T) {
	g := routingTestGuard(t)
	if err := g.reserveProbe(); err != nil {
		t.Fatal(err)
	}
	ledger, _ := os.ReadFile(g.statePath)
	revision := g.policyRevision
	if err := g.updateBudget(10<<30, revision); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(g.statePath)
	if !bytes.Equal(ledger, after) || g.state.Spent != 8<<20 {
		t.Fatal("budget update changed spend ledger")
	}
	if got := g.status(); got["budget_bytes"] != int64(10<<30) || got["previous_budget_bytes"] != int64(32<<20) {
		t.Fatal("runtime limit or undo value was not updated", got)
	}
	for range 5 {
		if err := g.reserveProbe(); err != nil {
			t.Fatal("old limit still enforced", err)
		}
	}
	restarted := newRoutingGuard(g.app)
	if restarted.policy.DailyBytes != 10<<30 || restarted.state.Spent != 48<<20 {
		t.Fatal("restart lost budget or spend")
	}
	ledger, _ = os.ReadFile(g.statePath)
	if err := g.updateBudget(16<<20, g.policyRevision); err != nil {
		t.Fatal(err)
	}
	if err := g.reserveProbe(); err == nil || g.state.Spent != 48<<20 {
		t.Fatal("lowering limit refunded spend or allowed excess traffic")
	}
	after, _ = os.ReadFile(g.statePath)
	if !bytes.Equal(ledger, after) {
		t.Fatal("lowering limit rewrote ledger")
	}
}

func TestRuntimeBudgetConflictAndWriteFailureLeaveFilesIntact(t *testing.T) {
	g := routingTestGuard(t)
	if err := g.reserveProbe(); err != nil {
		t.Fatal(err)
	}
	policy, _ := os.ReadFile(g.policyPath)
	ledger, _ := os.ReadFile(g.statePath)
	originalRevision, originalLimit := g.policyRevision, g.policy.DailyBytes
	g.writePolicy = func(string, []byte, os.FileMode) error { return os.ErrPermission }
	if err := g.updateBudget(2<<30, originalRevision); err == nil {
		t.Fatal("failed write reported success")
	}
	after, _ := os.ReadFile(g.policyPath)
	if !bytes.Equal(policy, after) || g.policyRevision != originalRevision || g.policy.DailyBytes != originalLimit {
		t.Fatal("failed write changed policy or runtime")
	}
	g.writePolicy = writeFileAtomic
	changed := append([]byte(" \n"), policy...)
	if err := os.WriteFile(g.policyPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := g.updateBudget(2<<30, originalRevision); !errors.Is(err, errRoutingPolicyConflict) {
		t.Fatal("external policy change was overwritten", err)
	}
	after, _ = os.ReadFile(g.policyPath)
	if !bytes.Equal(changed, after) {
		t.Fatal("conflict overwrote external changes")
	}
	after, _ = os.ReadFile(g.statePath)
	if !bytes.Equal(ledger, after) {
		t.Fatal("failed update changed ledger")
	}
}

func TestRuntimeBudgetConcurrentEditorsAndReservations(t *testing.T) {
	g := routingTestGuard(t)
	revision := g.policyRevision
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, size := range []int64{2 << 30, 3 << 30} {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- g.updateBudget(size, revision) }()
	}
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		} else if !errors.Is(err, errRoutingPolicyConflict) && !errors.Is(err, errRoutingBudgetBusy) {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatal("concurrent editors overwrote each other", success)
	}
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = g.reserveProbe(); _ = g.status() }()
	}
	wg.Wait()
	if g.state.Spent != 20*(8<<20) {
		t.Fatal("lost concurrent reservations", g.state.Spent)
	}
}

func TestRuntimeBudgetPreservesUnknownPolicyFieldsAndNoop(t *testing.T) {
	g := routingTestGuard(t)
	b, _ := os.ReadFile(g.policyPath)
	var data map[string]any
	_ = json.Unmarshal(b, &data)
	data["operator_note"] = "keep this metadata"
	b, _ = json.Marshal(data)
	_ = os.WriteFile(g.policyPath, b, 0600)
	g = newRoutingGuard(g.app)
	if err := g.updateBudget(g.policy.DailyBytes, g.policyRevision); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(g.policyPath)
	if !bytes.Equal(b, after) {
		t.Fatal("no-op rewrote policy")
	}
	if err := g.updateBudget(2<<30, g.policyRevision); err != nil {
		t.Fatal(err)
	}
	after, _ = os.ReadFile(g.policyPath)
	data = nil
	_ = json.Unmarshal(after, &data)
	if data["operator_note"] != "keep this metadata" {
		t.Fatal("unrelated policy metadata was dropped")
	}
}

func TestBudgetEndpointAuthValidationAndLiveApplication(t *testing.T) {
	for _, tc := range []struct {
		name, method, body string
		auth, csrf         bool
		want               int
	}{
		{"unauthenticated", "POST", `{"daily_bytes":2147483648,"revision":"REV"}`, false, false, 401},
		{"csrf", "POST", `{"daily_bytes":2147483648,"revision":"REV"}`, true, false, 403},
		{"method", "GET", "", true, false, 405},
		{"above maximum", "POST", `{"daily_bytes":10737418241,"revision":"REV"}`, true, true, 400},
		{"negative", "POST", `{"daily_bytes":-1,"revision":"REV"}`, true, true, 400},
		{"fraction", "POST", `{"daily_bytes":1.5,"revision":"REV"}`, true, true, 400},
		{"extra fields", "POST", `{"daily_bytes":2147483648,"revision":"REV","enabled":false}`, true, true, 400},
		{"trailing JSON", "POST", `{"daily_bytes":2147483648,"revision":"REV"}{}`, true, true, 400},
		{"large body", "POST", strings.Repeat(" ", 4100), true, true, 400},
		{"stale revision", "POST", `{"daily_bytes":2147483648,"revision":"0000000000000000000000000000000000000000000000000000000000000000"}`, true, true, 409},
		{"valid", "POST", `{"daily_bytes":10737418240,"revision":"REV"}`, true, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := routingTestGuard(t)
			cfg := testConfig("test-password")
			a := newApp(cfg)
			a.routing, g.app = g, a
			id, csrf, _, err := a.auth.create()
			if err != nil {
				t.Fatal(err)
			}
			body := strings.ReplaceAll(tc.body, "REV", g.policyRevision)
			req := httptest.NewRequest(tc.method, "/api/routing-guard/budget", strings.NewReader(body))
			req.Host = cfg.Listen
			if tc.auth {
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: id})
			}
			if tc.csrf {
				req.Header.Set("X-CSRF-Token", csrf)
			}
			res := httptest.NewRecorder()
			a.routes().ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("got %d want %d: %s", res.Code, tc.want, res.Body)
			}
			if tc.want == 200 {
				if g.policy.DailyBytes != 10<<30 {
					t.Fatal("live policy not updated")
				}
			} else if g.policy.DailyBytes != 32<<20 {
				t.Fatal("rejected request changed policy")
			}
		})
	}
}
