package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

const (
	onlineWindowSec   = 120
	maxTargetsPerCand = 16
	maxIntervalMs     = 3600 * 1000
)

// Candidate types and statuses (docs/04 section 1).
var (
	candTypes    = []string{"private_line", "optimized", "vps", "nat", "reference"}
	candStatuses = []string{"watching", "trial", "active", "rejected"}
)

func oneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

var hostnameRe = regexp.MustCompile(`^(?i)[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*\.?$`)

// normHost trims spaces and IPv6 brackets.
func normHost(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	return s
}

// validHost accepts an IP address or a DNS name.
func validHost(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return !strings.Contains(s, "%")
	}
	return hostnameRe.MatchString(s)
}

func runes(s string) int { return utf8.RuneCountInString(s) }

func online(p store.Probe, now int64) bool {
	return p.LastSeen > 0 && now-p.LastSeen <= onlineWindowSec
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("ID 无效")
	}
	return id, nil
}

// decodeBody decodes a JSON object into dst (which callers pre-fill, so that
// absent keys keep their values) and returns the keys that were present.
func decodeBody(r *http.Request, dst any, limit int64) (map[string]json.RawMessage, error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if err != nil {
		return nil, badRequest("请求体过大或读取失败")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return nil, badRequest("请求格式错误：需要 JSON 对象")
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return nil, badRequest("请求格式错误: %v", err)
	}
	return keys, nil
}

func (h *Hub) adminRoutes(mux *http.ServeMux) {
	a := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.admin(handle(fn)))
	}
	a("GET /api/overview", h.apiOverview)
	a("GET /api/probes", h.apiProbes)
	a("POST /api/probes", h.apiCreateProbe)
	a("PUT /api/probes/{id}", h.apiUpdateProbe)
	a("DELETE /api/probes/{id}", h.apiDeleteProbe)
	a("POST /api/probes/{id}/token", h.apiProbeToken)
	a("GET /api/providers", h.apiProviders)
	a("POST /api/providers", h.apiCreateProvider)
	a("PUT /api/providers/{id}", h.apiUpdateProvider)
	a("DELETE /api/providers/{id}", h.apiDeleteProvider)
	a("GET /api/candidates", h.apiCandidates)
	a("POST /api/candidates", h.apiCreateCandidate)
	a("PUT /api/candidates/{id}", h.apiUpdateCandidate)
	a("DELETE /api/candidates/{id}", h.apiDeleteCandidate)
	a("POST /api/candidates/{id}/targets", h.apiCreateTarget)
	a("PUT /api/targets/{id}", h.apiUpdateTarget)
	a("DELETE /api/targets/{id}", h.apiDeleteTarget)
	a("GET /api/export", h.apiExport)
	a("POST /api/import", h.apiImport)
	a("GET /api/plans", h.apiPlans)
	a("POST /api/plans", h.apiCreatePlan)
	a("PUT /api/plans/{id}", h.apiUpdatePlan)
	a("DELETE /api/plans/{id}", h.apiDeletePlan)
	a("GET /api/settings", func(*http.Request) (any, error) { return h.Settings(), nil })
	a("PUT /api/settings", h.apiPutSettings)
}

// ---- overview ----

func (h *Hub) apiOverview(r *http.Request) (any, error) {
	now := time.Now().Unix()
	probes, err := h.st.Probes()
	if err != nil {
		return nil, err
	}
	plans, err := h.st.Plans()
	if err != nil {
		return nil, err
	}
	cands, err := h.st.Candidates()
	if err != nil {
		return nil, err
	}
	provs, err := h.st.Providers()
	if err != nil {
		return nil, err
	}
	pv := make([]probeView, 0, len(probes))
	for _, p := range probes {
		pv = append(pv, h.probeView(p, now))
	}
	targets := 0
	for _, c := range cands {
		targets += len(c.Targets)
	}
	if plans == nil {
		plans = []store.Plan{}
	}
	return map[string]any{
		"version":     version.Version,
		"tls":         h.opts.TLSMode,
		"pin":         h.pin,
		"server_time": now,
		"dist":        h.distStatus(),
		"probes":      pv,
		"plans":       plans,
		"counts": map[string]int{
			"probes": len(probes), "plans": len(plans), "candidates": len(cands),
			"providers": len(provs), "targets": targets,
		},
	}, nil
}

