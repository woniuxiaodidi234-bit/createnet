package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/estimate"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// Long-term monitoring and alerts (docs/03 section 13): every minute the
// hub checks the candidates in use ("active") of every enabled plan,
// diagnoses the faulty segment and notifies through the webhook.

type alertKey struct{ plan, cand int64 }

type alertEntry struct {
	abnormal  bool
	since     int64 // start of the current abnormal period
	lastAlert int64 // last alert sent, for the cooldown
	alerted   bool  // an alert went out for the current period
}

type alertState struct {
	mu sync.Mutex
	m  map[alertKey]*alertEntry
}

func newAlertState() *alertState { return &alertState{m: map[alertKey]*alertEntry{}} }

func (h *Hub) alertLoop(ctx context.Context) {
	// Check shortly after each minute boundary, when the probes of the
	// previous minute have reported.
	for {
		now := time.Now()
		next := now.Truncate(time.Minute).Add(time.Minute + 5*time.Second)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
		if err := h.checkAlerts(ctx, time.Now()); err != nil {
			h.logf("告警检查失败: %v", err)
		}
	}
}

// checkAlerts runs one monitoring round.
func (h *Hub) checkAlerts(ctx context.Context, now time.Time) error {
	s := h.Settings()
	if !s.Alert.Enabled {
		h.alerts.mu.Lock()
		h.alerts.m = map[alertKey]*alertEntry{}
		h.alerts.mu.Unlock()
		return nil
	}
	plans, err := h.st.Plans()
	if err != nil {
		return err
	}
	cands, err := h.st.Candidates()
	if err != nil {
		return err
	}
	seen := map[alertKey]bool{}
	for _, plan := range plans {
		if !plan.Enabled || plan.OriginProbeID == nil || plan.LandingProbeID == nil {
			continue
		}
		eng, err := estimate.MonitorEngine(storeFetcher{h.st}, plan, now)
		if err != nil {
			continue
		}
		var hs []estimate.Health
		for _, c := range cands {
			if c.Status != "active" {
				continue
			}
			hl, err := eng.Health(c, now, s.Alert.WindowMin)
			if err != nil {
				return err
			}
			hs = append(hs, hl)
		}
		for _, hl := range hs {
			key := alertKey{plan.ID, hl.CandidateID}
			seen[key] = true
			bad, why := estimate.Abnormal(hl, s.Alert)
			h.updateAlert(ctx, s, plan, key, hl, hs, bad, why, now.Unix())
		}
	}
	h.alerts.mu.Lock()
	for k := range h.alerts.m {
		if !seen[k] {
			delete(h.alerts.m, k)
		}
	}
	h.alerts.mu.Unlock()
	return nil
}

func (h *Hub) updateAlert(ctx context.Context, s settings.Settings, plan store.Plan, key alertKey, hl estimate.Health,
	all []estimate.Health, bad bool, why []string, now int64) {
	h.alerts.mu.Lock()
	e := h.alerts.m[key]
	if e == nil {
		e = &alertEntry{}
		h.alerts.m[key] = e
	}
	var send *store.AlertRec
	cooldown := int64(s.Alert.CooldownMin) * 60
	switch {
	case bad:
		if !e.abnormal {
			e.abnormal, e.since = true, now
		}
		if e.lastAlert == 0 || now-e.lastAlert >= cooldown {
			d := estimate.Diagnose(hl, all)
			title := fmt.Sprintf("【nettest】%s 线路异常", hl.Name)
			if e.alerted {
				title = fmt.Sprintf("【nettest】%s 仍然异常（已持续 %d 分钟）", hl.Name, (now-e.since)/60)
			}
			msg := fmt.Sprintf("方案：%s\n%s\n诊断：%s（%s）", plan.Name, strings.Join(why, "；"), d.Text, d.Detail)
			send = &store.AlertRec{Kind: "alert", Title: title, Message: msg}
			e.lastAlert, e.alerted = now, true
		}
	case e.abnormal:
		e.abnormal = false
		if e.alerted {
			send = &store.AlertRec{Kind: "recovery", Title: fmt.Sprintf("【nettest】%s 已恢复正常", hl.Name),
				Message: fmt.Sprintf("方案：%s\n异常持续了约 %d 分钟", plan.Name, max(1, (now-e.since)/60))}
		}
		e.alerted = false
	}
	h.alerts.mu.Unlock()
	if send != nil {
		pid, cid := plan.ID, key.cand
		send.PlanID, send.CandidateID, send.TS = &pid, &cid, now
		h.sendAlert(ctx, s.Alert.Webhook, send, plan.TZ)
	}
}

