package estimate

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// Evidence levels (docs/03 section 8).
const (
	LevelA = "A"
	LevelB = "B"
	LevelC = "C"
	LevelD = "D"
	LevelE = "E"
)

// Modes say where the end-to-end numbers come from.
const (
	ModeForward = "fwd"   // measured through the relay's forwarding port
	ModeLegs    = "legs"  // two legs combined
	ModePeers   = "peers" // borrowed from similar candidates (D)
)

const (
	typePrivateLine = "private_line"
	typeReference   = "reference"
	statusRejected  = "rejected"
	sideBoth        = "both"
	sideEntry       = "entry"
	sideExit        = "exit"
)

func levelRank(l string) int {
	switch l {
	case LevelA:
		return 0
	case LevelB:
		return 1
	case LevelC:
		return 2
	case LevelD:
		return 3
	case LevelE:
		return 4
	}
	return 5
}

func worse(a, b string) string {
	if levelRank(a) >= levelRank(b) {
		return a
	}
	return b
}

// Source tells which series feeds a leg (leg 0 is the end-to-end fwd test).
type Source struct {
	Leg      int    `json:"leg"`
	Level    string `json:"level"`
	ProbeID  int64  `json:"probe_id"`
	Key      string `json:"key"`
	TargetID int64  `json:"target_id,omitempty"`
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	Method   string `json:"method"`
	Minutes  int    `json:"minutes"`
	Recv     int    `json:"recv"`
}

// Result is a candidate's estimate: the ranking item of docs/04 section 3.4.
type Result struct {
	CandidateID  int64    `json:"candidate_id"`
	Name         string   `json:"name"`
	Provider     string   `json:"provider"`
	ProviderID   *int64   `json:"provider_id"`
	Type         string   `json:"type"`
	Location     string   `json:"location"`
	RouteType    string   `json:"route_type"`
	Status       string   `json:"status"`
	RelayProbeID *int64   `json:"relay_probe_id"`
	Level        string   `json:"level"`
	HasEstimate  bool     `json:"has_estimate"`
	Mode         string   `json:"mode"`
	Sufficiency  string   `json:"sufficiency"`
	Days         int      `json:"days"`
	Minutes      int      `json:"minutes"`
	PeakMinutes  int      `json:"peak_minutes"`
	All          Stats    `json:"all"`
	Peak         Stats    `json:"peak"`
	Offpeak      Stats    `json:"offpeak"`
	DegrPct      *float64 `json:"degr_pct"`
	ScoreGame    *float64 `json:"score_game"`
	GradeGame    string   `json:"grade_game"`
	ScoreStream  *float64 `json:"score_stream"`
	GradeStream  string   `json:"grade_stream"`
	ScoredOn     string   `json:"scored_on"` // peak | all
	Peers        int      `json:"peers"`
	PeerIDs      []int64  `json:"peer_ids"`
	Reason       string   `json:"reason"`
	Warnings     []string `json:"warnings"`
	Sources      []Source `json:"sources"`
}

// Score returns the score of a scene ("game" or "stream").
func (r *Result) Score(scene string) *float64 {
	if scene == "stream" {
		return r.ScoreStream
	}
	return r.ScoreGame
}

// Engine evaluates the candidates of one plan.
type Engine struct {
	F     Fetcher
	W     Window
	Plan  store.Plan
	Score settings.Score
}

// NewEngine prepares an engine for the last days days. The plan must have
// both probes.
func NewEngine(f Fetcher, plan store.Plan, days int, now time.Time, score settings.Score) (*Engine, error) {
	if plan.OriginProbeID == nil || plan.LandingProbeID == nil {
		return nil, fmt.Errorf("方案缺少本地或落地探针")
	}
	loc, err := time.LoadLocation(plan.TZ)
	if err != nil {
		loc = time.UTC
	}
	return &Engine{F: f, Plan: plan, Score: score, W: NewWindow(days, now, loc, plan.PeakStart, plan.PeakEnd)}, nil
}

func (e *Engine) origin() int64  { return *e.Plan.OriginProbeID }
func (e *Engine) landing() int64 { return *e.Plan.LandingProbeID }

