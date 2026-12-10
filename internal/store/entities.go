package store

import (
	"database/sql"
	"errors"
	"strings"
)

// Probe is a registered probe.
type Probe struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Role        string `json:"role"`
	Token       string `json:"-"`
	ListenPort  int    `json:"listen_port"`
	PublicHost  string `json:"public_host"`
	PublicPort  int    `json:"public_port"`
	Note        string `json:"note"`
	CreatedAt   int64  `json:"created_at"`
	LastSeen    int64  `json:"last_seen"`
	RemoteIP    string `json:"remote_ip"`
	Version     string `json:"version"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	Hostname    string `json:"hostname"`
	ClockSkewMs int64  `json:"clock_skew_ms"`
	Caps        string `json:"caps"`
}

// EffectiveHost is the address other probes use to reach this probe.
func (p *Probe) EffectiveHost() string {
	if p.PublicHost != "" {
		return p.PublicHost
	}
	return p.RemoteIP
}

// EffectivePort is the public port other probes use.
func (p *Probe) EffectivePort() int {
	if p.PublicPort > 0 {
		return p.PublicPort
	}
	return p.ListenPort
}

const probeCols = `id, name, role, token, listen_port, public_host, public_port, note, created_at, last_seen, remote_ip, version, os, arch, hostname, clock_skew_ms, caps`

func scanProbe(r interface{ Scan(...any) error }) (Probe, error) {
	var p Probe
	err := r.Scan(&p.ID, &p.Name, &p.Role, &p.Token, &p.ListenPort, &p.PublicHost, &p.PublicPort, &p.Note, &p.CreatedAt, &p.LastSeen, &p.RemoteIP, &p.Version, &p.OS, &p.Arch, &p.Hostname, &p.ClockSkewMs, &p.Caps)
	return p, err
}

// Probes lists all probes.
func (s *Store) Probes() ([]Probe, error) {
	rows, err := s.DB.Query(`SELECT ` + probeCols + ` FROM probes ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Probe
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Probe returns one probe.
func (s *Store) Probe(id int64) (Probe, error) {
	p, err := scanProbe(s.DB.QueryRow(`SELECT `+probeCols+` FROM probes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ProbeByToken finds a probe by its token.
func (s *Store) ProbeByToken(token string) (Probe, error) {
	p, err := scanProbe(s.DB.QueryRow(`SELECT `+probeCols+` FROM probes WHERE token = ?`, token))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// CreateProbe inserts a probe.
func (s *Store) CreateProbe(p *Probe) error {
	p.CreatedAt = now()
	if p.Caps == "" {
		p.Caps = "{}"
	}
	res, err := s.DB.Exec(`INSERT INTO probes(name, role, token, listen_port, public_host, public_port, note, created_at, caps) VALUES(?,?,?,?,?,?,?,?,?)`,
		p.Name, p.Role, p.Token, p.ListenPort, p.PublicHost, p.PublicPort, p.Note, p.CreatedAt, p.Caps)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	return err
}

// UpdateProbeConfig updates the user-editable fields.
func (s *Store) UpdateProbeConfig(p *Probe) error {
	res, err := s.DB.Exec(`UPDATE probes SET name=?, role=?, listen_port=?, public_host=?, public_port=?, note=? WHERE id=?`,
		p.Name, p.Role, p.ListenPort, p.PublicHost, p.PublicPort, p.Note, p.ID)
	return checkAffected(res, err)
}

// UpdateProbeToken replaces a probe's token.
func (s *Store) UpdateProbeToken(id int64, token string) error {
	res, err := s.DB.Exec(`UPDATE probes SET token=? WHERE id=?`, token, id)
	return checkAffected(res, err)
}

// UpdateProbeHello records what a probe reported in hello.
func (s *Store) UpdateProbeHello(p *Probe) error {
	_, err := s.DB.Exec(`UPDATE probes SET last_seen=?, remote_ip=?, version=?, os=?, arch=?, hostname=?, clock_skew_ms=?, caps=?, listen_port=? WHERE id=?`,
		p.LastSeen, p.RemoteIP, p.Version, p.OS, p.Arch, p.Hostname, p.ClockSkewMs, p.Caps, p.ListenPort, p.ID)
	return err
}

// TouchProbe updates last_seen and the remote IP.
func (s *Store) TouchProbe(id int64, ts int64, remoteIP string) error {
	_, err := s.DB.Exec(`UPDATE probes SET last_seen=?, remote_ip=? WHERE id=?`, ts, remoteIP, id)
	return err
}

// DeleteProbe removes a probe and its data.
func (s *Store) DeleteProbe(id int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM rounds WHERE probe_id = ?`,
		`DELETE FROM traces WHERE probe_id = ?`,
		`DELETE FROM jobs WHERE probe_id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`DELETE FROM probes WHERE id = ?`, id)
	if err := checkAffected(res, err); err != nil {
		return err
	}
	return tx.Commit()
}

// Provider is a relay seller.
type Provider struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Website   string `json:"website"`
	Note      string `json:"note"`
	CreatedAt int64  `json:"created_at"`
}

// Providers lists providers.
func (s *Store) Providers() ([]Provider, error) {
	rows, err := s.DB.Query(`SELECT id, name, website, note, created_at FROM providers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Provider
	for rows.Next() {
		var p Provider
		if err := rows.Scan(&p.ID, &p.Name, &p.Website, &p.Note, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Provider returns one provider.
func (s *Store) Provider(id int64) (Provider, error) {
	var p Provider
	err := s.DB.QueryRow(`SELECT id, name, website, note, created_at FROM providers WHERE id = ?`, id).Scan(&p.ID, &p.Name, &p.Website, &p.Note, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// CreateProvider inserts a provider.
func (s *Store) CreateProvider(p *Provider) error {
	p.CreatedAt = now()
	res, err := s.DB.Exec(`INSERT INTO providers(name, website, note, created_at) VALUES(?,?,?,?)`, p.Name, p.Website, p.Note, p.CreatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return errors.New("供应商名称已存在")
		}
		return err
	}
	p.ID, err = res.LastInsertId()
	return err
}

// UpdateProvider updates a provider.
func (s *Store) UpdateProvider(p *Provider) error {
	res, err := s.DB.Exec(`UPDATE providers SET name=?, website=?, note=? WHERE id=?`, p.Name, p.Website, p.Note, p.ID)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errors.New("供应商名称已存在")
	}
	return checkAffected(res, err)
}

// DeleteProvider removes a provider (its candidates keep existing).
func (s *Store) DeleteProvider(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM providers WHERE id=?`, id)
	return checkAffected(res, err)
}

// ProviderIDByName returns the provider with that name, creating it when
// missing. An empty name yields 0 (no provider).
func (s *Store) ProviderIDByName(name string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, nil
	}
	var id int64
	err := s.DB.QueryRow(`SELECT id FROM providers WHERE name = ?`, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	p := Provider{Name: name}
	if err := s.CreateProvider(&p); err != nil {
		return 0, err
	}
	return p.ID, nil
}

// Candidate is a relay option.
type Candidate struct {
	ID               int64    `json:"id"`
	ProviderID       *int64   `json:"provider_id"`
	ProviderName     string   `json:"provider_name"`
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Location         string   `json:"location"`
	RouteType        string   `json:"route_type"`
	Status           string   `json:"status"`
	Price            string   `json:"price"`
	Bandwidth        string   `json:"bandwidth"`
	UDP              string   `json:"udp"`
	PrivateLatencyMs float64  `json:"private_latency_ms"`
	RelayProbeID     *int64   `json:"relay_probe_id"`
	ForwardHost      string   `json:"forward_host"`
	ForwardPort      int      `json:"forward_port"`
	RefundDeadline   string   `json:"refund_deadline"`
	Note             string   `json:"note"`
	CreatedAt        int64    `json:"created_at"`
	Targets          []Target `json:"targets"`
}

const candCols = `c.id, c.provider_id, COALESCE(p.name, ''), c.name, c.type, c.location, c.route_type, c.status, c.price, c.bandwidth, c.udp, c.private_latency_ms, c.relay_probe_id, c.forward_host, c.forward_port, c.refund_deadline, c.note, c.created_at`

func scanCandidate(r interface{ Scan(...any) error }) (Candidate, error) {
	var c Candidate
	var pid, rid sql.NullInt64
	err := r.Scan(&c.ID, &pid, &c.ProviderName, &c.Name, &c.Type, &c.Location, &c.RouteType, &c.Status, &c.Price, &c.Bandwidth, &c.UDP, &c.PrivateLatencyMs, &rid, &c.ForwardHost, &c.ForwardPort, &c.RefundDeadline, &c.Note, &c.CreatedAt)
	if pid.Valid {
		c.ProviderID = &pid.Int64
	}
	if rid.Valid {
		c.RelayProbeID = &rid.Int64
	}
	return c, err
}

// Candidates lists candidates with their targets.
func (s *Store) Candidates() ([]Candidate, error) {
	rows, err := s.DB.Query(`SELECT ` + candCols + ` FROM candidates c LEFT JOIN providers p ON p.id = c.provider_id ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	idx := map[int64]int{}
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		c.Targets = []Target{}
		idx[c.ID] = len(out)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	targets, err := s.targetsWhere(``)
	if err != nil {
		return nil, err
	}
	for _, t := range targets {
		if i, ok := idx[t.CandidateID]; ok {
			out[i].Targets = append(out[i].Targets, t)
		}
	}
	return out, nil
}

// Candidate returns one candidate with its targets.
func (s *Store) Candidate(id int64) (Candidate, error) {
	c, err := scanCandidate(s.DB.QueryRow(`SELECT `+candCols+` FROM candidates c LEFT JOIN providers p ON p.id = c.provider_id WHERE c.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	c.Targets, err = s.targetsWhere(`WHERE candidate_id = ?`, id)
	if c.Targets == nil {
		c.Targets = []Target{}
	}
	return c, err
}

func nullID(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

// CreateCandidate inserts a candidate (targets are ignored).
func (s *Store) CreateCandidate(c *Candidate) error {
	c.CreatedAt = now()
	res, err := s.DB.Exec(`INSERT INTO candidates(provider_id, name, type, location, route_type, status, price, bandwidth, udp, private_latency_ms, relay_probe_id, forward_host, forward_port, refund_deadline, note, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		nullID(c.ProviderID), c.Name, c.Type, c.Location, c.RouteType, c.Status, c.Price, c.Bandwidth, c.UDP, c.PrivateLatencyMs, nullID(c.RelayProbeID), c.ForwardHost, c.ForwardPort, c.RefundDeadline, c.Note, c.CreatedAt)
	if err != nil {
		return err
	}
	c.ID, err = res.LastInsertId()
	return err
}

// UpdateCandidate updates a candidate (targets are ignored).
func (s *Store) UpdateCandidate(c *Candidate) error {
	res, err := s.DB.Exec(`UPDATE candidates SET provider_id=?, name=?, type=?, location=?, route_type=?, status=?, price=?, bandwidth=?, udp=?, private_latency_ms=?, relay_probe_id=?, forward_host=?, forward_port=?, refund_deadline=?, note=? WHERE id=?`,
		nullID(c.ProviderID), c.Name, c.Type, c.Location, c.RouteType, c.Status, c.Price, c.Bandwidth, c.UDP, c.PrivateLatencyMs, nullID(c.RelayProbeID), c.ForwardHost, c.ForwardPort, c.RefundDeadline, c.Note, c.ID)
	return checkAffected(res, err)
}

// DeleteCandidate removes a candidate and its targets.
func (s *Store) DeleteCandidate(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM candidates WHERE id=?`, id)
	return checkAffected(res, err)
}

// Target is a measurable address of a candidate.
type Target struct {
	ID          int64  `json:"id"`
	CandidateID int64  `json:"candidate_id"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Method      string `json:"method"`
	Side        string `json:"side"`
	Evidence    string `json:"evidence"`
	IntervalMs  int    `json:"interval_ms"`
	Trace       bool   `json:"trace"`
	Enabled     bool   `json:"enabled"`
	Note        string `json:"note"`
	CreatedAt   int64  `json:"created_at"`
}

func (s *Store) targetsWhere(where string, args ...any) ([]Target, error) {
	rows, err := s.DB.Query(`SELECT id, candidate_id, host, port, method, side, evidence, interval_ms, trace, enabled, note, created_at FROM targets `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		var trace, enabled int
		if err := rows.Scan(&t.ID, &t.CandidateID, &t.Host, &t.Port, &t.Method, &t.Side, &t.Evidence, &t.IntervalMs, &trace, &enabled, &t.Note, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.Trace, t.Enabled = trace == 1, enabled == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// Target returns one target.
func (s *Store) Target(id int64) (Target, error) {
	ts, err := s.targetsWhere(`WHERE id = ?`, id)
	if err != nil {
		return Target{}, err
	}
	if len(ts) == 0 {
		return Target{}, ErrNotFound
	}
	return ts[0], nil
}

// CreateTarget inserts a target.
func (s *Store) CreateTarget(t *Target) error {
	t.CreatedAt = now()
	res, err := s.DB.Exec(`INSERT INTO targets(candidate_id, host, port, method, side, evidence, interval_ms, trace, enabled, note, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		t.CandidateID, t.Host, t.Port, t.Method, t.Side, t.Evidence, t.IntervalMs, boolInt(t.Trace), boolInt(t.Enabled), t.Note, t.CreatedAt)
	if err != nil {
		return err
	}
	t.ID, err = res.LastInsertId()
	return err
}

// UpdateTarget updates a target.
func (s *Store) UpdateTarget(t *Target) error {
	res, err := s.DB.Exec(`UPDATE targets SET host=?, port=?, method=?, side=?, evidence=?, interval_ms=?, trace=?, enabled=?, note=? WHERE id=?`,
		t.Host, t.Port, t.Method, t.Side, t.Evidence, t.IntervalMs, boolInt(t.Trace), boolInt(t.Enabled), t.Note, t.ID)
	return checkAffected(res, err)
}

// DeleteTarget removes a target.
func (s *Store) DeleteTarget(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM targets WHERE id=?`, id)
	return checkAffected(res, err)
}

// Plan pairs an origin probe with a landing probe.
type Plan struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	OriginProbeID  *int64 `json:"origin_probe_id"`
	LandingProbeID *int64 `json:"landing_probe_id"`
	TZ             string `json:"tz"`
	PeakStart      int    `json:"peak_start"`
	PeakEnd        int    `json:"peak_end"`
	Enabled        bool   `json:"enabled"`
	CreatedAt      int64  `json:"created_at"`
}

func scanPlan(r interface{ Scan(...any) error }) (Plan, error) {
	var p Plan
	var o, l sql.NullInt64
	var en int
	err := r.Scan(&p.ID, &p.Name, &o, &l, &p.TZ, &p.PeakStart, &p.PeakEnd, &en, &p.CreatedAt)
	if o.Valid {
		p.OriginProbeID = &o.Int64
	}
	if l.Valid {
		p.LandingProbeID = &l.Int64
	}
	p.Enabled = en == 1
	return p, err
}

const planCols = `id, name, origin_probe_id, landing_probe_id, tz, peak_start, peak_end, enabled, created_at`

// Plans lists plans.
func (s *Store) Plans() ([]Plan, error) {
	rows, err := s.DB.Query(`SELECT ` + planCols + ` FROM plans ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Plan returns one plan.
func (s *Store) Plan(id int64) (Plan, error) {
	p, err := scanPlan(s.DB.QueryRow(`SELECT `+planCols+` FROM plans WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// CreatePlan inserts a plan.
func (s *Store) CreatePlan(p *Plan) error {
	p.CreatedAt = now()
	res, err := s.DB.Exec(`INSERT INTO plans(name, origin_probe_id, landing_probe_id, tz, peak_start, peak_end, enabled, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		p.Name, nullID(p.OriginProbeID), nullID(p.LandingProbeID), p.TZ, p.PeakStart, p.PeakEnd, boolInt(p.Enabled), p.CreatedAt)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	return err
}

// UpdatePlan updates a plan.
func (s *Store) UpdatePlan(p *Plan) error {
	res, err := s.DB.Exec(`UPDATE plans SET name=?, origin_probe_id=?, landing_probe_id=?, tz=?, peak_start=?, peak_end=?, enabled=? WHERE id=?`,
		p.Name, nullID(p.OriginProbeID), nullID(p.LandingProbeID), p.TZ, p.PeakStart, p.PeakEnd, boolInt(p.Enabled), p.ID)
	return checkAffected(res, err)
}

// DeletePlan removes a plan.
func (s *Store) DeletePlan(id int64) error {
	res, err := s.DB.Exec(`DELETE FROM plans WHERE id=?`, id)
	return checkAffected(res, err)
}

func checkAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