// ---- probes ----

type probeView struct {
	store.Probe
	Caps   json.RawMessage `json:"caps"`
	Online bool            `json:"online"`
	Tasks  int             `json:"tasks"`
}

func (h *Hub) probeView(p store.Probe, now int64) probeView {
	caps := json.RawMessage(p.Caps)
	if !json.Valid(caps) {
		caps = json.RawMessage("{}")
	}
	h.mu.Lock()
	n := len(h.tasks[p.ID])
	h.mu.Unlock()
	return probeView{Probe: p, Caps: caps, Online: online(p, now), Tasks: n}
}

type probeIn struct {
	Name       string `json:"name"`
	Role       string `json:"role"`
	ListenPort int    `json:"listen_port"`
	PublicHost string `json:"public_host"`
	PublicPort int    `json:"public_port"`
	Note       string `json:"note"`
}

func (in *probeIn) apply(p *store.Probe) error {
	in.Name = strings.TrimSpace(in.Name)
	in.PublicHost = normHost(in.PublicHost)
	switch {
	case in.Name == "" || runes(in.Name) > 64:
		return badRequest("探针名称不能为空，且不超过 64 个字")
	case !oneOf(in.Role, proto.RoleOrigin, proto.RoleLanding, proto.RoleRelay):
		return badRequest("角色只能是 origin（本地）、landing（落地）或 relay（中转）")
	case in.ListenPort < 1 || in.ListenPort > 65535:
		return badRequest("监听端口应在 1–65535 之间")
	case in.PublicHost != "" && !validHost(in.PublicHost):
		return badRequest("公网地址格式不正确")
	case in.PublicPort < 0 || in.PublicPort > 65535:
		return badRequest("公网端口应在 0–65535 之间（0 表示与监听端口相同）")
	case runes(in.Note) > 2000:
		return badRequest("备注过长")
	}
	p.Name, p.Role, p.ListenPort, p.PublicHost, p.PublicPort, p.Note = in.Name, in.Role, in.ListenPort, in.PublicHost, in.PublicPort, in.Note
	return nil
}

func (h *Hub) apiProbes(r *http.Request) (any, error) {
	probes, err := h.st.Probes()
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	out := make([]probeView, 0, len(probes))
	for _, p := range probes {
		out = append(out, h.probeView(p, now))
	}
	return out, nil
}

func (h *Hub) apiCreateProbe(r *http.Request) (any, error) {
	in := probeIn{ListenPort: 9481}
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	var p store.Probe
	if err := in.apply(&p); err != nil {
		return nil, err
	}
	p.Token = randHex(32)
	if err := h.st.CreateProbe(&p); err != nil {
		return nil, err
	}
	h.configChanged()
	return h.probeView(p, time.Now().Unix()), nil
}

func (h *Hub) apiUpdateProbe(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	p, err := h.st.Probe(id)
	if err != nil {
		return nil, err
	}
	in := probeIn{Name: p.Name, Role: p.Role, ListenPort: p.ListenPort, PublicHost: p.PublicHost, PublicPort: p.PublicPort, Note: p.Note}
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	if err := in.apply(&p); err != nil {
		return nil, err
	}
	if err := h.st.UpdateProbeConfig(&p); err != nil {
		return nil, err
	}
	h.configChanged()
	return h.probeView(p, time.Now().Unix()), nil
}

func (h *Hub) apiDeleteProbe(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := h.st.DeleteProbe(id); err != nil {
		return nil, err
	}
	h.configChanged()
	return nil, nil
}

func (h *Hub) apiProbeToken(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	tok := randHex(32)
	if err := h.st.UpdateProbeToken(id, tok); err != nil {
		return nil, err
	}
	return map[string]string{"token": tok}, nil
}

// ---- providers ----

type providerIn struct {
	Name    string `json:"name"`
	Website string `json:"website"`
	Note    string `json:"note"`
}

func (in *providerIn) apply(p *store.Provider) error {
	in.Name, in.Website = strings.TrimSpace(in.Name), strings.TrimSpace(in.Website)
	switch {
	case in.Name == "" || runes(in.Name) > 64:
		return badRequest("供应商名称不能为空，且不超过 64 个字")
	case runes(in.Website) > 300:
		return badRequest("网址过长")
	case runes(in.Note) > 2000:
		return badRequest("备注过长")
	}
	p.Name, p.Website, p.Note = in.Name, in.Website, in.Note
	return nil
}