// own is a candidate's estimate from its own data.
type own struct {
	level    string // A, B, C; "" when there is no usable data
	mode     string
	e2e      []Point
	leg1     []Point
	leg2     []Point
	sources  []Source
	warnings []string
	reason   string
}

type option struct {
	t     store.Target
	probe int64
	key   string
	info  SeriesInfo
}

func sideOf(t store.Target) string {
	if t.Side == "" {
		return sideBoth
	}
	return t.Side
}

func probeName(leg int) string {
	if leg == 1 {
		return "本地探针"
	}
	return "落地探针"
}

// options lists the enabled targets of c on the given sides, measured by probe.
func (e *Engine) options(c store.Candidate, probe int64, sides ...string) ([]option, error) {
	var out []option
	for _, t := range c.Targets {
		if !t.Enabled {
			continue
		}
		ok := false
		for _, s := range sides {
			if sideOf(t) == s {
				ok = true
			}
		}
		if !ok {
			continue
		}
		key := proto.TargetKey(t.ID, t.Method)
		info, err := e.F.Info(probe, key, e.W.From, e.W.To)
		if err != nil {
			return nil, err
		}
		out = append(out, option{t: t, probe: probe, key: key, info: info})
	}
	return out, nil
}

// pick chooses the best option of a leg: B before C, then the most replies.
// Options without any reply in the window are "blocked" and only produce
// a warning (docs/03 section 5.1).
func pick(opts []option, leg int) (*option, []string) {
	var warns []string
	var best *option
	for i := range opts {
		o := &opts[i]
		if o.info.Minutes > 0 && o.info.Recv == 0 {
			w := fmt.Sprintf("%s测 %s（%s）在时间窗口内没有任何响应，可能禁 ping 或端口未开放，已忽略", probeName(leg), o.t.Host, strings.ToUpper(o.t.Method))
			if o.info.LastErr != "" && o.info.LastErr != "refused" {
				w += "（" + o.info.LastErr + "）"
			}
			warns = append(warns, w)
			continue
		}
		if o.info.Recv == 0 {
			continue
		}
		if best == nil || levelRank(o.t.Evidence) < levelRank(best.t.Evidence) ||
			(o.t.Evidence == best.t.Evidence && o.info.Recv > best.info.Recv) {
			best = o
		}
	}
	return best, warns
}

func (o *option) source(leg int) Source {
	return Source{Leg: leg, Level: o.t.Evidence, ProbeID: o.probe, Key: o.key, TargetID: o.t.ID, Host: o.t.Host,
		Port: o.t.Port, Method: o.t.Method, Minutes: o.info.Minutes, Recv: o.info.Recv}
}

// own evaluates a candidate's own data (docs/03 section 5.1).
func (e *Engine) own(c store.Candidate) (*own, error) {
	d := &own{}
	o, l := e.origin(), e.landing()
	if c.RelayProbeID != nil {
		done, err := e.ownA(c, d)
		if err != nil || done {
			return d, err
		}
	}
	isPrivate := c.Type == typePrivateLine
	opts1, err := e.options(c, o, sideBoth, sideEntry)
	if err != nil {
		return nil, err
	}
	best1, w1 := pick(opts1, 1)
	d.warnings = append(d.warnings, w1...)
	var best2 *option
	downgrade := false
	if isPrivate {
		exit, err := e.options(c, l, sideExit)
		if err != nil {
			return nil, err
		}
		var w2 []string
		best2, w2 = pick(exit, 2)
		d.warnings = append(d.warnings, w2...)
		if best2 == nil {
			both, err := e.options(c, l, sideBoth)
			if err != nil {
				return nil, err
			}
			best2, w2 = pick(both, 2)
			d.warnings = append(d.warnings, w2...)
			if best2 != nil {
				downgrade = true
				d.warnings = append(d.warnings, "专线缺少可用的出口测试点，第二段暂用落地探针测入口的数据，结果偏保守，可信度降一级")
			}
		}
	} else {
		opts2, err := e.options(c, l, sideBoth, sideExit)
		if err != nil {
			return nil, err
		}
		var w2 []string
		best2, w2 = pick(opts2, 2)
		d.warnings = append(d.warnings, w2...)
	}
	if best1 == nil || best2 == nil {
		d.reason = e.missingReason(c, best1, best2)
		return d, nil
	}
	m1, err := e.F.Minutes(o, best1.key, e.W.From, e.W.To)
	if err != nil {
		return nil, err
	}
	m2, err := e.F.Minutes(l, best2.key, e.W.From, e.W.To)
	if err != nil {
		return nil, err
	}
	extra := 0.0
	if isPrivate {
		extra = c.PrivateLatencyMs
		if extra <= 0 {
			d.warnings = append(d.warnings, "专线没有填写标称延迟，全程延迟可能偏低")
		}
	}
	d.e2e = combine(m1, m2, extra)
	d.leg1, d.leg2 = single(m1, 0), single(m2, 0)
	s1, s2 := best1.source(1), best2.source(2)
	d.sources = append(d.sources, s1, s2)
	if len(d.e2e) == 0 {
		d.reason = "两段数据在时间上没有重叠，暂时无法合成"
		return d, nil
	}
	d.mode = ModeLegs
	d.level = worse(s1.Level, s2.Level)
	if downgrade && d.level == LevelB {
		d.level = LevelC
	}
	return d, nil
}

