package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
)

func nf(p *float64) any {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return nil
	}
	return *p
}

func ni(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// UpsertRounds stores minute statistics reported by a probe.
func (s *Store) UpsertRounds(probeID int64, rounds []proto.Round) error {
	if len(rounds) == 0 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO rounds(probe_id, task_key, ts, sent, recv, rtt_min, rtt_p50, rtt_avg, rtt_p95, rtt_max, jitter, burst, up_lost, down_lost, up_jitter, down_jitter, err)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(probe_id, task_key, ts) DO UPDATE SET sent=excluded.sent, recv=excluded.recv, rtt_min=excluded.rtt_min, rtt_p50=excluded.rtt_p50,
		rtt_avg=excluded.rtt_avg, rtt_p95=excluded.rtt_p95, rtt_max=excluded.rtt_max, jitter=excluded.jitter, burst=excluded.burst,
		up_lost=excluded.up_lost, down_lost=excluded.down_lost, up_jitter=excluded.up_jitter, down_jitter=excluded.down_jitter, err=excluded.err`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rounds {
		if _, err := stmt.Exec(probeID, r.Key, r.TS, r.Sent, r.Recv, nf(r.Min), nf(r.P50), nf(r.Avg), nf(r.P95), nf(r.Max), nf(r.Jitter), r.Burst,
			ni(r.UpLost), ni(r.DownLost), nf(r.UpJitter), nf(r.DownJitter), r.Err); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Round is a stored minute; missing values are NaN (or -1 for counts).
type Round struct {
	TS         int64   `json:"ts"`
	Sent       int     `json:"sent"`
	Recv       int     `json:"recv"`
	Min        float64 `json:"-"`
	P50        float64 `json:"-"`
	Avg        float64 `json:"-"`
	P95        float64 `json:"-"`
	Max        float64 `json:"-"`
	Jitter     float64 `json:"-"`
	Burst      int     `json:"burst"`
	UpLost     int     `json:"up_lost"`
	DownLost   int     `json:"down_lost"`
	UpJitter   float64 `json:"-"`
	DownJitter float64 `json:"-"`
	Err        string  `json:"err"`
}

func fv(n sql.NullFloat64) float64 {
	if n.Valid {
		return n.Float64
	}
	return math.NaN()
}

func iv(n sql.NullInt64) int {
	if n.Valid {
		return int(n.Int64)
	}
	return -1
}

// Rounds returns the minutes of one series in [from, to), ordered by time.
func (s *Store) Rounds(probeID int64, key string, from, to int64) ([]Round, error) {
	rows, err := s.DB.Query(`SELECT ts, sent, recv, rtt_min, rtt_p50, rtt_avg, rtt_p95, rtt_max, jitter, burst, up_lost, down_lost, up_jitter, down_jitter, err
		FROM rounds WHERE probe_id = ? AND task_key = ? AND ts >= ? AND ts < ? ORDER BY ts`, probeID, key, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Round
	for rows.Next() {
		var r Round
		var mn, p50, avg, p95, mx, jit, uj, dj sql.NullFloat64
		var ul, dl sql.NullInt64
		if err := rows.Scan(&r.TS, &r.Sent, &r.Recv, &mn, &p50, &avg, &p95, &mx, &jit, &r.Burst, &ul, &dl, &uj, &dj, &r.Err); err != nil {
			return nil, err
		}
		r.Min, r.P50, r.Avg, r.P95, r.Max, r.Jitter = fv(mn), fv(p50), fv(avg), fv(p95), fv(mx), fv(jit)
		r.UpJitter, r.DownJitter = fv(uj), fv(dj)
		r.UpLost, r.DownLost = iv(ul), iv(dl)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LastRound returns the most recent minute of a series.
func (s *Store) LastRound(probeID int64, key string) (*Round, error) {
	rs, err := s.lastRounds(probeID, key, 1)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

func (s *Store) lastRounds(probeID int64, key string, n int) ([]Round, error) {
	var maxTS sql.NullInt64
	if err := s.DB.QueryRow(`SELECT MAX(ts) FROM rounds WHERE probe_id = ? AND task_key = ?`, probeID, key).Scan(&maxTS); err != nil {
		return nil, err
	}
	if !maxTS.Valid {
		return nil, nil
	}
	return s.Rounds(probeID, key, maxTS.Int64-int64(n-1)*60, maxTS.Int64+1)
}

// TraceRec is a stored traceroute.
type TraceRec struct {
	ID      int64         `json:"id"`
	ProbeID int64         `json:"probe_id"`
	Key     string        `json:"key"`
	TS      int64         `json:"ts"`
	Dest    string        `json:"dest"`
	Reached bool          `json:"reached"`
	Hops    []measure.Hop `json:"hops"`
	Sig     string        `json:"sig"`
	Summary string        `json:"summary"`
	Changed bool          `json:"changed"`
	Err     string        `json:"err"`
}

// InsertTrace stores a traceroute and flags route changes.
func (s *Store) InsertTrace(probeID int64, t proto.Trace) (bool, error) {
	hops := t.Hops
	if hops == nil {
		hops = []measure.Hop{}
	}
	hj, _ := json.Marshal(hops)
	sig := ""
	changed := false
	if t.Err == "" && len(hops) > 0 {
		sig = measure.RouteSignature(hops)
		var prev string
		err := s.DB.QueryRow(`SELECT sig FROM traces WHERE probe_id = ? AND task_key = ? AND sig != '' ORDER BY ts DESC LIMIT 1`, probeID, t.Key).Scan(&prev)
		if err == nil && prev != sig {
			changed = true
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	_, err := s.DB.Exec(`INSERT INTO traces(probe_id, task_key, ts, dest, reached, hops, sig, changed, err) VALUES(?,?,?,?,?,?,?,?,?)`,
		probeID, t.Key, t.TS, t.Dest, boolInt(t.Reached), string(hj), sig, boolInt(changed), t.Err)
	return changed, err
}

// Traces returns recent traceroutes of a series, newest first.
func (s *Store) Traces(probeID int64, key string, limit int) ([]TraceRec, error) {
	if limit <= 0 || limit > 500 {
		limit = 20
	}
	rows, err := s.DB.Query(`SELECT id, probe_id, task_key, ts, dest, reached, hops, sig, summary, changed, err FROM traces WHERE probe_id = ? AND task_key = ? ORDER BY ts DESC LIMIT ?`, probeID, key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TraceRec
	for rows.Next() {
		var t TraceRec
		var reached, changed int
		var hj string
		if err := rows.Scan(&t.ID, &t.ProbeID, &t.Key, &t.TS, &t.Dest, &reached, &hj, &t.Sig, &t.Summary, &changed, &t.Err); err != nil {
			return nil, err
		}
		t.Reached, t.Changed = reached == 1, changed == 1
		_ = json.Unmarshal([]byte(hj), &t.Hops)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Job is an on-demand measurement.
type Job struct {
	ID          int64           `json:"id"`
	ProbeID     int64           `json:"probe_id"`
	Type        string          `json:"type"`
	Params      json.RawMessage `json:"params"`
	Status      string          `json:"status"`
	Result      json.RawMessage `json:"result"`
	Err         string          `json:"error"`
	CandidateID *int64          `json:"candidate_id"`
	PlanID      *int64          `json:"plan_id"`
	Batch       string          `json:"batch"`
	Seq         int             `json:"seq"`
	Label       string          `json:"label"`
	CreatedAt   int64           `json:"created_at"`
	StartedAt   int64           `json:"started_at"`
	FinishedAt  int64           `json:"finished_at"`
}

const jobCols = `id, probe_id, type, params, status, result, err, candidate_id, plan_id, batch, seq, label, created_at, started_at, finished_at`

func scanJob(r interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var params, result string
	var cid, pid sql.NullInt64
	err := r.Scan(&j.ID, &j.ProbeID, &j.Type, &params, &j.Status, &result, &j.Err, &cid, &pid, &j.Batch, &j.Seq, &j.Label, &j.CreatedAt, &j.StartedAt, &j.FinishedAt)
	j.Params = json.RawMessage(params)
	if result != "" {
		j.Result = json.RawMessage(result)
	} else {
		j.Result = json.RawMessage("null")
	}
	if cid.Valid {
		j.CandidateID = &cid.Int64
	}
	if pid.Valid {
		j.PlanID = &pid.Int64
	}
	return j, err
}

// CreateJob inserts a pending job.
func (s *Store) CreateJob(j *Job) error {
	j.CreatedAt = now()
	j.Status = "pending"
	res, err := s.DB.Exec(`INSERT INTO jobs(probe_id, type, params, status, candidate_id, plan_id, batch, seq, label, created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		j.ProbeID, j.Type, string(j.Params), j.Status, nullID(j.CandidateID), nullID(j.PlanID), j.Batch, j.Seq, j.Label, j.CreatedAt)
	if err != nil {
		return err
	}
	j.ID, err = res.LastInsertId()
	return err
}

// ClaimJobs marks the probe's runnable pending jobs as running and returns
// them. Jobs of a batch run strictly in seq order.
func (s *Store) ClaimJobs(probeID int64, ts int64) ([]Job, error) {
	rows, err := s.DB.Query(`SELECT `+jobCols+` FROM jobs j WHERE j.probe_id = ? AND j.status = 'pending'
		AND (j.batch = '' OR NOT EXISTS (SELECT 1 FROM jobs k WHERE k.batch = j.batch AND k.seq < j.seq AND k.status IN ('pending','running')))
		ORDER BY j.id`, probeID)
	if err != nil {
		return nil, err
	}
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, j)
	}
	rows.Close()
	for i := range out {
		if _, err := s.DB.Exec(`UPDATE jobs SET status='running', started_at=? WHERE id=? AND status='pending'`, ts, out[i].ID); err != nil {
			return nil, err
		}
		out[i].Status, out[i].StartedAt = "running", ts
	}
	return out, nil
}

