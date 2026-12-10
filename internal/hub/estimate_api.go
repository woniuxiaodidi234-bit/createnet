package hub

import (
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/estimate"
	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// storeFetcher feeds the estimate engine from the database.
type storeFetcher struct{ st *store.Store }

func (f storeFetcher) Info(probeID int64, key string, from, to int64) (estimate.SeriesInfo, error) {
	m, r, e, err := f.st.SeriesInfo(probeID, key, from, to)
	return estimate.SeriesInfo{Minutes: m, Recv: r, LastErr: e}, err
}

func (f storeFetcher) Minutes(probeID int64, key string, from, to int64) ([]estimate.Minute, error) {
	rows, err := f.st.MinuteRows(probeID, key, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]estimate.Minute, len(rows))
	for i, r := range rows {
		out[i] = estimate.Minute{TS: r.TS, Sent: r.Sent, Recv: r.Recv, P50: r.P50, Jitter: r.Jitter, Burst: r.Burst}
	}
	return out, nil
}

func (h *Hub) estimateRoutes(mux *http.ServeMux) {
	a := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.admin(handle(fn)))
	}
	a("GET /api/plans/{id}/ranking", h.apiRanking)
	a("GET /api/plans/{id}/locations", h.apiLocations)
	a("GET /api/plans/{id}/candidates/{cid}", h.apiCandidateDetail)
}

// queryDays reads ?days= (1, 3, 7, 14 or 30; default from the settings).
func (h *Hub) queryDays(r *http.Request) (int, error) {
	s := r.URL.Query().Get("days")
	if s == "" {
		return h.Settings().DefaultDays, nil
	}
	d, err := strconv.Atoi(s)
	switch {
	case err != nil:
		return 0, badRequest("days 参数无效")
	case d == 1 || d == 3 || d == 7 || d == 14 || d == 30:
		return d, nil
	default:
		return 0, badRequest("时间窗口只能是 1、3、7、14 或 30 天")
	}
}

func queryScene(r *http.Request) string {
	if r.URL.Query().Get("scene") == "stream" {
		return "stream"
	}
	return "game"
}

// planEstimate evaluates (or returns the cached evaluation of) a plan.
func (h *Hub) planEstimate(plan store.Plan, days int) (*estimate.PlanResult, error) {
	v, err := h.est.get(cacheKey("plan", plan.ID, days), func() (any, error) {
		cands, err := h.st.Candidates()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		e, err := estimate.NewEngine(storeFetcher{h.st}, plan, days, now, h.Settings().Score)
		if err != nil {
			return nil, badRequest("%s", err.Error())
		}
		return e.Evaluate(cands, days, now)
	})
	if err != nil {
		return nil, err
	}
	return v.(*estimate.PlanResult), nil
}

func (h *Hub) planFromPath(r *http.Request) (store.Plan, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return store.Plan{}, err
	}
	return h.st.Plan(id)
}

func (h *Hub) apiRanking(r *http.Request) (any, error) {
	plan, err := h.planFromPath(r)
	if err != nil {
		return nil, err
	}
	days, err := h.queryDays(r)
	if err != nil {
		return nil, err
	}
	pr, err := h.planEstimate(plan, days)
	if err != nil {
		return nil, err
	}
	rk := pr.Rank(queryScene(r))
	return map[string]any{
		"plan": plan, "days": days, "from": pr.From, "to": pr.To, "generated_at": pr.GeneratedAt,
		"scene": rk.Scene, "items": rk.Items, "pending": rk.Pending, "references": rk.References, "rejected": rk.Rejected,
	}, nil
}

func (h *Hub) apiLocations(r *http.Request) (any, error) {
	plan, err := h.planFromPath(r)
	if err != nil {
		return nil, err
	}
	days, err := h.queryDays(r)
	if err != nil {
		return nil, err
	}
	pr, err := h.planEstimate(plan, days)
	if err != nil {
		return nil, err
	}
	rec := pr.Recommend(queryScene(r))
	return map[string]any{
		"plan": plan, "days": days, "generated_at": pr.GeneratedAt,
		"scene": rec.Scene, "locations": rec.Locations, "providers": rec.Providers,
	}, nil
}

// targetStatus is the latest minute of a target as seen by one probe.
type targetStatus struct {
	TargetID int64      `json:"target_id"`
	ProbeID  int64      `json:"probe_id"`
	Role     string     `json:"role"`
	Key      string     `json:"key"`
	Last     *roundView `json:"last"`
}

// traceView is the route history of a target from one probe.
type traceView struct {
	TargetID int64            `json:"target_id"`
	Host     string           `json:"host"`
	ProbeID  int64            `json:"probe_id"`
	Role     string           `json:"role"`
	Key      string           `json:"key"`
	Latest   *store.TraceRec  `json:"latest"`
	Changes  []store.TraceRec `json:"changes"`
}

// jobView adds the acceptance verdict to a job.
type jobView struct {
	store.Job
	Verdict *estimate.Verdict `json:"verdict"`
}

// batchView is one acceptance run.
type batchView struct {
	Batch     string    `json:"batch"`
	CreatedAt int64     `json:"created_at"`
	Done      bool      `json:"done"`
	Pass      *bool     `json:"pass"`
	Jobs      []jobView `json:"jobs"`
}

func probeRole(t store.Target) (origin, landing bool) {
	switch t.Side {
	case sideEntry:
		return true, false
	case sideExit:
		return false, true
	default:
		return true, true
	}
}