// ownA uses the relay probe's measurements when there are enough of them.
// It returns true when the candidate is A level.
func (e *Engine) ownA(c store.Candidate, d *own) (bool, error) {
	o, l, r := e.origin(), e.landing(), *c.RelayProbeID
	k1, k2 := proto.P2PKey(o, r), proto.P2PKey(r, l)
	i1, err := e.F.Info(o, k1, e.W.From, e.W.To)
	if err != nil {
		return false, err
	}
	i2, err := e.F.Info(r, k2, e.W.From, e.W.To)
	if err != nil {
		return false, err
	}
	usable := func(i SeriesInfo) bool { return i.Minutes >= minAMinutes && i.Recv > 0 }
	loadLegs := func() ([]Minute, []Minute, error) {
		var m1, m2 []Minute
		if i1.Minutes > 0 {
			if m1, err = e.F.Minutes(o, k1, e.W.From, e.W.To); err != nil {
				return nil, nil, err
			}
			d.sources = append(d.sources, Source{Leg: 1, Level: LevelA, ProbeID: o, Key: k1, Method: proto.TaskUDP, Minutes: i1.Minutes, Recv: i1.Recv})
		}
		if i2.Minutes > 0 {
			if m2, err = e.F.Minutes(r, k2, e.W.From, e.W.To); err != nil {
				return nil, nil, err
			}
			d.sources = append(d.sources, Source{Leg: 2, Level: LevelA, ProbeID: r, Key: k2, Method: proto.TaskUDP, Minutes: i2.Minutes, Recv: i2.Recv})
		}
		return m1, m2, nil
	}
	if c.ForwardHost != "" && c.ForwardPort > 0 {
		fk := proto.FwdKey(c.ID)
		fi, err := e.F.Info(o, fk, e.W.From, e.W.To)
		if err != nil {
			return false, err
		}
		if fi.Minutes > 0 && fi.Recv == 0 {
			d.warnings = append(d.warnings, fmt.Sprintf("经转发端口 %s 的测试在时间窗口内没有任何响应，请检查中转上的转发设置", proto.JoinHostPort(c.ForwardHost, c.ForwardPort)))
		}
		if usable(fi) {
			fm, err := e.F.Minutes(o, fk, e.W.From, e.W.To)
			if err != nil {
				return false, err
			}
			d.sources = append(d.sources, Source{Leg: 0, Level: LevelA, ProbeID: o, Key: fk, Host: c.ForwardHost, Port: c.ForwardPort,
				Method: proto.TaskUDP, Minutes: fi.Minutes, Recv: fi.Recv})
			m1, m2, err := loadLegs()
			if err != nil {
				return false, err
			}
			d.e2e, d.leg1, d.leg2 = single(fm, 0), single(m1, 0), single(m2, 0)
			d.level, d.mode = LevelA, ModeForward
			return true, nil
		}
	}
	if usable(i1) && usable(i2) {
		m1, m2, err := loadLegs()
		if err != nil {
			return false, err
		}
		if pts := combine(m1, m2, 0); len(pts) > 0 {
			d.e2e, d.leg1, d.leg2 = pts, single(m1, 0), single(m2, 0)
			d.level, d.mode = LevelA, ModeLegs
			return true, nil
		}
		d.sources = nil
	}
	switch {
	case i1.Minutes > 0 && i1.Recv == 0:
		d.warnings = append(d.warnings, "本地探针到中转探针的 UDP 回显没有任何响应：请检查中转的回显端口是否对外开放（NAT 机需要填写映射后的公网端口）")
	case i2.Minutes > 0 && i2.Recv == 0:
		d.warnings = append(d.warnings, "中转探针到落地探针的 UDP 回显没有任何响应：请检查落地的回显端口是否对外开放")
	default:
		d.warnings = append(d.warnings, "已关联中转探针，A 级实测数据还不足 10 分钟，暂时使用测试点的数据")
	}
	return false, nil
}