func (h *Hub) apiProviders(r *http.Request) (any, error) {
	ps, err := h.st.Providers()
	if ps == nil {
		ps = []store.Provider{}
	}
	return ps, err
}

func (h *Hub) apiCreateProvider(r *http.Request) (any, error) {
	var in providerIn
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	var p store.Provider
	if err := in.apply(&p); err != nil {
		return nil, err
	}
	if err := h.st.CreateProvider(&p); err != nil {
		return nil, uniqueErr(err)
	}
	return p, nil
}

func (h *Hub) apiUpdateProvider(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	p, err := h.st.Provider(id)
	if err != nil {
		return nil, err
	}
	in := providerIn{Name: p.Name, Website: p.Website, Note: p.Note}
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	if err := in.apply(&p); err != nil {
		return nil, err
	}
	if err := h.st.UpdateProvider(&p); err != nil {
		return nil, uniqueErr(err)
	}
	h.est.clear()
	return p, nil
}

func (h *Hub) apiDeleteProvider(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := h.st.DeleteProvider(id); err != nil {
		return nil, err
	}
	h.est.clear()
	return nil, nil
}

// uniqueErr turns the store's duplicate-name error into a 400.
func uniqueErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "已存在") {
		return badRequest("%s", err.Error())
	}
	return err
}

// ---- candidates & targets ----

type targetIn struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Method     string `json:"method"`
	Side       string `json:"side"`
	Evidence   string `json:"evidence"`
	IntervalMs int    `json:"interval_ms"`
	Trace      bool   `json:"trace"`
	Enabled    *bool  `json:"enabled"`
	Note       string `json:"note"`
}

func targetInFrom(t store.Target) targetIn {
	en := t.Enabled
	return targetIn{Host: t.Host, Port: t.Port, Method: t.Method, Side: t.Side, Evidence: t.Evidence,
		IntervalMs: t.IntervalMs, Trace: t.Trace, Enabled: &en, Note: t.Note}
}

func (in *targetIn) apply(t *store.Target) error {
	in.Host = normHost(in.Host)
	if in.Method == "" {
		in.Method = proto.TaskICMP
	}
	if in.Side == "" {
		in.Side = sideBoth
	}
	if in.Evidence == "" {
		in.Evidence = "B"
	}
	if !validHost(in.Host) {
		return badRequest("测试点地址 %q 格式不正确", in.Host)
	}
	minMs := icmpMinMs
	switch in.Method {
	case proto.TaskICMP:
		in.Port = 0
	case proto.TaskTCP:
		minMs = tcpMinMs
		if in.Port < 1 || in.Port > 65535 {
			return badRequest("TCP 测试点需要填写 1–65535 之间的端口")
		}
	default:
		return badRequest("测量方法只能是 icmp 或 tcp")
	}
	switch {
	case !oneOf(in.Side, sideBoth, sideEntry, sideExit):
		return badRequest("侧别只能是 both（两段都测）、entry（仅入口）或 exit（仅出口）")
	case !oneOf(in.Evidence, "B", "C"):
		return badRequest("等级只能是 B（测试 IP/试用）或 C（同机房参考）")
	case in.IntervalMs != 0 && (in.IntervalMs < minMs || in.IntervalMs > maxIntervalMs):
		return badRequest("测量间隔不能小于 %d 毫秒，也不能大于 1 小时（填 0 使用默认值）", minMs)
	case runes(in.Note) > 500:
		return badRequest("备注过长")
	}
	t.Host, t.Port, t.Method, t.Side, t.Evidence = in.Host, in.Port, in.Method, in.Side, in.Evidence
	t.IntervalMs, t.Trace, t.Note = in.IntervalMs, in.Trace, in.Note
	t.Enabled = in.Enabled == nil || *in.Enabled
	return nil
}

