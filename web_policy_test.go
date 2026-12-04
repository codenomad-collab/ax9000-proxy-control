package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestDomainPolicyOwnershipAndAIPriority(t *testing.T) {
	p := routingTestPolicy(t.TempDir())
	p.DomainRules = []domainPolicyRule{{"google.com", "suffix", "DIRECT"}, {"mathufo.com", "suffix", "DIRECT"}}
	pools := map[string][]string{}
	for _, g := range p.Groups {
		pools[g.Name] = g.Nodes
	}
	b, e := renderRoutingConfig(routingOriginal(), p, pools)
	if e != nil {
		t.Fatal(e)
	}
	var doc yaml.Node
	_ = yaml.Unmarshal(b, &doc)
	rules := yamlField(doc.Content[0], "rules")
	ai, custom := -1, -1
	for i, n := range rules.Content {
		if n.Value == "DOMAIN-SUFFIX,gemini.google.com,AI-US-STABLE" {
			ai = i
		}
		if n.Value == "DOMAIN-SUFFIX,google.com,DIRECT" {
			custom = i
		}
	}
	if ai < 0 || custom < ai {
		t.Fatal("broad rule diverted protected AI")
	}
	p.DomainRules = nil
	clean, e := renderRoutingConfig(b, p, pools)
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(clean, []byte("DOMAIN-SUFFIX,mathufo.com,DIRECT")) || !bytes.Contains(clean, []byte("DOMAIN-SUFFIX,cloud-backup.cn,DIRECT")) {
		t.Fatal("owned rule removal damaged existing rule")
	}
	p.DomainRules = []domainPolicyRule{{"github.com", "suffix", "DIRECT"}}
	if _, e = renderRoutingConfig(clean, p, pools); e == nil {
		t.Fatal("protected AI diversion accepted")
	}
}
func TestEditablePolicyValidationAndRegionFilter(t *testing.T) {
	p := routingTestPolicy(t.TempDir())
	b, _ := json.Marshal(p)
	valid, _, e := policyJSONWithSettings(b, policyEditable(p))
	if e != nil || len(valid) == 0 {
		t.Fatal(e)
	}
	for _, mutate := range []func(*editablePolicy){func(s *editablePolicy) { s.DailyBytes = 0 }, func(s *editablePolicy) { s.CheckSeconds = 0 }, func(s *editablePolicy) { s.ImprovementPercent = 100 }, func(s *editablePolicy) { s.AllowedRegions = []string{"ZZ"} }, func(s *editablePolicy) { s.CandidateFilter = "[" }, func(s *editablePolicy) { s.DomainRules = []domainPolicyRule{{"example.com", "suffix", "SOME-NODE"}} }} {
		s := policyEditable(p)
		mutate(&s)
		if _, _, e = policyJSONWithSettings(b, s); e == nil {
			t.Fatal("invalid settings accepted", s)
		}
	}
	g := routingTestGuard(t)
	g.policy.AllowedRegions = []string{"US"}
	nodes := g.eligible([]routingProxy{{Name: "🇯🇵日本 | 电信推荐", Type: "Hysteria2"}, {Name: "🇺🇸美国 | 电信推荐", Type: "Hysteria2"}, {Name: "🇺🇸美国 | 合适下载 电信推荐", Type: "Hysteria2"}})
	if len(nodes) != 1 || !strings.Contains(nodes[0].Name, "🇺🇸") {
		t.Fatal("region or hard exclusion not enforced", nodes)
	}
}

type policyFixture struct {
	g          *routingGuard
	a          *App
	request    func(string, any) (int, []byte)
	reloads    atomic.Int64
	failReload atomic.Bool
	omitRules  atomic.Bool
	mu         sync.Mutex
	pins       map[string]string
}