func (e *Engine) missingReason(c store.Candidate, best1, best2 *option) string {
	enabled := 0
	for _, t := range c.Targets {
		if t.Enabled {
			enabled++
		}
	}
	switch {
	case len(c.Targets) == 0:
		return "没有测试点"
	case enabled == 0:
		return "测试点都已停用"
	case best1 == nil && best2 == nil:
		return "测试点还没有可用的数据"
	case best1 == nil:
		return "缺少第一段（本地 → 中转）的数据：没有入口侧可用的测试点"
	default:
		return "缺少第二段（中转 → 落地）的数据：没有出口侧可用的测试点"
	}
}

// result turns own data into a Result (levels A–C) or an unrated one.
func (e *Engine) result(c store.Candidate, d *own) Result {
	r := Result{
		CandidateID: c.ID, Name: c.Name, Provider: c.ProviderName, ProviderID: c.ProviderID, Type: c.Type,
		Location: c.Location, RouteType: c.RouteType, Status: c.Status, RelayProbeID: c.RelayProbeID,
		Warnings: append([]string{}, d.warnings...), Sources: append([]Source{}, d.sources...), PeerIDs: []int64{},
	}
	if d.level == "" {
		r.Reason = d.reason
		return r
	}
	r.Level, r.HasEstimate, r.Mode = d.level, true, d.mode
	peak, off := e.W.split(d.e2e)
	r.All, r.Peak, r.Offpeak = computeStats(d.e2e), computeStats(peak), computeStats(off)
	r.Minutes, r.PeakMinutes, r.Days = len(d.e2e), len(peak), e.W.days(d.e2e)
	r.DegrPct = degradation(r.Peak, r.Offpeak)
	st := r.Peak
	r.ScoredOn = "peak"
	if r.Peak.Minutes < minPeakMinutes {
		st, r.ScoredOn = r.All, "all"
		r.Warnings = append(r.Warnings, "尚未覆盖晚高峰（高峰数据不足 30 分钟），评分暂用全部数据")
	}
	r.ScoreGame = sceneScore(e.Score.Game, st, r.DegrPct)
	r.ScoreStream = sceneScore(e.Score.Stream, st, r.DegrPct)
	r.GradeGame, r.GradeStream = Grade(r.ScoreGame), Grade(r.ScoreStream)
	r.Sufficiency = sufficiency(r.Minutes, r.PeakMinutes)
	return r
}

// PlanResult holds the estimates of every candidate of a plan.
type PlanResult struct {
	PlanID      int64    `json:"plan_id"`
	Days        int      `json:"days"`
	From        int64    `json:"from"`
	To          int64    `json:"to"`
	GeneratedAt int64    `json:"generated_at"`
	Results     []Result `json:"results"`
}

// Find returns the result of a candidate.
func (p *PlanResult) Find(id int64) *Result {
	for i := range p.Results {
		if p.Results[i].CandidateID == id {
			return &p.Results[i]
		}
	}
	return nil
}