type candidateIn struct {
	ProviderID       *int64     `json:"provider_id"`
	ProviderName     *string    `json:"provider_name"`
	Name             string     `json:"name"`
	Type             string     `json:"type"`
	Location         string     `json:"location"`
	RouteType        string     `json:"route_type"`
	Status           string     `json:"status"`
	Price            string     `json:"price"`
	Bandwidth        string     `json:"bandwidth"`
	UDP              string     `json:"udp"`
	PrivateLatencyMs float64    `json:"private_latency_ms"`
	RelayProbeID     *int64     `json:"relay_probe_id"`
	ForwardHost      string     `json:"forward_host"`
	ForwardPort      int        `json:"forward_port"`
	RefundDeadline   string     `json:"refund_deadline"`
	Note             string     `json:"note"`
	Targets          []targetIn `json:"targets"`
}

func candidateInFrom(c store.Candidate) candidateIn {
	return candidateIn{
		ProviderID: c.ProviderID, Name: c.Name, Type: c.Type, Location: c.Location, RouteType: c.RouteType,
		Status: c.Status, Price: c.Price, Bandwidth: c.Bandwidth, UDP: c.UDP, PrivateLatencyMs: c.PrivateLatencyMs,
		RelayProbeID: c.RelayProbeID, ForwardHost: c.ForwardHost, ForwardPort: c.ForwardPort,
		RefundDeadline: c.RefundDeadline, Note: c.Note,
	}
}

func (h *Hub) applyCandidate(in *candidateIn, c *store.Candidate) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Location = strings.TrimSpace(in.Location)
	in.RouteType = strings.TrimSpace(in.RouteType)
	in.ForwardHost = normHost(in.ForwardHost)
	in.RefundDeadline = strings.TrimSpace(in.RefundDeadline)
	if in.Status == "" {
		in.Status = "watching"
	}
	switch {
	case in.Name == "" || runes(in.Name) > 100:
		return badRequest("候选名称不能为空，且不超过 100 个字")
	case !oneOf(in.Type, candTypes...):
		return badRequest("类型只能是 private_line（专线）、optimized（优化 VPS）、vps、nat 或 reference（位置参考点）")
	case !oneOf(in.Status, candStatuses...):
		return badRequest("状态只能是 watching、trial、active 或 rejected")
	case !oneOf(in.UDP, "", "yes", "no"):
		return badRequest("UDP 支持只能填 yes、no 或留空")
	case in.PrivateLatencyMs < 0 || in.PrivateLatencyMs > 1000:
		return badRequest("专线标称延迟应在 0–1000 毫秒之间")
	case runes(in.Location) > 64 || runes(in.RouteType) > 64 || runes(in.Price) > 64 || runes(in.Bandwidth) > 64:
		return badRequest("位置、线路类型、价格、带宽每项不超过 64 个字")
	case runes(in.Note) > 2000:
		return badRequest("备注过长")
	case in.ForwardHost != "" && !validHost(in.ForwardHost):
		return badRequest("转发地址格式不正确")
	case in.ForwardPort < 0 || in.ForwardPort > 65535 || (in.ForwardHost != "" && in.ForwardPort == 0):
		return badRequest("转发端口应在 1–65535 之间")
	}
	if in.ForwardHost == "" {
		in.ForwardPort = 0
	}
	if in.RefundDeadline != "" {
		if _, err := time.Parse("2006-01-02", in.RefundDeadline); err != nil {
			return badRequest("退款截止日期格式应为 YYYY-MM-DD")
		}
	}
	if in.ProviderName != nil {
		pid, err := h.st.ProviderIDByName(*in.ProviderName)
		if err != nil {
			return uniqueErr(err)
		}
		in.ProviderID = nil
		if pid > 0 {
			in.ProviderID = &pid
		}
	} else if in.ProviderID != nil && *in.ProviderID != 0 {
		if _, err := h.st.Provider(*in.ProviderID); err != nil {
			return badRequest("供应商不存在")
		}
	}
	if in.RelayProbeID != nil && *in.RelayProbeID != 0 {
		p, err := h.st.Probe(*in.RelayProbeID)
		if err != nil {
			return badRequest("关联的中转探针不存在")
		}
		if p.Role != proto.RoleRelay {
			return badRequest("只能关联角色为中转（relay）的探针")
		}
	} else {
		in.RelayProbeID = nil
	}
	if in.ProviderID != nil && *in.ProviderID == 0 {
		in.ProviderID = nil
	}
	c.ProviderID, c.Name, c.Type, c.Location, c.RouteType = in.ProviderID, in.Name, in.Type, in.Location, in.RouteType
	c.Status, c.Price, c.Bandwidth, c.UDP, c.PrivateLatencyMs = in.Status, in.Price, in.Bandwidth, in.UDP, in.PrivateLatencyMs
	c.RelayProbeID, c.ForwardHost, c.ForwardPort, c.RefundDeadline, c.Note = in.RelayProbeID, in.ForwardHost, in.ForwardPort, in.RefundDeadline, in.Note
	return nil
}

