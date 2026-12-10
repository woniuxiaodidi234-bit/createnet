package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

const (
	pendingTimeout = 15 * time.Minute
	burstRate      = 50
	burstDurationS = 60
	burstSize      = 100
	bwDurationS    = 10
)

func (h *Hub) jobRoutes(mux *http.ServeMux) {
	a := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.admin(handle(fn)))
	}
	a("GET /api/jobs", h.apiJobs)
	a("POST /api/jobs", h.apiCreateJob)
	a("POST /api/plans/{id}/candidates/{cid}/acceptance", h.apiAcceptance)
}

func (h *Hub) apiJobs(r *http.Request) (any, error) {
	q := r.URL.Query()
	f := store.JobFilter{Batch: q.Get("batch"), Status: q.Get("status")}
	f.CandidateID, _ = strconv.ParseInt(q.Get("candidate"), 10, 64)
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	jobs, err := h.st.Jobs(f)
	if jobs == nil {
		jobs = []store.Job{}
	}
	return jobs, err
}

// normalizeJob validates a job's parameters, fills defaults and returns the
// canonical JSON.
func normalizeJob(typ string, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var v any
	switch typ {
	case proto.JobUDPBurst:
		var p proto.UDPBurstParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, badRequest("参数格式错误: %v", err)
		}
		p.Host = normHost(p.Host)
		if p.Rate == 0 {
			p.Rate = burstRate
		}
		if p.DurationS == 0 {
			p.DurationS = burstDurationS
		}
		if p.Size == 0 {
			p.Size = burstSize
		}
		switch {
		case !validHost(p.Host) || p.Port < 1 || p.Port > 65535:
			return nil, badRequest("需要有效的目标地址和端口")
		case p.Rate < 1 || p.Rate > 200:
			return nil, badRequest("发包速率应在 1–200 个/秒之间")
		case p.DurationS < 1 || p.DurationS > 120:
			return nil, badRequest("持续时间应在 1–120 秒之间")
		case p.Size < 48 || p.Size > 1400:
			return nil, badRequest("包大小应在 48–1400 字节之间")
		}
		v = p
	case proto.JobBW:
		var p proto.BWParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, badRequest("参数格式错误: %v", err)
		}
		p.Host = normHost(p.Host)
		if p.DurationS == 0 {
			p.DurationS = bwDurationS
		}
		if p.Streams == 0 {
			p.Streams = 1
		}
		if p.Mode == "" {
			p.Mode = "upload"
		}
		switch {
		case !validHost(p.Host) || p.Port < 1 || p.Port > 65535:
			return nil, badRequest("需要有效的目标地址和端口")
		case p.Mode != "upload" && p.Mode != "download":
			return nil, badRequest("带宽测试方向只能是 upload 或 download")
		case p.DurationS < 1 || p.DurationS > 60:
			return nil, badRequest("带宽测试时长应在 1–60 秒之间")
		case p.Streams < 1 || p.Streams > 8:
			return nil, badRequest("连接数应在 1–8 之间")
		}
		v = p
	case proto.JobTrace:
		var p proto.TraceParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, badRequest("参数格式错误: %v", err)
		}
		p.Host = normHost(p.Host)
		if !validHost(p.Host) {
			return nil, badRequest("需要有效的目标地址")
		}
		v = p
	case proto.JobPing:
		var p proto.PingParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, badRequest("参数格式错误: %v", err)
		}
		p.Host = normHost(p.Host)
		if p.Method == "" {
			p.Method = proto.TaskICMP
		}
		if p.Count == 0 {
			p.Count = 10
		}
		switch {
		case !validHost(p.Host):
			return nil, badRequest("需要有效的目标地址")
		case !oneOf(p.Method, proto.TaskICMP, proto.TaskTCP, proto.TaskUDP):
			return nil, badRequest("方法只能是 icmp、tcp 或 udp")
		case p.Method != proto.TaskICMP && (p.Port < 1 || p.Port > 65535):
			return nil, badRequest("TCP/UDP 需要 1–65535 之间的端口")
		case p.Count < 1 || p.Count > 100:
			return nil, badRequest("次数应在 1–100 之间")
		}
		if p.Method == proto.TaskICMP {
			p.Port = 0
		}
		v = p
	default:
		return nil, badRequest("未知的作业类型 %q", typ)
	}
	b, err := json.Marshal(v)
	return b, err
}