func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Evaluate estimates every candidate and applies the D-level rule.
func (e *Engine) Evaluate(cands []store.Candidate, days int, now time.Time) (*PlanResult, error) {
	pr := &PlanResult{PlanID: e.Plan.ID, Days: days, From: e.W.From, To: e.W.To, GeneratedAt: now.Unix(), Results: []Result{}}
	for _, c := range cands {
		d, err := e.own(c)
		if err != nil {
			return nil, err
		}
		pr.Results = append(pr.Results, e.result(c, d))
	}
	applyPeers(pr.Results)
	return pr, nil
}

// applyPeers gives candidates without data the median of similar
// candidates (same location and route type) that have their own data.
func applyPeers(rs []Result) {
	for i := range rs {
		r := &rs[i]
		if r.HasEstimate {
			continue
		}
		var peers []*Result
		if norm(r.Location) != "" {
			for j := range rs {
				p := &rs[j]
				if j != i && p.HasEstimate && levelRank(p.Level) <= levelRank(LevelC) &&
					norm(p.Location) == norm(r.Location) && norm(p.RouteType) == norm(r.RouteType) {
					peers = append(peers, p)
				}
			}
		}
		if len(peers) == 0 {
			r.Level = LevelE
			if r.Reason == "" {
				r.Reason = "没有数据"
			}
			r.Warnings = append(r.Warnings, "没有可用的数据，也没有同位置、同线路类型的候选可以参考，建议买月付或在退款期内实测")
			continue
		}
		borrowFromPeers(r, peers)
	}
}

func medianPtr(vals []*float64) *float64 {
	var xs []float64
	for _, v := range vals {
		if v != nil {
			xs = append(xs, *v)
		}
	}
	return measure.FloatPtr(measure.Median(xs))
}

func medianStats(ss []Stats) Stats {
	pick := func(f func(Stats) *float64) *float64 {
		vals := make([]*float64, len(ss))
		for i, s := range ss {
			vals[i] = f(s)
		}
		return medianPtr(vals)
	}
	mins := make([]float64, len(ss))
	for i, s := range ss {
		mins[i] = float64(s.Minutes)
	}
	return Stats{
		Minutes: int(measure.Median(mins)),
		RTTP50:  pick(func(s Stats) *float64 { return s.RTTP50 }), RTTP95: pick(func(s Stats) *float64 { return s.RTTP95 }),
		LossPct: pick(func(s Stats) *float64 { return s.LossPct }), Jitter: pick(func(s Stats) *float64 { return s.Jitter }),
		Spike: pick(func(s Stats) *float64 { return s.Spike }), BurstPerHour: pick(func(s Stats) *float64 { return s.BurstPerHour }),
	}
}

func borrowFromPeers(r *Result, peers []*Result) {
	var all, peak, off []Stats
	var degr, game, stream []*float64
	for _, p := range peers {
		all, peak, off = append(all, p.All), append(peak, p.Peak), append(off, p.Offpeak)
		degr, game, stream = append(degr, p.DegrPct), append(game, p.ScoreGame), append(stream, p.ScoreStream)
		r.PeerIDs = append(r.PeerIDs, p.CandidateID)
	}
	r.Level, r.HasEstimate, r.Mode, r.Peers = LevelD, true, ModePeers, len(peers)
	r.All, r.Peak, r.Offpeak = medianStats(all), medianStats(peak), medianStats(off)
	r.DegrPct = medianPtr(degr)
	round := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := math.Round(*p)
		return &v
	}
	r.ScoreGame, r.ScoreStream = round(medianPtr(game)), round(medianPtr(stream))
	r.GradeGame, r.GradeStream = Grade(r.ScoreGame), Grade(r.ScoreStream)
	r.Warnings = append(r.Warnings, fmt.Sprintf("%s；借用了 %d 个同位置、同线路类型候选的中位数，只能粗略参考", r.Reason, len(peers)))
}

// Ranking is the plan overview (docs/05 section 2).
type Ranking struct {
	Scene      string   `json:"scene"`
	Items      []Result `json:"items"`      // A–C, sorted by the scene score
	Pending    []Result `json:"pending"`    // D–E: 待验证
	References []Result `json:"references"` // location reference points
	Rejected   []Result `json:"rejected"`
}

