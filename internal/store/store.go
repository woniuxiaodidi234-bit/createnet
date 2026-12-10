// Package store persists the hub's state in SQLite (docs/04 section 1).
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("记录不存在")

// Store wraps the database handle.
type Store struct {
	DB *sql.DB
}

const schemaVersion = 1

var schemaV1 = []string{
	`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS probes (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		role TEXT NOT NULL,
		token TEXT NOT NULL UNIQUE,
		listen_port INTEGER NOT NULL DEFAULT 9481,
		public_host TEXT NOT NULL DEFAULT '',
		public_port INTEGER NOT NULL DEFAULT 0,
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		last_seen INTEGER NOT NULL DEFAULT 0,
		remote_ip TEXT NOT NULL DEFAULT '',
		version TEXT NOT NULL DEFAULT '',
		os TEXT NOT NULL DEFAULT '',
		arch TEXT NOT NULL DEFAULT '',
		hostname TEXT NOT NULL DEFAULT '',
		clock_skew_ms INTEGER NOT NULL DEFAULT 0,
		caps TEXT NOT NULL DEFAULT '{}'
	)`,
	`CREATE TABLE IF NOT EXISTS providers (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		website TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS candidates (
		id INTEGER PRIMARY KEY,
		provider_id INTEGER REFERENCES providers(id) ON DELETE SET NULL,
		name TEXT NOT NULL,
		type TEXT NOT NULL,
		location TEXT NOT NULL DEFAULT '',
		route_type TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'watching',
		price TEXT NOT NULL DEFAULT '',
		bandwidth TEXT NOT NULL DEFAULT '',
		udp TEXT NOT NULL DEFAULT '',
		private_latency_ms REAL NOT NULL DEFAULT 0,
		relay_probe_id INTEGER REFERENCES probes(id) ON DELETE SET NULL,
		forward_host TEXT NOT NULL DEFAULT '',
		forward_port INTEGER NOT NULL DEFAULT 0,
		refund_deadline TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS targets (
		id INTEGER PRIMARY KEY,
		candidate_id INTEGER NOT NULL REFERENCES candidates(id) ON DELETE CASCADE,
		host TEXT NOT NULL,
		port INTEGER NOT NULL DEFAULT 0,
		method TEXT NOT NULL,
		side TEXT NOT NULL DEFAULT 'both',
		evidence TEXT NOT NULL DEFAULT 'B',
		interval_ms INTEGER NOT NULL DEFAULT 0,
		trace INTEGER NOT NULL DEFAULT 0,
		enabled INTEGER NOT NULL DEFAULT 1,
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS targets_candidate ON targets(candidate_id)`,
	`CREATE TABLE IF NOT EXISTS plans (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		origin_probe_id INTEGER REFERENCES probes(id) ON DELETE SET NULL,
		landing_probe_id INTEGER REFERENCES probes(id) ON DELETE SET NULL,
		tz TEXT NOT NULL DEFAULT 'Asia/Shanghai',
		peak_start INTEGER NOT NULL DEFAULT 20,
		peak_end INTEGER NOT NULL DEFAULT 23,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS rounds (
		probe_id INTEGER NOT NULL, task_key TEXT NOT NULL, ts INTEGER NOT NULL,
		sent INTEGER NOT NULL, recv INTEGER NOT NULL,
		rtt_min REAL, rtt_p50 REAL, rtt_avg REAL, rtt_p95 REAL, rtt_max REAL,
		jitter REAL, burst INTEGER NOT NULL DEFAULT 0,
		up_lost INTEGER, down_lost INTEGER, up_jitter REAL, down_jitter REAL,
		err TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (probe_id, task_key, ts)
	) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS rounds_ts ON rounds(ts)`,
	`CREATE TABLE IF NOT EXISTS traces (
		id INTEGER PRIMARY KEY, probe_id INTEGER NOT NULL, task_key TEXT NOT NULL, ts INTEGER NOT NULL,
		dest TEXT NOT NULL, reached INTEGER NOT NULL, hops TEXT NOT NULL,
		sig TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '', changed INTEGER NOT NULL DEFAULT 0,
		err TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS traces_key ON traces(probe_id, task_key, ts)`,
	`CREATE TABLE IF NOT EXISTS jobs (
		id INTEGER PRIMARY KEY, probe_id INTEGER NOT NULL,
		type TEXT NOT NULL, params TEXT NOT NULL, status TEXT NOT NULL,
		result TEXT NOT NULL DEFAULT '', err TEXT NOT NULL DEFAULT '',
		candidate_id INTEGER, plan_id INTEGER,
		batch TEXT NOT NULL DEFAULT '', seq INTEGER NOT NULL DEFAULT 0, label TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL, started_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS jobs_probe ON jobs(probe_id, status)`,
	`CREATE INDEX IF NOT EXISTS jobs_batch ON jobs(batch, seq)`,
	`CREATE TABLE IF NOT EXISTS alerts (
		id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, plan_id INTEGER, candidate_id INTEGER,
		kind TEXT NOT NULL, title TEXT NOT NULL, message TEXT NOT NULL,
		sent INTEGER NOT NULL DEFAULT 0, err TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS ipinfo (
		ip TEXT PRIMARY KEY, asn INTEGER NOT NULL DEFAULT 0, as_name TEXT NOT NULL DEFAULT '',
		prefix TEXT NOT NULL DEFAULT '', country TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
	)`,
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	dsn := "file:" + path + "?" + q.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{DB: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.DB.Close() }

func (s *Store) migrate() error {
	if _, err := s.DB.Exec(schemaV1[0]); err != nil {
		return fmt.Errorf("初始化数据库失败: %w", err)
	}
	v, _ := s.Meta("schema_version")
	cur, _ := strconv.Atoi(v)
	if cur > schemaVersion {
		return fmt.Errorf("数据库版本 %d 比程序支持的 %d 新，请升级程序", cur, schemaVersion)
	}
	if cur < 1 {
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		for _, stmt := range schemaV1 {
			if _, err := tx.Exec(stmt); err != nil {
				tx.Rollback()
				return fmt.Errorf("建表失败: %w", err)
			}
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('schema_version', ?)`, strconv.Itoa(schemaVersion)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Meta returns a meta value ("" when missing).
func (s *Store) Meta(key string) (string, error) {
	var v string
	err := s.DB.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta stores a meta value.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.DB.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func now() int64 { return time.Now().Unix() }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
