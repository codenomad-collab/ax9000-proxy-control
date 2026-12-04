package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

var errRoutingPolicyConflict = errors.New("策略已被其他操作修改，请重新载入后再保存")
var errRoutingBudgetRange = errors.New("预算超出允许范围")
var errRoutingBudgetBusy = errors.New("代理配置正在更新，请稍后重试")

type routingBudgetRequest struct {
	DailyBytes int64  `json:"daily_bytes"`
	Revision   string `json:"revision"`
}

func (g *routingGuard) updateBudget(size int64, revision string) error {
	if !g.app.actionMu.TryLock() {
		return errRoutingBudgetBusy
	}
	defer g.app.actionMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if size < g.policy.ProbeBytes || size > routingMaxDailyBytes {
		return errRoutingBudgetRange
	}
	b, err := os.ReadFile(g.policyPath)
	if err != nil {
		return err
	}
	if revision == "" || revision != g.policyRevision || fmt.Sprintf("%x", sha256.Sum256(b)) != revision {
		return errRoutingPolicyConflict
	}
	if size == g.policy.DailyBytes {
		return nil
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(b, &fields); err != nil {
		return err
	}
	fields["daily_bytes"], err = json.Marshal(size)
	if err != nil {
		return err
	}
	next, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	next = append(next, '\n')
	if _, err = parseRoutingPolicy(next); err != nil {
		return err
	}
	if err = g.writePolicy(g.policyPath, next, 0600); err != nil {
		return err
	}
	g.previousBudget = g.policy.DailyBytes
	g.policy.DailyBytes = size
	g.policyRevision = fmt.Sprintf("%x", sha256.Sum256(next))
	if !g.budgetError && strings.HasPrefix(g.state.Message, "今日测速预算") {
		g.state.Message = "每日预算已更新，检测按原计划运行"
	}
	// Do not rewrite or reconstruct the spend ledger when changing its limit.
	g.app.audit.add("info", "smart-routing", fmt.Sprintf("每日测速预算从 %d 调整为 %d 字节，保留当日预扣", g.previousBudget, size))
	return nil
}

func (a *App) handleRoutingBudget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "只支持 POST")
		return
	}
	if !a.routing.configured {
		writeError(w, http.StatusConflict, "质量守护尚未配置")
		return
	}
	var req routingBudgetRequest
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(body) > 4096 {
		writeError(w, http.StatusBadRequest, "预算请求过大或不可读取")
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&req)
	var extra any
	if err != nil || decoder.Decode(&extra) != io.EOF || len(req.Revision) != 64 {
		writeError(w, http.StatusBadRequest, "预算或策略版本格式不正确")
		return
	}
	if err := a.routing.updateBudget(req.DailyBytes, req.Revision); err != nil {
		switch {
		case errors.Is(err, errRoutingBudgetRange):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errRoutingPolicyConflict), errors.Is(err, errRoutingBudgetBusy):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "预算保存失败，原额度和已用量保持不变")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "每日预算已更新，当日已用量保留", "status": a.routing.status()})
}