func newPolicyFixture(t *testing.T) *policyFixture {
	t.Helper()
	g := routingTestGuard(t)
	f := &policyFixture{g: g, a: g.app, pins: map[string]string{}}
	root := g.policy.Root
	_ = os.MkdirAll(filepath.Join(root, "yamls"), 0700)
	for _, n := range []string{"config.yaml", "config.yaml.template"} {
		if e := os.WriteFile(filepath.Join(root, "yamls", n), routingOriginal(), 0600); e != nil {
			t.Fatal(e)
		}
	}
	cfg := testConfig("policy-test-password")
	cfg.RoutingGuardPolicyPath = g.policyPath
	cfg.Listen = "127.0.0.1:9098"
	cfg.ShellCrashConfigPaths = []string{filepath.Join(root, "yamls/config.yaml")}
	g.app = newApp(cfg)
	g.app.routing = g
	f.a = g.app
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"version":"fixture"}`))
			return
		}
		if r.URL.Path == "/configs" {
			f.reloads.Add(1)
			if f.failReload.Swap(false) {
				http.Error(w, "injected reload failure", 500)
				return
			}
			f.pins = map[string]string{}
			w.WriteHeader(204)
			return
		}
		if r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/proxies/") {
			var v struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&v)
			f.pins[strings.TrimPrefix(r.URL.Path, "/proxies/")] = v.Name
			w.WriteHeader(204)
			return
		}
		if r.Method == "DELETE" {
			delete(f.pins, strings.TrimPrefix(r.URL.Path, "/proxies/"))
			w.WriteHeader(204)
			return
		}
		if r.URL.Path == "/rules" {
			if f.omitRules.Load() {
				_, _ = w.Write([]byte(`{"rules":[]}`))
				return
			}
			b, _ := os.ReadFile(filepath.Join(root, "yamls/config.yaml"))
			var doc struct {
				Rules []string `yaml:"rules"`
			}
			_ = yaml.Unmarshal(b, &doc)
			rules := []map[string]string{}
			for _, s := range doc.Rules {
				p := strings.Split(s, ",")
				if len(p) >= 3 {
					rules = append(rules, map[string]string{"type": p[0], "payload": p[1], "proxy": p[2]})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rules": rules})
			return
		}
		if r.URL.Path == "/proxies" {
			snap := map[string]map[string]any{}
			for _, p := range g.policy.Groups {
				names := []string{}
				for i, n := range g.state.Groups[p.Name].Nodes {
					child := routingChild(p.Name, i)
					names = append(names, child)
					snap[child] = map[string]any{"all": []string{n}, "now": n}
				}
				snap[p.Name] = map[string]any{"type": "Fallback", "all": names, "now": names[0], "fixed": f.pins[p.Name]}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"proxies": snap})
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(server.Close)
	g.app.cfg.MihomoControllerURL = server.URL
	g.validateConfig = func(context.Context, string, string) error { return nil }
	id, csrf, _, e := g.app.auth.create()
	if e != nil {
		t.Fatal(e)
	}
	f.request = func(path string, data any) (int, []byte) {
		b, _ := json.Marshal(data)
		req := httptest.NewRequest("POST", path, bytes.NewReader(b))
		req.Host = cfg.Listen
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: id})
		req.Header.Set("X-CSRF-Token", csrf)
		res := httptest.NewRecorder()
		g.app.routes().ServeHTTP(res, req)
		return res.Code, res.Body.Bytes()
	}
	return f
}
func (f *policyFixture) draft(t *testing.T) webPolicyRequest {
	t.Helper()
	req := webPolicyRequest{Revision: f.g.policyRevision, Settings: policyEditable(f.g.policy)}
	req.Settings.CheckSeconds = 45
	req.Settings.ImprovementPercent = 40
	req.Settings.DomainRules = []domainPolicyRule{{"mathufo.com", "suffix", "DIRECT"}}
	code, b := f.request("/api/policy/preview", req)
	if code != 200 {
		t.Fatalf("preview %d %s", code, b)
	}
	var result struct {
		Preview string `json:"preview"`
	}
	_ = json.Unmarshal(b, &result)
	req.Preview = result.Preview
	return req
}
func TestWebPolicyAppliesWithPreservedLedgerAndRestart(t *testing.T) {
	f := newPolicyFixture(t)
	if e := f.g.reserveProbe(); e != nil {
		t.Fatal(e)
	}
	ledger, _ := os.ReadFile(f.g.statePath)
	req := f.draft(t)
	code, b := f.request("/api/policy/apply", req)
	if code != 200 {
		t.Fatalf("apply %d %s", code, b)
	}
	after, _ := os.ReadFile(f.g.statePath)
	if !bytes.Equal(ledger, after) || f.g.state.Spent != 8<<20 {
		t.Fatal("policy apply changed spend ledger")
	}
	if f.g.policy.CheckSeconds != 45 || f.g.policy.ImprovementPercent != 40 || f.reloads.Load() != 1 {
		t.Fatal("runtime settings or reload missing")
	}
	restarted := newRoutingGuard(f.a)
	if restarted.policy.CheckSeconds != 45 || len(restarted.policy.DomainRules) != 1 || restarted.state.Spent != 8<<20 {
		t.Fatal("saved policy failed to survive restart")
	}
	for _, file := range []string{"config.yaml", "config.yaml.template"} {
		b, _ := os.ReadFile(filepath.Join(f.g.policy.Root, "yamls", file))
		if !bytes.Contains(b, []byte("DOMAIN-SUFFIX,mathufo.com,DIRECT")) {
			t.Fatal("domain policy missing", file)
		}
	}
}
func TestWebPolicyRollbackOnReloadValidationAndWriteFailures(t *testing.T) {
	for _, mode := range []string{"validation", "reload", "policy-write", "live-rules"} {
		t.Run(mode, func(t *testing.T) {
			f := newPolicyFixture(t)
			req := f.draft(t)
			before, _ := os.ReadFile(f.g.policyPath)
			revision := f.g.policyRevision
			if mode == "validation" {
				f.g.validateConfig = func(context.Context, string, string) error { return errors.New("invalid config") }
			}
			if mode == "live-rules" {
				f.omitRules.Store(true)
			}
			if mode == "reload" {
				f.failReload.Store(true)
			}
			if mode == "policy-write" {
				f.g.writePolicy = func(string, []byte, os.FileMode) error { return os.ErrPermission }
			}
			code, _ := f.request("/api/policy/apply", req)
			if code != 409 {
				t.Fatal("failed transaction accepted", code)
			}
			current, _ := os.ReadFile(f.g.policyPath)
			if !bytes.Equal(current, before) || f.g.policyRevision != revision || f.g.policy.CheckSeconds != 60 {
				t.Fatal("failed transaction changed policy")
			}
			for _, n := range []string{"config.yaml", "config.yaml.template"} {
				b, _ := os.ReadFile(filepath.Join(f.g.policy.Root, "yamls", n))
				if !bytes.Equal(b, routingOriginal()) {
					t.Fatal("failed transaction left edited config", n)
				}
			}
		})
	}
}
func TestWebPolicyRejectsStalePreviewAndConcurrentWriter(t *testing.T) {
	f := newPolicyFixture(t)
	req := f.draft(t)
	template := filepath.Join(f.g.policy.Root, "yamls/config.yaml.template")
	_ = os.WriteFile(template, append(routingOriginal(), []byte("# external edit\n")...), 0600)
	if code, _ := f.request("/api/policy/apply", req); code != 409 {
		t.Fatal("stale YAML preview accepted")
	}
	req = f.draft(t)
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); c, _ := f.request("/api/policy/apply", req); codes <- c }()
	}
	wg.Wait()
	close(codes)
	ok, conflict := 0, 0
	for c := range codes {
		if c == 200 {
			ok++
		}
		if c == 409 {
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatal("concurrent updates not serialized", ok, conflict)
	}
}

func TestWebPolicyWhilePausedPreservesManualPin(t *testing.T) {
	f := newPolicyFixture(t)
	f.g.state.Enabled = false
	pin := routingChild("X-STABLE", 0)
	f.pins["X-STABLE"] = pin
	req := f.draft(t)
	code, b := f.request("/api/policy/apply", req)
	if code != 200 {
		t.Fatalf("paused apply failed %d %s", code, b)
	}
	f.mu.Lock()
	got := f.pins["X-STABLE"]
	f.mu.Unlock()
	if got != pin || f.g.state.Enabled {
		t.Fatal("saving settings resumed auto or discarded manual pin", got)
	}
}
func TestPolicyThresholdChangesWithoutLooseningImageGuard(t *testing.T) {
	now := time.Now()
	state := &routingGroupState{LastSwitch: now.Add(-time.Hour)}
	cur, best := routingMeasurement{Name: "old", Delay: 100, Good: true}, routingMeasurement{Name: "new", Delay: 65, Good: true}
	for range 2 {
		if routingShouldPromoteThreshold(state, cur, best, now, 5*time.Minute, 40) {
			t.Fatal("40% delay threshold ignored")
		}
	}
	old := routingSample{Kind: "x-media", Rounds: []float64{100, 100}, ImageRoundsMS: []float64{100, 100}}
	fast := routingSample{Kind: "x-media", Rounds: []float64{200, 200}, ImageRoundsMS: []float64{200, 200}}
	if routingPairedWinsThreshold(fast, old, "X-STABLE", 80) {
		t.Fatal("changing improvement threshold loosened image regression guard")
	}
}
func TestSettingsBackupsRemainBounded(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"smart-routing-20261204-000000.000", "smart-routing-20261204-000001.000", "smart-routing-20261204-000002.000", "smart-routing-20261204-000003.000"} {
		dir := filepath.Join(root, n)
		_ = os.Mkdir(dir, 0700)
		for _, f := range []string{"config.yaml", "config.yaml.template", "policy.json"} {
			_ = os.WriteFile(filepath.Join(dir, f), []byte("owned"), 0600)
		}
	}
	pruneRoutingBackups(root)
	entries, _ := os.ReadDir(root)
	if len(entries) != 3 {
		t.Fatal("new policy snapshots prevented backup cleanup", len(entries))
	}
}

func TestRegionChoicesIncludeUnlistedAndNamedCountries(t *testing.T) {
	if !routingRegionAllowed([]string{"FR"}, "法国01 | 电信推荐") {
		t.Fatal("French name without flag was missed")
	}
	if !routingRegionAllowed([]string{"OTHER"}, "🇨🇭瑞士01 | 电信推荐") || routingRegionAllowed([]string{"OTHER"}, "🇺🇸美国01 | 电信推荐") {
		t.Fatal("OTHER did not mean unlisted countries")
	}
	if routingCountry("🇬🇧英国01") == routingCountry("🇩🇪德国01") {
		t.Fatal("healthy X country guard conflated distinct regions")
	}
}