// jobTimeout is how long a running job may take before it is failed.
func jobTimeout(j store.Job) time.Duration {
	var p struct {
		DurationS int `json:"duration_s"`
		Count     int `json:"count"`
	}
	_ = json.Unmarshal(j.Params, &p)
	switch j.Type {
	case proto.JobUDPBurst, proto.JobBW:
		return time.Duration(p.DurationS)*time.Second + 90*time.Second
	case proto.JobPing:
		return time.Duration(p.Count)*2*time.Second + 60*time.Second
	default:
		return 2 * time.Minute
	}
}

type jobIn struct {
	ProbeID     int64           `json:"probe_id"`
	Type        string          `json:"type"`
	Params      json.RawMessage `json:"params"`
	Label       string          `json:"label"`
	CandidateID *int64          `json:"candidate_id"`
	PlanID      *int64          `json:"plan_id"`
}

func (h *Hub) apiCreateJob(r *http.Request) (any, error) {
	var in jobIn
	if _, err := decodeBody(r, &in, 1<<16); err != nil {
		return nil, err
	}
	if _, err := h.st.Probe(in.ProbeID); err != nil {
		return nil, badRequest("探针不存在")
	}
	params, err := normalizeJob(in.Type, in.Params)
	if err != nil {
		return nil, err
	}
	j := store.Job{ProbeID: in.ProbeID, Type: in.Type, Params: params, Label: clip(strings.TrimSpace(in.Label), 200),
		CandidateID: in.CandidateID, PlanID: in.PlanID}
	if err := h.st.CreateJob(&j); err != nil {
		return nil, err
	}
	h.notify()
	return j, nil
}

type plannedJob struct {
	probe  int64
	typ    string
	params any
	label  string
}

// acceptanceJobs builds the acceptance sequence of docs/03 section 12.
func acceptanceJobs(o, l, r store.Probe, c store.Candidate) []plannedJob {
	rh, rp := r.EffectiveHost(), r.EffectivePort()
	lh, lp := l.EffectiveHost(), l.EffectivePort()
	burst := func(host string, port int) proto.UDPBurstParams {
		return proto.UDPBurstParams{Host: host, Port: port, Rate: burstRate, DurationS: burstDurationS, Size: burstSize}
	}
	bw := func(host string, port int, mode string) proto.BWParams {
		return proto.BWParams{Host: host, Port: port, Mode: mode, DurationS: bwDurationS, Streams: 1}
	}
	fwd := c.ForwardHost != "" && c.ForwardPort > 0
	jobs := []plannedJob{
		{o.ID, proto.JobUDPBurst, burst(rh, rp), "第一段 UDP 突发：本地 → 中转"},
		{r.ID, proto.JobUDPBurst, burst(lh, lp), "第二段 UDP 突发：中转 → 落地"},
	}
	if fwd {
		jobs = append(jobs, plannedJob{o.ID, proto.JobUDPBurst, burst(c.ForwardHost, c.ForwardPort), "全程 UDP 突发：本地 → 转发端口 → 落地"})
	}
	jobs = append(jobs,
		plannedJob{o.ID, proto.JobBW, bw(rh, rp, "upload"), "第一段带宽：本地 → 中转（上传）"},
		plannedJob{o.ID, proto.JobBW, bw(rh, rp, "download"), "第一段带宽：中转 → 本地（下载）"},
		plannedJob{r.ID, proto.JobBW, bw(lh, lp, "upload"), "第二段带宽：中转 → 落地（上传）"},
		plannedJob{r.ID, proto.JobBW, bw(lh, lp, "download"), "第二段带宽：落地 → 中转（下载）"},
	)
	if fwd {
		jobs = append(jobs, plannedJob{o.ID, proto.JobBW, bw(c.ForwardHost, c.ForwardPort, "upload"), "全程带宽：本地 → 转发端口 → 落地（上传）"})
	}
	return jobs
}