// FinishJob stores a job result. It only updates jobs of that probe.
func (s *Store) FinishJob(id, probeID int64, ok bool, result json.RawMessage, errMsg string, ts int64) error {
	status := "done"
	if !ok {
		status = "failed"
	}
	if len(result) == 0 {
		result = json.RawMessage("")
	}
	res, err := s.DB.Exec(`UPDATE jobs SET status=?, result=?, err=?, finished_at=? WHERE id=? AND probe_id=? AND status IN ('running','pending')`,
		status, string(result), errMsg, ts, id, probeID)
	return checkAffected(res, err)
}

// FailJob marks a job failed regardless of the probe (timeouts, cancels).
func (s *Store) FailJob(id int64, errMsg string, ts int64) error {
	_, err := s.DB.Exec(`UPDATE jobs SET status='failed', err=?, finished_at=? WHERE id=? AND status IN ('running','pending')`, errMsg, ts, id)
	return err
}

// JobFilter selects jobs.
type JobFilter struct {
	CandidateID int64
	Batch       string
	Status      string
	Limit       int
}

// Jobs lists jobs, newest first.
func (s *Store) Jobs(f JobFilter) ([]Job, error) {
	q := `SELECT ` + jobCols + ` FROM jobs WHERE 1=1`
	var args []any
	if f.CandidateID > 0 {
		q += ` AND candidate_id = ?`
		args = append(args, f.CandidateID)
	}
	if f.Batch != "" {
		q += ` AND batch = ?`
		args = append(args, f.Batch)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// AlertRec is a stored alert or recovery notice.
type AlertRec struct {
	ID          int64  `json:"id"`
	TS          int64  `json:"ts"`
	PlanID      *int64 `json:"plan_id"`
	CandidateID *int64 `json:"candidate_id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Message     string `json:"message"`
	Sent        bool   `json:"sent"`
	Err         string `json:"error"`
}

// InsertAlert stores an alert.
func (s *Store) InsertAlert(a *AlertRec) error {
	res, err := s.DB.Exec(`INSERT INTO alerts(ts, plan_id, candidate_id, kind, title, message, sent, err) VALUES(?,?,?,?,?,?,?,?)`,
		a.TS, nullID(a.PlanID), nullID(a.CandidateID), a.Kind, a.Title, a.Message, boolInt(a.Sent), a.Err)
	if err != nil {
		return err
	}
	a.ID, err = res.LastInsertId()
	return err
}

// Alerts lists recent alerts.
func (s *Store) Alerts(limit int) ([]AlertRec, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.DB.Query(`SELECT id, ts, plan_id, candidate_id, kind, title, message, sent, err FROM alerts ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertRec
	for rows.Next() {
		var a AlertRec
		var pid, cid sql.NullInt64
		var sent int
		if err := rows.Scan(&a.ID, &a.TS, &pid, &cid, &a.Kind, &a.Title, &a.Message, &sent, &a.Err); err != nil {
			return nil, err
		}
		if pid.Valid {
			a.PlanID = &pid.Int64
		}
		if cid.Valid {
			a.CandidateID = &cid.Int64
		}
		a.Sent = sent == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// IPInfo is cached ASN data for an IP.
type IPInfo struct {
	IP        string `json:"ip"`
	ASN       int    `json:"asn"`
	ASName    string `json:"as_name"`
	Prefix    string `json:"prefix"`
	Country   string `json:"country"`
	UpdatedAt int64  `json:"updated_at"`
}

// GetIPInfo returns cached info (ok=false when absent).
func (s *Store) GetIPInfo(ip string) (IPInfo, bool, error) {
	var i IPInfo
	err := s.DB.QueryRow(`SELECT ip, asn, as_name, prefix, country, updated_at FROM ipinfo WHERE ip = ?`, ip).Scan(&i.IP, &i.ASN, &i.ASName, &i.Prefix, &i.Country, &i.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// PutIPInfo caches info.
func (s *Store) PutIPInfo(i IPInfo) error {
	_, err := s.DB.Exec(`INSERT INTO ipinfo(ip, asn, as_name, prefix, country, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(ip) DO UPDATE SET asn=excluded.asn, as_name=excluded.as_name, prefix=excluded.prefix, country=excluded.country, updated_at=excluded.updated_at`,
		i.IP, i.ASN, i.ASName, i.Prefix, i.Country, i.UpdatedAt)
	return err
}

// Prune deletes data older than the given timestamps.
func (s *Store) Prune(roundsBefore, tracesBefore int64) error {
	for _, q := range []struct {
		sql string
		ts  int64
	}{
		{`DELETE FROM rounds WHERE ts < ?`, roundsBefore},
		{`DELETE FROM traces WHERE ts < ?`, tracesBefore},
		{`DELETE FROM jobs WHERE created_at < ? AND status IN ('done','failed')`, roundsBefore},
		{`DELETE FROM alerts WHERE ts < ?`, roundsBefore},
	} {
		if _, err := s.DB.Exec(q.sql, q.ts); err != nil {
			return err
		}
	}
	return nil
}

// SeriesInfo returns the minutes and replies of a series in [from, to)
// and, when nothing came back, the latest error text.
func (s *Store) SeriesInfo(probeID int64, key string, from, to int64) (minutes, recv int, lastErr string, err error) {
	err = s.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(recv), 0) FROM rounds WHERE probe_id = ? AND task_key = ? AND ts >= ? AND ts < ?`,
		probeID, key, from, to).Scan(&minutes, &recv)
	if err != nil || minutes == 0 || recv > 0 {
		return
	}
	e := s.DB.QueryRow(`SELECT err FROM rounds WHERE probe_id = ? AND task_key = ? AND ts >= ? AND ts < ? AND err != '' ORDER BY ts DESC LIMIT 1`,
		probeID, key, from, to).Scan(&lastErr)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		err = e
	}
	return
}

// MinuteRow is the part of a stored minute the estimate engine needs.
type MinuteRow struct {
	TS     int64
	Sent   int
	Recv   int
	P50    float64 // NaN when unknown
	Jitter float64 // NaN when unknown
	Burst  int
}

// MinuteRows returns the minutes of a series in [from, to), ordered by time.
func (s *Store) MinuteRows(probeID int64, key string, from, to int64) ([]MinuteRow, error) {
	rows, err := s.DB.Query(`SELECT ts, sent, recv, rtt_p50, jitter, burst FROM rounds WHERE probe_id = ? AND task_key = ? AND ts >= ? AND ts < ? ORDER BY ts`,
		probeID, key, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MinuteRow
	for rows.Next() {
		var m MinuteRow
		var p50, jit sql.NullFloat64
		if err := rows.Scan(&m.TS, &m.Sent, &m.Recv, &p50, &jit, &m.Burst); err != nil {
			return nil, err
		}
		m.P50, m.Jitter = fv(p50), fv(jit)
		out = append(out, m)
	}
	return out, rows.Err()
}