func (h *Hub) apiCandidates(r *http.Request) (any, error) {
	cs, err := h.st.Candidates()
	if cs == nil {
		cs = []store.Candidate{}
	}
	return cs, err
}

func (h *Hub) apiCreateCandidate(r *http.Request) (any, error) {
	var in candidateIn
	if _, err := decodeBody(r, &in, 1<<20); err != nil {
		return nil, err
	}
	if len(in.Targets) > maxTargetsPerCand {
		return nil, badRequest("每个候选最多 %d 个测试点", maxTargetsPerCand)
	}
	targets := make([]store.Target, len(in.Targets))
	for i := range in.Targets {
		if err := in.Targets[i].apply(&targets[i]); err != nil {
			return nil, err
		}
	}
	var c store.Candidate
	if err := h.applyCandidate(&in, &c); err != nil {
		return nil, err
	}
	if err := h.st.CreateCandidate(&c); err != nil {
		return nil, err
	}
	for i := range targets {
		targets[i].CandidateID = c.ID
		if err := h.st.CreateTarget(&targets[i]); err != nil {
			return nil, err
		}
	}
	h.configChanged()
	return h.st.Candidate(c.ID)
}

func (h *Hub) apiUpdateCandidate(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	c, err := h.st.Candidate(id)
	if err != nil {
		return nil, err
	}
	in := candidateInFrom(c)
	if _, err := decodeBody(r, &in, 1<<20); err != nil {
		return nil, err
	}
	if err := h.applyCandidate(&in, &c); err != nil {
		return nil, err
	}
	if err := h.st.UpdateCandidate(&c); err != nil {
		return nil, err
	}
	h.configChanged()
	return h.st.Candidate(id)
}

func (h *Hub) apiDeleteCandidate(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := h.st.DeleteCandidate(id); err != nil {
		return nil, err
	}
	h.configChanged()
	return nil, nil
}

func (h *Hub) apiCreateTarget(r *http.Request) (any, error) {
	cid, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	c, err := h.st.Candidate(cid)
	if err != nil {
		return nil, err
	}
	if len(c.Targets) >= maxTargetsPerCand {
		return nil, badRequest("每个候选最多 %d 个测试点", maxTargetsPerCand)
	}
	var in targetIn
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	t := store.Target{CandidateID: cid}
	if err := in.apply(&t); err != nil {
		return nil, err
	}
	if err := h.st.CreateTarget(&t); err != nil {
		return nil, err
	}
	h.configChanged()
	return t, nil
}

func (h *Hub) apiUpdateTarget(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	t, err := h.st.Target(id)
	if err != nil {
		return nil, err
	}
	in := targetInFrom(t)
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	if err := in.apply(&t); err != nil {
		return nil, err
	}
	if err := h.st.UpdateTarget(&t); err != nil {
		return nil, err
	}
	h.configChanged()
	return t, nil
}

func (h *Hub) apiDeleteTarget(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := h.st.DeleteTarget(id); err != nil {
		return nil, err
	}
	h.configChanged()
	return nil, nil
}

// ---- export / import ----

type exportProvider struct {
	Name    string `json:"name"`
	Website string `json:"website"`
	Note    string `json:"note"`
}

type exportDoc struct {
	Format     string           `json:"format"`
	Version    int              `json:"version"`
	ExportedAt int64            `json:"exported_at"`
	Providers  []exportProvider `json:"providers"`
	Candidates []candidateIn    `json:"candidates"`
}

const exportFormat = "nettest-candidates"