func (h *Hub) apiAcceptance(r *http.Request) (any, error) {
	pid, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	cid, err := pathID(r, "cid")
	if err != nil {
		return nil, err
	}
	plan, err := h.st.Plan(pid)
	if err != nil {
		return nil, err
	}
	c, err := h.st.Candidate(cid)
	if err != nil {
		return nil, err
	}
	if plan.OriginProbeID == nil || plan.LandingProbeID == nil {
		return nil, badRequest("%s", errNoPlanProbes.Error())
	}
	if c.RelayProbeID == nil {
		return nil, badRequest("请先为这个候选关联中转探针（买下并安装探针之后）")
	}
	now := time.Now().Unix()
	var ps [3]store.Probe
	var offline []string
	for i, id := range []int64{*plan.OriginProbeID, *plan.LandingProbeID, *c.RelayProbeID} {
		p, err := h.st.Probe(id)
		if err != nil {
			return nil, badRequest("方案或候选引用的探针不存在")
		}
		ps[i] = p
		if !online(p, now) {
			offline = append(offline, p.Name)
		}
	}
	if len(offline) > 0 {
		return nil, badRequest("以下探针不在线，无法验收：%s", strings.Join(offline, "、"))
	}
	o, l, rl := ps[0], ps[1], ps[2]
	if rl.EffectiveHost() == "" || l.EffectiveHost() == "" {
		return nil, badRequest("中转或落地探针的公网地址未知")
	}
	for _, st := range []string{"pending", "running"} {
		js, err := h.st.Jobs(store.JobFilter{CandidateID: cid, Status: st, Limit: 1000})
		if err != nil {
			return nil, err
		}
		for _, j := range js {
			if strings.HasPrefix(j.Batch, "acc-") {
				return nil, badRequest("这个候选已有一轮验收正在进行")
			}
		}
	}
	batch := fmt.Sprintf("acc-%d-%s", now, randHex(4))
	planned := acceptanceJobs(o, l, rl, c)
	for i, pj := range planned {
		params, err := json.Marshal(pj.params)
		if err != nil {
			return nil, err
		}
		j := store.Job{ProbeID: pj.probe, Type: pj.typ, Params: params, Batch: batch, Seq: i + 1, Label: pj.label,
			CandidateID: &cid, PlanID: &pid}
		if err := h.st.CreateJob(&j); err != nil {
			return nil, err
		}
	}
	h.notify()
	return map[string]any{"batch": batch, "jobs": len(planned)}, nil
}

// expireJobs fails jobs whose probe never picked them up or never answered.
func (h *Hub) expireJobs(now time.Time) {
	changed := false
	pending, err := h.st.Jobs(store.JobFilter{Status: "pending", Limit: 1000})
	if err != nil {
		h.logf("检查作业超时失败: %v", err)
		return
	}
	for _, j := range pending {
		limit := pendingTimeout + time.Duration(j.Seq)*3*time.Minute
		if now.Sub(time.Unix(j.CreatedAt, 0)) > limit {
			_ = h.st.FailJob(j.ID, "探针离线或长时间未领取，作业已取消", now.Unix())
			changed = true
		}
	}
	running, err := h.st.Jobs(store.JobFilter{Status: "running", Limit: 1000})
	if err != nil {
		return
	}
	for _, j := range running {
		if now.Sub(time.Unix(j.StartedAt, 0)) > jobTimeout(j) {
			_ = h.st.FailJob(j.ID, "探针没有在规定时间内返回结果", now.Unix())
			changed = true
		}
	}
	if changed {
		h.notify()
	}
}

func (h *Hub) jobTimeoutLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			h.expireJobs(now)
		}
	}
}