func (h *Hub) apiCandidateDetail(r *http.Request) (any, error) {
	plan, err := h.planFromPath(r)
	if err != nil {
		return nil, err
	}
	cid, err := pathID(r, "cid")
	if err != nil {
		return nil, err
	}
	c, err := h.st.Candidate(cid)
	if err != nil {
		return nil, err
	}
	days, err := h.queryDays(r)
	if err != nil {
		return nil, err
	}
	pr, err := h.planEstimate(plan, days)
	if err != nil {
		return nil, err
	}
	est := pr.Find(cid)
	if est == nil { // created after the cached evaluation
		h.est.clear()
		if pr, err = h.planEstimate(plan, days); err != nil {
			return nil, err
		}
		if est = pr.Find(cid); est == nil {
			return nil, notFound("候选")
		}
	}
	v, err := h.est.get(cacheKey("detail", plan.ID, cid, days), func() (any, error) {
		e, err := estimate.NewEngine(storeFetcher{h.st}, plan, days, time.Now(), h.Settings().Score)
		if err != nil {
			return nil, badRequest("%s", err.Error())
		}
		return e.Detail(c, *est)
	})
	if err != nil {
		return nil, err
	}
	det := v.(*estimate.Detail)
	s := h.Settings()
	o, l := *plan.OriginProbeID, *plan.LandingProbeID

	statuses := []targetStatus{}
	traces := []traceView{}
	for _, t := range c.Targets {
		onO, onL := probeRole(t)
		for _, pr := range []struct {
			on   bool
			id   int64
			role string
		}{{onO, o, proto.RoleOrigin}, {onL, l, proto.RoleLanding}} {
			if !pr.on {
				continue
			}
			key := proto.TargetKey(t.ID, t.Method)
			ts := targetStatus{TargetID: t.ID, ProbeID: pr.id, Role: pr.role, Key: key}
			if last, err := h.st.LastRound(pr.id, key); err != nil {
				return nil, err
			} else if last != nil {
				rv := viewRound(*last)
				ts.Last = &rv
			}
			statuses = append(statuses, ts)
			tk := proto.TraceKey(t.ID)
			recs, err := h.st.Traces(pr.id, tk, 50)
			if err != nil {
				return nil, err
			}
			if len(recs) == 0 && !t.Trace {
				continue
			}
			tv := traceView{TargetID: t.ID, Host: t.Host, ProbeID: pr.id, Role: pr.role, Key: tk, Changes: []store.TraceRec{}}
			for i := range recs {
				h.enrichTrace(&recs[i], s)
				if tv.Latest == nil {
					rec := recs[i]
					tv.Latest = &rec
				}
				if recs[i].Changed {
					tv.Changes = append(tv.Changes, recs[i])
				}
			}
			traces = append(traces, tv)
		}
	}

	jobs, err := h.st.Jobs(store.JobFilter{CandidateID: cid, Limit: 300})
	if err != nil {
		return nil, err
	}
	jvs := make([]jobView, 0, len(jobs))
	batchIdx := map[string]int{}
	batches := []batchView{}
	for _, j := range jobs {
		jv := jobView{Job: j}
		if j.Type == proto.JobUDPBurst && j.Status == "done" {
			var br measure.BurstResult
			if json.Unmarshal(j.Result, &br) == nil {
				v := estimate.JudgeBurst(br, s.Acceptance)
				jv.Verdict = &v
			}
		}
		jvs = append(jvs, jv)
		if !strings.HasPrefix(j.Batch, "acc-") {
			continue
		}
		i, ok := batchIdx[j.Batch]
		if !ok {
			i = len(batches)
			batchIdx[j.Batch] = i
			batches = append(batches, batchView{Batch: j.Batch, CreatedAt: j.CreatedAt})
		}
		batches[i].Jobs = append(batches[i].Jobs, jv)
	}
	for i := range batches {
		b := &batches[i]
		sort.Slice(b.Jobs, func(x, y int) bool { return b.Jobs[x].Seq < b.Jobs[y].Seq })
		b.Done = true
		pass := true
		for _, j := range b.Jobs {
			if j.Status == "pending" || j.Status == "running" {
				b.Done = false
			}
			if j.Type == proto.JobUDPBurst && (j.Status == "failed" || (j.Verdict != nil && !j.Verdict.Pass)) {
				pass = false
			}
		}
		if b.Done {
			b.Pass = &pass
		}
	}

	acc := map[string]any{"a_level": est.Level == estimate.LevelA, "a_level_peak_minutes": 0, "refund_days_left": nil}
	if est.Level == estimate.LevelA {
		acc["a_level_peak_minutes"] = est.PeakMinutes
	}
	if c.RefundDeadline != "" {
		loc := det.Window.Loc
		if d, err := time.ParseInLocation("2006-01-02", c.RefundDeadline, loc); err == nil {
			end := d.AddDate(0, 0, 1)
			acc["refund_days_left"] = int(math.Ceil(time.Until(end).Hours() / 24))
		}
	}
	return map[string]any{
		"plan": plan, "candidate": c, "days": days, "from": det.Window.From, "to": det.Window.To,
		"estimate": det.Estimate, "legs": det.Legs, "series": det.Series, "hourly": det.Hourly,
		"targets": statuses, "traces": traces, "jobs": jvs, "batches": batches, "acceptance": acc,
	}, nil
}