func sortResults(rs []Result, scene string) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i].Score(scene), rs[j].Score(scene)
		if (a == nil) != (b == nil) {
			return a != nil
		}
		if a != nil && *a != *b {
			return *a > *b
		}
		if rs[i].Level != rs[j].Level {
			return levelRank(rs[i].Level) < levelRank(rs[j].Level)
		}
		return rs[i].CandidateID < rs[j].CandidateID
	})
}

// Rank splits and sorts the results for a scene ("game" or "stream").
func (p *PlanResult) Rank(scene string) Ranking {
	rk := Ranking{Scene: scene, Items: []Result{}, Pending: []Result{}, References: []Result{}, Rejected: []Result{}}
	for _, r := range p.Results {
		switch {
		case r.Status == statusRejected:
			rk.Rejected = append(rk.Rejected, r)
		case r.Type == typeReference:
			rk.References = append(rk.References, r)
		case levelRank(r.Level) <= levelRank(LevelC):
			rk.Items = append(rk.Items, r)
		default:
			rk.Pending = append(rk.Pending, r)
		}
	}
	for _, l := range [][]Result{rk.Items, rk.Pending, rk.References, rk.Rejected} {
		sortResults(l, scene)
	}
	return rk
}

// Pick names the best candidate of a group for a scene.
type Pick struct {
	CandidateID int64   `json:"candidate_id"`
	Name        string  `json:"name"`
	Provider    string  `json:"provider"`
	Type        string  `json:"type"`
	Level       string  `json:"level"`
	Score       float64 `json:"score"`
	Grade       string  `json:"grade"`
}

func bestPick(rs []*Result, scene string) *Pick {
	var best *Result
	for _, r := range rs {
		s := r.Score(scene)
		if s == nil {
			continue
		}
		if best == nil || *s > *best.Score(scene) ||
			(*s == *best.Score(scene) && levelRank(r.Level) < levelRank(best.Level)) {
			best = r
		}
	}
	if best == nil {
		return nil
	}
	s := *best.Score(scene)
	return &Pick{CandidateID: best.CandidateID, Name: best.Name, Provider: best.Provider, Type: best.Type,
		Level: best.Level, Score: s, Grade: Grade(&s)}
}

// Location is one row of the location ranking (docs/03 section 11).
type Location struct {
	Location   string   `json:"location"`
	Count      int      `json:"count"`
	BestLevel  string   `json:"best_level"`
	BestGame   *Pick    `json:"best_game"`
	BestStream *Pick    `json:"best_stream"`
	PeakRTTP50 *float64 `json:"peak_rtt_p50"`
}

// Provider summarises one seller (docs/03 section 11).
type Provider struct {
	ProviderID *int64 `json:"provider_id"`
	Provider   string `json:"provider"`
	Count      int    `json:"count"`
	Rated      int    `json:"rated"`
	BestGame   *Pick  `json:"best_game"`
	BestStream *Pick  `json:"best_stream"`
}

// Recommendations is the location ranking and the provider summary.
type Recommendations struct {
	Scene     string     `json:"scene"`
	Locations []Location `json:"locations"`
	Providers []Provider `json:"providers"`
}