// sendAlert delivers an alert through the webhook and records it.
func (h *Hub) sendAlert(ctx context.Context, wh settings.Webhook, a *store.AlertRec, tz string) {
	if err := deliverWebhook(ctx, wh, a, tz); err != nil {
		a.Err = err.Error()
		h.logf("告警发送失败: %v", err)
	} else {
		a.Sent = true
	}
	if err := h.st.InsertAlert(a); err != nil {
		h.logf("保存告警记录失败: %v", err)
	}
}

// webhookValues are the placeholder values of an alert.
func webhookValues(a *store.AlertRec, tz string) map[string]string {
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.FixedZone("UTC+8", 8*3600)
	}
	return map[string]string{
		"title":   a.Title,
		"message": a.Message,
		"kind":    a.Kind,
		"time":    time.Unix(a.TS, 0).In(loc).Format("2006-01-02 15:04:05"),
	}
}

// expand replaces {{name}} placeholders, escaping each value with esc.
func expand(tmpl string, vals map[string]string, esc func(string) string) string {
	for k, v := range vals {
		tmpl = strings.ReplaceAll(tmpl, "{{"+k+"}}", esc(v))
	}
	return tmpl
}

// urlEscape works in both path segments and query values.
func urlEscape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// jsonEscape returns s as JSON string content, without the quotes.
func jsonEscape(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := strings.TrimSuffix(b.String(), "\n")
	return out[1 : len(out)-1]
}

func headerValue(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

var webhookClient = &http.Client{Timeout: 10 * time.Second}

func deliverWebhook(ctx context.Context, wh settings.Webhook, a *store.AlertRec, tz string) error {
	if wh.URL == "" {
		return fmt.Errorf("没有填写 Webhook 地址")
	}
	vals := webhookValues(a, tz)
	method := strings.ToUpper(wh.Method)
	if method == "" {
		method = http.MethodPost
	}
	u := expand(wh.URL, vals, urlEscape)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("Webhook 地址必须以 http:// 或 https:// 开头")
	}
	var body io.Reader
	if method != http.MethodGet && wh.Body != "" {
		body = strings.NewReader(expand(wh.Body, vals, jsonEscape))
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return fmt.Errorf("Webhook 请求无效: %v", err)
	}
	for k, v := range wh.Headers {
		req.Header.Set(k, headerValue(expand(v, vals, func(s string) string { return s })))
	}
	req.Header.Set("User-Agent", "nettest")
	resp, err := webhookClient.Do(req)
	if err != nil {
		return fmt.Errorf("Webhook 请求失败: %v", err)
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("Webhook 返回 %d: %s", resp.StatusCode, clip(strings.TrimSpace(string(snippet)), 200))
	}
	return nil
}

func (h *Hub) alertRoutes(mux *http.ServeMux) {
	a := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.admin(handle(fn)))
	}
	a("GET /api/alerts", h.apiAlerts)
	a("POST /api/alerts/test", h.apiAlertTest)
}

func (h *Hub) apiAlerts(r *http.Request) (any, error) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		fmt.Sscan(v, &limit)
	}
	list, err := h.st.Alerts(limit)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []store.AlertRec{}
	}
	h.alerts.mu.Lock()
	open := 0
	for _, e := range h.alerts.m {
		if e.abnormal {
			open++
		}
	}
	h.alerts.mu.Unlock()
	return map[string]any{"alerts": list, "abnormal": open}, nil
}

// apiAlertTest sends a test alert, with the webhook from the request
// (so that it can be tried before saving) or from the settings.
func (h *Hub) apiAlertTest(r *http.Request) (any, error) {
	var in struct {
		Webhook *settings.Webhook `json:"webhook"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &in, 1<<16); err != nil {
			return nil, err
		}
	}
	wh := h.Settings().Alert.Webhook
	if in.Webhook != nil {
		wh = *in.Webhook
	}
	tz := ""
	if plans, err := h.st.Plans(); err == nil && len(plans) > 0 {
		tz = plans[0].TZ
	}
	a := &store.AlertRec{TS: time.Now().Unix(), Kind: "test", Title: "【nettest】测试告警",
		Message: "这是一条测试消息。收到它说明 Webhook 配置正确。"}
	h.sendAlert(r.Context(), wh, a, tz)
	return map[string]any{"ok": a.Sent, "error": a.Err, "alert": a}, nil
}
