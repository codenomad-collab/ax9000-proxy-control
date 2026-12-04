package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type editablePolicy struct {
	CheckSeconds       int                `json:"check_seconds"`
	QualitySeconds     int                `json:"quality_seconds"`
	CooldownSeconds    int                `json:"cooldown_seconds"`
	ImprovementPercent int                `json:"improvement_percent"`
	DailyBytes         int64              `json:"daily_bytes"`
	CandidateFilter    string             `json:"candidate_filter"`
	AllowedRegions     []string           `json:"allowed_regions"`
	DomainRules        []domainPolicyRule `json:"domain_rules"`
}
type webPolicyRequest struct {
	Revision string         `json:"revision"`
	Preview  string         `json:"preview,omitempty"`
	Settings editablePolicy `json:"settings"`
}
type policyFileChange struct {
	Before, After []byte
	Preview       string
}

func policyEditable(p routingPolicy) editablePolicy {
	r := append([]string{}, p.AllowedRegions...)
	d := append([]domainPolicyRule{}, p.DomainRules...)
	return editablePolicy{p.CheckSeconds, p.QualitySeconds, p.CooldownSeconds, routingImprovement(p), p.DailyBytes, p.CandidateFilter, r, d}
}
func policyJSONWithSettings(before []byte, s editablePolicy) ([]byte, routingPolicy, error) {
	if s.CheckSeconds < 30 || s.QualitySeconds < 300 || s.CooldownSeconds < 300 || s.ImprovementPercent < 10 || s.DailyBytes <= 0 {
		return nil, routingPolicy{}, errors.New("请完整填写策略参数，不能为零或低于最小值")
	}
	var fields map[string]json.RawMessage
	if e := json.Unmarshal(before, &fields); e != nil {
		return nil, routingPolicy{}, e
	}
	b, _ := json.Marshal(s)
	var edit map[string]json.RawMessage
	_ = json.Unmarshal(b, &edit)
	for k, v := range edit {
		fields[k] = v
	}
	b, e := json.MarshalIndent(fields, "", "  ")
	if e != nil {
		return nil, routingPolicy{}, e
	}
	b = append(b, '\n')
	p, e := parseRoutingPolicy(b)
	return b, p, e
}
func policyPreviewHash(policy []byte, originals [][]byte) string {
	h := sha256.New()
	for _, b := range append([][]byte{policy}, originals...) {
		_, _ = fmt.Fprintf(h, "%d:", len(b))
		_, _ = h.Write(b)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
func strictRequest(w http.ResponseWriter, r *http.Request, out any, max int64) bool {
	defer r.Body.Close()
	b, e := io.ReadAll(io.LimitReader(r.Body, max+1))
	if e != nil || int64(len(b)) > max {
		writeError(w, 400, "请求过大或不可读取")
		return false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var more any
	if d.Decode(out) != nil || d.Decode(&more) != io.EOF {
		writeError(w, 400, "请求格式不正确或包含未知字段")
		return false
	}
	return true
}
func (g *routingGuard) policyDraft(req webPolicyRequest) ([]byte, routingPolicy, [][]byte, error) {
	g.mu.RLock()
	rev := g.policyRevision
	root := g.policy.Root
	g.mu.RUnlock()
	before, e := os.ReadFile(g.policyPath)
	if e != nil {
		return nil, routingPolicy{}, nil, e
	}
	if len(req.Revision) != 64 || req.Revision != rev || fmt.Sprintf("%x", sha256.Sum256(before)) != rev {
		return nil, routingPolicy{}, nil, errRoutingPolicyConflict
	}
	next, p, e := policyJSONWithSettings(before, req.Settings)
	if e != nil {
		return nil, p, nil, e
	}
	originals := [][]byte{}
	pools := g.pools()
	for _, file := range []string{"config.yaml", "config.yaml.template"} {
		b, e := os.ReadFile(filepath.Join(root, "yamls", file))
		if e != nil {
			return nil, p, nil, e
		}
		if _, e = renderRoutingConfig(b, p, pools); e != nil {
			return nil, p, nil, e
		}
		originals = append(originals, b)
	}
	return next, p, originals, nil
}
func policyError(w http.ResponseWriter, e error) {
	code := 400
	if errors.Is(e, errRoutingPolicyConflict) || errors.Is(e, errRoutingBudgetBusy) {
		code = 409
	}
	writeError(w, code, redactSensitive(e.Error()))
}
func (a *App) handleWebPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		writeError(w, 405, "只支持 GET")
		return
	}
	g := a.routing
	if !g.configured {
		writeError(w, 409, "质量守护尚未配置")
		return
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	writeJSON(w, 200, map[string]any{"settings": policyEditable(g.policy), "revision": g.policyRevision, "targets": policyTargets, "regions": policyRegions, "max_rules": 100, "budget_max_bytes": routingMaxDailyBytes, "budget_min_bytes": g.policy.ProbeBytes})
}
func (a *App) handleWebPolicyPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "只支持 POST")
		return
	}
	if !a.routing.configured {
		writeError(w, 409, "质量守护尚未配置")
		return
	}
	var req webPolicyRequest
	if !strictRequest(w, r, &req, 32768) {
		return
	}
	next, p, originals, e := a.routing.policyDraft(req)
	if e != nil {
		policyError(w, e)
		return
	}
	writeJSON(w, 200, map[string]any{"preview": policyPreviewHash(next, originals), "settings": policyEditable(p), "message": "结构校验通过；保存时将执行内核校验与热加载核对", "notes": []string{"AI 美国分组及其现有规则优先保留。", "筛选变化在后续自动检测中逐步生效，不强行替换尚未验证的现有线路。", "预算与检测周期即时更新，今日已用量保留；不因此强制发起测速。"}})
}
func (a *App) handleWebPolicyApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeError(w, 405, "只支持 POST")
		return
	}
	g := a.routing
	if !g.configured {
		writeError(w, 409, "质量守护尚未配置")
		return
	}
	var req webPolicyRequest
	if !strictRequest(w, r, &req, 32768) {
		return
	}
	// Same lock order as a scheduled run: run -> action -> state. Fail instead of
	// queuing an editor indefinitely behind a media batch or mode switch.
	if !g.runMu.TryLock() {
		writeError(w, 409, "质量检测正在运行，请稍后保存；草稿保留")
		return
	}
	defer g.runMu.Unlock()
	if !a.actionMu.TryLock() {
		policyError(w, errRoutingBudgetBusy)
		return
	}
	defer a.actionMu.Unlock()
	if b, e := os.ReadFile(a.cfg.ModeFile); e == nil && strings.Contains(string(b), "leigod") {
		writeError(w, 409, "雷神模式仅支持预览，请切回ShellCrash后保存")
		return
	}
	var live map[string]any
	if e := g.controller(r.Context(), "GET", "/version", nil, &live); e != nil {
		writeError(w, 409, "Mihomo 未就绪；未修改策略")
		return
	}
	next, p, originals, e := g.policyDraft(req)
	if e != nil {
		policyError(w, e)
		return
	}
	if len(req.Preview) != 64 || req.Preview != policyPreviewHash(next, originals) {
		writeError(w, 409, "预览已失效，请重新预览后保存")
		return
	}
	before, e := os.ReadFile(g.policyPath)
	if e != nil {
		writeError(w, 500, "无法读取原策略")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 80*time.Second)
	defer cancel()
	e = g.applyRoutingFilesLocked(ctx, p, g.pools(), &policyFileChange{Before: before, After: next, Preview: req.Preview})
	if e != nil {
		writeError(w, 409, redactSensitive(e.Error()))
		return
	}
	g.mu.Lock()
	oldBudget := g.policy.DailyBytes
	// Only these fields change at runtime. Paths, groups, probe size and timezone
	// remain immutable; readers of those fields do not require a new lock.
	g.policy.CheckSeconds = p.CheckSeconds
	g.policy.QualitySeconds = p.QualitySeconds
	g.policy.CooldownSeconds = p.CooldownSeconds
	g.policy.ImprovementPercent = p.ImprovementPercent
	g.policy.CandidateFilter = p.CandidateFilter
	g.policy.AllowedRegions = p.AllowedRegions
	g.policy.DomainRules = p.DomainRules
	g.policy.DailyBytes = p.DailyBytes
	if oldBudget != p.DailyBytes {
		g.previousBudget = oldBudget
	}
	g.policyRevision = fmt.Sprintf("%x", sha256.Sum256(next))
	g.state.Message = "网页策略已应用；后续检测按新参数运行"
	g.mu.Unlock()
	if g.policyWake != nil {
		select {
		case g.policyWake <- struct{}{}:
		default:
		}
	}
	a.audit.add("success", "policy", "网页策略已校验并应用，AI优先级和测速账本保留")
	writeJSON(w, 200, map[string]any{"message": "策略已保存并验证生效，今日已用量保留", "revision": fmt.Sprintf("%x", sha256.Sum256(next)), "settings": policyEditable(p)})
}