// Recommend groups the rated candidates by location and by provider.
// Rejected candidates are left out; reference points count only for
// locations.
func (p *PlanResult) Recommend(scene string) Recommendations {
	rec := Recommendations{Scene: scene, Locations: []Location{}, Providers: []Provider{}}
	locIdx := map[string]int{}
	var locMembers [][]*Result
	provIdx := map[string]int{}
	var provMembers [][]*Result
	for i := range p.Results {
		r := &p.Results[i]
		if r.Status == statusRejected {
			continue
		}
		if r.Type != typeReference {
			pk := norm(r.Provider)
			j, ok := provIdx[pk]
			if !ok {
				j = len(rec.Providers)
				provIdx[pk] = j
				rec.Providers = append(rec.Providers, Provider{ProviderID: r.ProviderID, Provider: r.Provider})
				provMembers = append(provMembers, nil)
			}
			rec.Providers[j].Count++
			if r.HasEstimate {
				rec.Providers[j].Rated++
				provMembers[j] = append(provMembers[j], r)
			}
		}
		lk := norm(r.Location)
		if !r.HasEstimate || lk == "" {
			continue
		}
		j, ok := locIdx[lk]
		if !ok {
			j = len(rec.Locations)
			locIdx[lk] = j
			rec.Locations = append(rec.Locations, Location{Location: strings.TrimSpace(r.Location), BestLevel: r.Level})
			locMembers = append(locMembers, nil)
		}
		loc := &rec.Locations[j]
		loc.Count++
		if levelRank(r.Level) < levelRank(loc.BestLevel) {
			loc.BestLevel = r.Level
		}
		locMembers[j] = append(locMembers[j], r)
	}
	for j := range rec.Locations {
		var p50s []*float64
		for _, r := range locMembers[j] {
			p50s = append(p50s, r.Peak.RTTP50)
		}
		rec.Locations[j].PeakRTTP50 = medianPtr(p50s)
		rec.Locations[j].BestGame = bestPick(locMembers[j], "game")
		rec.Locations[j].BestStream = bestPick(locMembers[j], "stream")
	}
	for j := range rec.Providers {
		rec.Providers[j].BestGame = bestPick(provMembers[j], "game")
		rec.Providers[j].BestStream = bestPick(provMembers[j], "stream")
	}
	best := func(g, s *Pick) *Pick {
		if scene == "stream" {
			return s
		}
		return g
	}
	sort.SliceStable(rec.Locations, func(i, j int) bool {
		a, b := best(rec.Locations[i].BestGame, rec.Locations[i].BestStream), best(rec.Locations[j].BestGame, rec.Locations[j].BestStream)
		if (a == nil) != (b == nil) {
			return a != nil
		}
		if a != nil && a.Score != b.Score {
			return a.Score > b.Score
		}
		return levelRank(rec.Locations[i].BestLevel) < levelRank(rec.Locations[j].BestLevel)
	})
	sort.SliceStable(rec.Providers, func(i, j int) bool {
		a, b := best(rec.Providers[i].BestGame, rec.Providers[i].BestStream), best(rec.Providers[j].BestGame, rec.Providers[j].BestStream)
		if (a == nil) != (b == nil) {
			return a != nil
		}
		if a != nil && a.Score != b.Score {
			return a.Score > b.Score
		}
		return rec.Providers[i].Provider < rec.Providers[j].Provider
	})
	return rec
}

// LegStats are the statistics of one leg.
type LegStats struct {
	Leg     int     `json:"leg"`
	Source  *Source `json:"source"`
	All     Stats   `json:"all"`
	Peak    Stats   `json:"peak"`
	Offpeak Stats   `json:"offpeak"`
}

// Detail is the candidate detail page data (docs/05 section 3).
type Detail struct {
	Estimate Result     `json:"estimate"`
	Legs     []LegStats `json:"legs"`
	Series   Series     `json:"series"`
	Hourly   []Hour     `json:"hourly"`
	Window   Window     `json:"-"`
}

// MaxChartPoints bounds the chart series length.
const MaxChartPoints = 2100

// Detail builds the detail of one candidate; est is its entry from the
// plan evaluation (which carries the D-level outcome).
func (e *Engine) Detail(c store.Candidate, est Result) (*Detail, error) {
	d, err := e.own(c)
	if err != nil {
		return nil, err
	}
	det := &Detail{Estimate: est, Legs: []LegStats{}, Window: e.W}
	for leg, pts := range map[int][]Point{1: d.leg1, 2: d.leg2} {
		if len(pts) == 0 {
			continue
		}
		ls := LegStats{Leg: leg}
		for i := range d.sources {
			if d.sources[i].Leg == leg {
				s := d.sources[i]
				ls.Source = &s
			}
		}
		peak, off := e.W.split(pts)
		ls.All, ls.Peak, ls.Offpeak = computeStats(pts), computeStats(peak), computeStats(off)
		det.Legs = append(det.Legs, ls)
	}
	sort.Slice(det.Legs, func(i, j int) bool { return det.Legs[i].Leg < det.Legs[j].Leg })
	det.Series = downsample(e.W, d.e2e, d.leg1, d.leg2, MaxChartPoints)
	det.Hourly = e.W.hourly(d.e2e)
	return det, nil
}
