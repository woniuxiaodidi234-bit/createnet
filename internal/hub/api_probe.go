package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

const (
	maxResultsBody = 32 << 20
	maxJobBody     = 4 << 20
	// A minute reported this far in the future is rejected (clock trouble).
	maxFutureSec = 180
)

type probeHandler func(w http.ResponseWriter, r *http.Request, p store.Probe)

// probeAuth authenticates a probe by its bearer token.
func (h *Hub) probeAuth(fn probeHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		if tok == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "缺少探针令牌"})
			return
		}
		p, err := h.st.ProbeByToken(tok)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "探针令牌无效"})
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		fn(w, r, p)
	}
}

func (h *Hub) probeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/probe/hello", h.probeAuth(h.handleHello))
	mux.HandleFunc("GET /api/probe/poll", h.probeAuth(h.handlePoll))
	mux.HandleFunc("POST /api/probe/results", h.probeAuth(h.handleResults))
	mux.HandleFunc("POST /api/probe/jobs/{id}", h.probeAuth(h.handleJobResult))
}

func (h *Hub) handleHello(w http.ResponseWriter, r *http.Request, p store.Probe) {
	var in proto.Hello
	if err := readJSON(r, &in, 1<<16); err != nil {
		writeErr(w, err)
		return
	}
	now := time.Now()
	ip := h.clientIP(r)
	readdress := ip != p.RemoteIP || (in.ListenPort > 0 && in.ListenPort != p.ListenPort)
	caps, _ := json.Marshal(in.Caps)
	p.LastSeen = now.Unix()
	p.RemoteIP = ip
	p.Version = clip(in.Version, 64)
	p.OS = clip(in.OS, 32)
	p.Arch = clip(in.Arch, 32)
	p.Hostname = clip(in.Hostname, 128)
	if in.TimeMs > 0 {
		p.ClockSkewMs = in.TimeMs - now.UnixMilli()
	}
	p.Caps = string(caps)
	if in.ListenPort > 0 && in.ListenPort <= 65535 {
		p.ListenPort = in.ListenPort
	}
	if err := h.st.UpdateProbeHello(&p); err != nil {
		writeErr(w, err)
		return
	}
	if readdress {
		// Other probes reach this one through its address: tasks change.
		h.configChanged()
	}
	writeJSON(w, http.StatusOK, proto.HelloResp{
		ProbeID: p.ID, Name: p.Name, Role: p.Role, MeshKey: h.meshKey, ServerTimeMs: time.Now().UnixMilli(),
	})
}

func (h *Hub) tasksFor(id int64) (int64, []proto.Task, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.tasks[id]
	if t == nil {
		t = []proto.Task{}
	}
	return h.version, t, h.changeCh
}

func (h *Hub) handlePoll(w http.ResponseWriter, r *http.Request, p store.Probe) {
	have, _ := strconv.ParseInt(r.URL.Query().Get("v"), 10, 64)
	ip := h.clientIP(r)
	if err := h.st.TouchProbe(p.ID, time.Now().Unix(), ip); err != nil {
		writeErr(w, err)
		return
	}
	if ip != p.RemoteIP && p.PublicHost == "" {
		h.configChanged()
	}
	deadline := time.NewTimer(h.opts.PollWait)
	defer deadline.Stop()
	for {
		ver, tasks, ch := h.tasksFor(p.ID)
		jobs, err := h.st.ClaimJobs(p.ID, time.Now().Unix())
		if err != nil {
			writeErr(w, err)
			return
		}
		if ver != have || len(jobs) > 0 {
			h.writePoll(w, ver, tasks, jobs)
			return
		}
		select {
		case <-ch:
		case <-deadline.C:
			h.writePoll(w, ver, tasks, nil)
			return
		case <-r.Context().Done():
			// Client gone or hub shutting down: the probe retries.
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "汇总端正在关闭"})
			return
		}
	}
}

func (h *Hub) writePoll(w http.ResponseWriter, ver int64, tasks []proto.Task, jobs []store.Job) {
	resp := proto.PollResp{Version: ver, Tasks: tasks, Jobs: []proto.Job{}}
	for _, j := range jobs {
		resp.Jobs = append(resp.Jobs, proto.Job{ID: j.ID, Type: j.Type, Params: j.Params})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Hub) handleResults(w http.ResponseWriter, r *http.Request, p store.Probe) {
	var in proto.Results
	if err := readJSON(r, &in, maxResultsBody); err != nil {
		writeErr(w, err)
		return
	}
	now := time.Now().Unix()
	rounds := in.Rounds[:0]
	dropped := 0
	for _, rd := range in.Rounds {
		if !proto.ValidKey(rd.Key) || rd.TS%60 != 0 || rd.TS > now+maxFutureSec || rd.TS <= 0 ||
			rd.Sent < 0 || rd.Recv < 0 || rd.Recv > rd.Sent {
			dropped++
			continue
		}
		rd.Err = clip(rd.Err, 300)
		rounds = append(rounds, rd)
	}
	if err := h.st.UpsertRounds(p.ID, rounds); err != nil {
		writeErr(w, err)
		return
	}
	var ips []string
	for _, t := range in.Traces {
		if !proto.ValidKey(t.Key) || t.TS <= 0 || t.TS > now+maxFutureSec || len(t.Hops) > 64 {
			dropped++
			continue
		}
		t.Err = clip(t.Err, 300)
		if _, err := h.st.InsertTrace(p.ID, t); err != nil {
			writeErr(w, err)
			return
		}
		for _, hop := range t.Hops {
			if hop.IP != "" {
				ips = append(ips, hop.IP)
			}
		}
	}
	if dropped > 0 {
		h.logf("探针 %s 上报了 %d 条无效记录，已忽略", p.Name, dropped)
	}
	// New measurements reach the estimates when their 60 s cache expires;
	// clearing it here would recompute everything on every upload.
	h.lookupLater(ips)
	_ = h.st.TouchProbe(p.ID, now, h.clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stored": len(rounds), "dropped": dropped})
}

func (h *Hub) handleJobResult(w http.ResponseWriter, r *http.Request, p store.Probe) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, badRequest("作业 ID 无效"))
		return
	}
	var in proto.JobResult
	if err := readJSON(r, &in, maxJobBody); err != nil {
		writeErr(w, err)
		return
	}
	if in.OK && len(in.Result) > 0 && !json.Valid(in.Result) {
		in.OK, in.Result, in.Error = false, nil, "探针返回的结果不是有效的 JSON"
	}
	err = h.st.FinishJob(id, p.ID, in.OK, in.Result, clip(in.Error, 1000), time.Now().Unix())
	if errors.Is(err, store.ErrNotFound) {
		// Already timed out or cancelled: accept quietly so the probe stops retrying.
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	h.notify() // the next job of a batch may now run
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// clip truncates s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