func (h *Hub) apiExport(r *http.Request) (any, error) {
	provs, err := h.st.Providers()
	if err != nil {
		return nil, err
	}
	cands, err := h.st.Candidates()
	if err != nil {
		return nil, err
	}
	doc := exportDoc{Format: exportFormat, Version: 1, ExportedAt: time.Now().Unix(),
		Providers: []exportProvider{}, Candidates: []candidateIn{}}
	for _, p := range provs {
		doc.Providers = append(doc.Providers, exportProvider{p.Name, p.Website, p.Note})
	}
	for _, c := range cands {
		in := candidateInFrom(c)
		name := c.ProviderName
		in.ProviderName, in.ProviderID, in.RelayProbeID = &name, nil, nil
		in.Targets = []targetIn{}
		for _, t := range c.Targets {
			in.Targets = append(in.Targets, targetInFrom(t))
		}
		doc.Candidates = append(doc.Candidates, in)
	}
	return doc, nil
}

func (h *Hub) apiImport(r *http.Request) (any, error) {
	var doc exportDoc
	if _, err := decodeBody(r, &doc, 16<<20); err != nil {
		return nil, err
	}
	if doc.Format != exportFormat {
		return nil, badRequest("不是 nettest 导出的候选列表文件")
	}
	res := map[string]any{}
	var errs []string
	provCreated, candCreated, candUpdated, tgtAdded := 0, 0, 0, 0
	existing, err := h.st.Providers()
	if err != nil {
		return nil, err
	}
	byName := map[string]store.Provider{}
	for _, p := range existing {
		byName[p.Name] = p
	}
	for _, ep := range doc.Providers {
		in := providerIn(ep)
		var p store.Provider
		if err := in.apply(&p); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if old, ok := byName[p.Name]; ok {
			if (old.Website == "" && p.Website != "") || (old.Note == "" && p.Note != "") {
				if old.Website == "" {
					old.Website = p.Website
				}
				if old.Note == "" {
					old.Note = p.Note
				}
				if err := h.st.UpdateProvider(&old); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := h.st.CreateProvider(&p); err != nil {
			return nil, err
		}
		byName[p.Name] = p
		provCreated++
	}
	cands, err := h.st.Candidates()
	if err != nil {
		return nil, err
	}
	key := func(prov, name string) string { return prov + "\x00" + name }
	candBy := map[string]store.Candidate{}
	for _, c := range cands {
		candBy[key(c.ProviderName, c.Name)] = c
	}
	for _, in := range doc.Candidates {
		in.RelayProbeID, in.ProviderID = nil, nil
		prov := ""
		if in.ProviderName != nil {
			prov = strings.TrimSpace(*in.ProviderName)
		}
		name := strings.TrimSpace(in.Name)
		targets := in.Targets
		if len(targets) > maxTargetsPerCand {
			targets = targets[:maxTargetsPerCand]
		}
		var c store.Candidate
		old, exists := candBy[key(prov, name)]
		if exists {
			c = old
			if in.Status == "" {
				in.Status = old.Status
			}
			in.RelayProbeID = old.RelayProbeID
		}
		if err := h.applyCandidate(&in, &c); err != nil {
			errs = append(errs, name+": "+err.Error())
			continue
		}
		if exists {
			if err := h.st.UpdateCandidate(&c); err != nil {
				return nil, err
			}
			candUpdated++
		} else {
			if err := h.st.CreateCandidate(&c); err != nil {
				return nil, err
			}
			candCreated++
		}
		have := map[string]bool{}
		for _, t := range old.Targets {
			have[t.Method+"|"+t.Host+"|"+strconv.Itoa(t.Port)+"|"+t.Side] = true
		}
		n := len(old.Targets)
		for _, ti := range targets {
			var t store.Target
			if err := ti.apply(&t); err != nil {
				errs = append(errs, name+": "+err.Error())
				continue
			}
			k := t.Method + "|" + t.Host + "|" + strconv.Itoa(t.Port) + "|" + t.Side
			if have[k] || n >= maxTargetsPerCand {
				continue
			}
			t.CandidateID = c.ID
			if err := h.st.CreateTarget(&t); err != nil {
				return nil, err
			}
			have[k] = true
			n++
			tgtAdded++
		}
	}
	h.configChanged()
	if errs == nil {
		errs = []string{}
	}
	res["providers_created"] = provCreated
	res["candidates_created"] = candCreated
	res["candidates_updated"] = candUpdated
	res["targets_added"] = tgtAdded
	res["errors"] = errs
	return res, nil
}

// ---- plans ----

type planIn struct {
	Name           string `json:"name"`
	OriginProbeID  *int64 `json:"origin_probe_id"`
	LandingProbeID *int64 `json:"landing_probe_id"`
	TZ             string `json:"tz"`
	PeakStart      int    `json:"peak_start"`
	PeakEnd        int    `json:"peak_end"`
	Enabled        *bool  `json:"enabled"`
}

func (h *Hub) applyPlan(in *planIn, p *store.Plan) error {
	in.Name, in.TZ = strings.TrimSpace(in.Name), strings.TrimSpace(in.TZ)
	if in.TZ == "" {
		in.TZ = defaultTZ
	}
	switch {
	case in.Name == "" || runes(in.Name) > 64:
		return badRequest("方案名称不能为空，且不超过 64 个字")
	case in.OriginProbeID == nil || in.LandingProbeID == nil || *in.OriginProbeID == 0 || *in.LandingProbeID == 0:
		return badRequest("请选择本地探针和落地探针")
	case *in.OriginProbeID == *in.LandingProbeID:
		return badRequest("本地探针和落地探针不能是同一个")
	case in.PeakStart < 0 || in.PeakStart > 23 || in.PeakEnd < 0 || in.PeakEnd > 23 || in.PeakStart == in.PeakEnd:
		return badRequest("高峰开始和结束应为 0–23 的整点，且不能相同")
	}
	if _, err := time.LoadLocation(in.TZ); err != nil {
		return badRequest("未知的时区 %q", in.TZ)
	}
	for _, c := range []struct {
		id   int64
		role string
		what string
	}{{*in.OriginProbeID, proto.RoleOrigin, "本地"}, {*in.LandingProbeID, proto.RoleLanding, "落地"}} {
		pr, err := h.st.Probe(c.id)
		if err != nil {
			return badRequest("%s探针不存在", c.what)
		}
		if pr.Role != c.role {
			return badRequest("%s探针的角色必须是 %s", c.what, c.role)
		}
	}
	p.Name, p.OriginProbeID, p.LandingProbeID, p.TZ = in.Name, in.OriginProbeID, in.LandingProbeID, in.TZ
	p.PeakStart, p.PeakEnd = in.PeakStart, in.PeakEnd
	p.Enabled = in.Enabled == nil || *in.Enabled
	return nil
}

func (h *Hub) apiPlans(r *http.Request) (any, error) {
	ps, err := h.st.Plans()
	if ps == nil {
		ps = []store.Plan{}
	}
	return ps, err
}

func (h *Hub) apiCreatePlan(r *http.Request) (any, error) {
	in := planIn{TZ: defaultTZ, PeakStart: defaultPeakBeg, PeakEnd: defaultPeakEnd}
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	var p store.Plan
	if err := h.applyPlan(&in, &p); err != nil {
		return nil, err
	}
	if err := h.st.CreatePlan(&p); err != nil {
		return nil, err
	}
	h.configChanged()
	return p, nil
}

func (h *Hub) apiUpdatePlan(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	p, err := h.st.Plan(id)
	if err != nil {
		return nil, err
	}
	en := p.Enabled
	in := planIn{Name: p.Name, OriginProbeID: p.OriginProbeID, LandingProbeID: p.LandingProbeID, TZ: p.TZ,
		PeakStart: p.PeakStart, PeakEnd: p.PeakEnd, Enabled: &en}
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	if err := h.applyPlan(&in, &p); err != nil {
		return nil, err
	}
	if err := h.st.UpdatePlan(&p); err != nil {
		return nil, err
	}
	h.configChanged()
	return p, nil
}

func (h *Hub) apiDeletePlan(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := h.st.DeletePlan(id); err != nil {
		return nil, err
	}
	h.configChanged()
	return nil, nil
}

// ---- settings ----

func (h *Hub) apiPutSettings(r *http.Request) (any, error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		return nil, badRequest("请求体过大")
	}
	s, err := settings.Parse(b)
	if err != nil {
		return nil, badRequest("设置格式错误: %v", err)
	}
	if err := s.Validate(); err != nil {
		return nil, badRequest("%s", err.Error())
	}
	norm, _ := json.Marshal(s)
	if err := h.st.SetMeta("settings", string(norm)); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.settings = s
	h.mu.Unlock()
	h.est.clear()
	return s, nil
}

var errNoPlanProbes = errors.New("方案缺少本地或落地探针")
