// Package hub implements the nettest hub: the HTTP API for probes and the
// web UI, task assignment, job orchestration, estimates, alerts and
// deployment helpers.
package hub

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/ipinfo"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// Options configures a hub.
type Options struct {
	DataDir    string
	Listen     string // default ":9480"
	TLSMode    string // "self" (default), "off" or "custom"
	TLSCert    string
	TLSKey     string
	TrustProxy bool   // use X-Forwarded-For / X-Real-IP as the client IP
	DistDir    string // probe packages, default DataDir/dist
	WebFS      fs.FS  // embedded web UI (optional)
	Logger     *log.Logger
	// PollWait overrides the long-poll wait (tests).
	PollWait time.Duration
	// Resolver overrides the DNS resolver of the ASN lookups (tests).
	Resolver ipinfo.TXTResolver
	// DeployBinDir is where SSH deploy puts the probe, default
	// /usr/local/bin (tests use a temporary directory).
	DeployBinDir string
}

// Hub is a running hub instance.
type Hub struct {
	opts       Options
	st         *store.Store
	logf       func(string, ...any)
	adminToken string
	meshKey    string
	pin        string
	cert       *tls.Certificate

	mu       sync.Mutex
	settings settings.Settings
	version  int64
	tasks    map[int64][]proto.Task
	changeCh chan struct{}

	// recomputeMu serializes recompute: overlapping runs could publish in
	// the opposite order of their reads and leave an older task list in
	// place (several probes saying hello at once after a restart).
	recomputeMu sync.Mutex
	// testHookRecompute runs between reading the configuration and
	// publishing the tasks (tests only).
	testHookRecompute func()

	est      *estCache
	ipc      *ipinfo.Client
	ipq      chan string
	webFiles http.Handler
	webTag   string
	alerts   *alertState
	deployMu sync.Mutex
}

// New opens the data directory and prepares the hub.
func New(opts Options) (*Hub, error) {
	if opts.DataDir == "" {
		return nil, errors.New("缺少数据目录")
	}
	if opts.Listen == "" {
		opts.Listen = ":9480"
	}
	if opts.TLSMode == "" {
		opts.TLSMode = "self"
	}
	if opts.DistDir == "" {
		opts.DistDir = filepath.Join(opts.DataDir, "dist")
	}
	if opts.Logger == nil {
		opts.Logger = log.New(os.Stderr, "[hub] ", log.LstdFlags)
	}
	if opts.DeployBinDir == "" {
		opts.DeployBinDir = "/usr/local/bin"
	}
	if opts.PollWait <= 0 {
		opts.PollWait = 25 * time.Second
	}
	if err := os.MkdirAll(opts.DataDir, 0o755); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(opts.DataDir, "nettest.db"))
	if err != nil {
		return nil, err
	}
	h := &Hub{opts: opts, st: st, logf: opts.Logger.Printf, changeCh: make(chan struct{}), version: time.Now().UnixMilli()}
	h.est = newEstCache()
	h.ipc = ipinfo.NewClient()
	if opts.Resolver != nil {
		h.ipc.R = opts.Resolver
	}
	h.ipq = make(chan string, 4096)
	h.alerts = newAlertState()
	if opts.WebFS != nil {
		h.webFiles = http.FileServerFS(opts.WebFS)
		h.webTag = strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	if err := h.initSecrets(); err != nil {
		st.Close()
		return nil, err
	}
	if err := h.initTLS(); err != nil {
		st.Close()
		return nil, err
	}
	raw, err := st.Meta("settings")
	if err != nil {
		st.Close()
		return nil, err
	}
	s, err := settings.Parse([]byte(raw))
	if err != nil {
		h.logf("设置项解析失败，使用默认值: %v", err)
	}
	h.settings = s
	if err := h.recompute(); err != nil {
		st.Close()
		return nil, err
	}
	return h, nil
}

// Close releases resources.
func (h *Hub) Close() error { return h.st.Close() }

// Store exposes the store (tests and tools).
func (h *Hub) Store() *store.Store { return h.st }

// AdminToken returns the admin token.
func (h *Hub) AdminToken() string { return h.adminToken }

// MeshKey returns the probe mesh key.
func (h *Hub) MeshKey() string { return h.meshKey }

// Pin returns the TLS public key pin ("" without TLS).
func (h *Hub) Pin() string { return h.pin }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Hub) initSecrets() error {
	tokPath := filepath.Join(h.opts.DataDir, "admin_token")
	b, err := os.ReadFile(tokPath)
	switch {
	case err == nil && len(strings.TrimSpace(string(b))) >= 16:
		h.adminToken = strings.TrimSpace(string(b))
	case err == nil || errors.Is(err, os.ErrNotExist):
		h.adminToken = randHex(24)
		if err := os.WriteFile(tokPath, []byte(h.adminToken+"\n"), 0o600); err != nil {
			return err
		}
		h.logf("已生成管理令牌（保存在 %s）: %s", tokPath, h.adminToken)
	default:
		return err
	}
	key, err := h.st.Meta("mesh_key")
	if err != nil {
		return err
	}
	if key == "" {
		key = randHex(16)
		if err := h.st.SetMeta("mesh_key", key); err != nil {
			return err
		}
	}
	h.meshKey = key
	return nil
}

// ResetAdminToken writes a new admin token into dataDir.
func ResetAdminToken(dataDir string) (string, error) {
	tok := randHex(24)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", err
	}
	return tok, os.WriteFile(filepath.Join(dataDir, "admin_token"), []byte(tok+"\n"), 0o600)
}

func (h *Hub) initTLS() error {
	var c tls.Certificate
	var err error
	switch h.opts.TLSMode {
	case "off":
		return nil
	case "self":
		c, err = loadOrCreateSelfSigned(filepath.Join(h.opts.DataDir, "tls"))
	case "custom":
		c, err = tls.LoadX509KeyPair(h.opts.TLSCert, h.opts.TLSKey)
	default:
		return fmt.Errorf("未知的 TLS 模式 %q（可选 self、off、custom）", h.opts.TLSMode)
	}
	if err != nil {
		return fmt.Errorf("加载证书失败: %w", err)
	}
	h.cert = &c
	if h.opts.TLSMode == "self" {
		h.pin, err = certPin(c)
	}
	return err
}

// Settings returns a copy of the current settings.
func (h *Hub) Settings() settings.Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings
}

// notify wakes every waiting long poll.
func (h *Hub) notify() {
	h.mu.Lock()
	close(h.changeCh)
	h.changeCh = make(chan struct{})
	h.mu.Unlock()
}

// recompute rebuilds all task lists and bumps the version when they change.
func (h *Hub) recompute() error {
	h.recomputeMu.Lock()
	defer h.recomputeMu.Unlock()
	probes, err := h.st.Probes()
	if err != nil {
		return err
	}
	plans, err := h.st.Plans()
	if err != nil {
		return err
	}
	cands, err := h.st.Candidates()
	if err != nil {
		return err
	}
	tasks := ComputeTasks(probes, plans, cands)
	if h.testHookRecompute != nil {
		h.testHookRecompute()
	}
	h.mu.Lock()
	changed := !reflect.DeepEqual(tasks, h.tasks)
	if changed {
		h.tasks = tasks
		h.version++
	}
	h.mu.Unlock()
	h.est.clear()
	if changed {
		h.notify()
	}
	return nil
}

// configChanged is called after every configuration write.
func (h *Hub) configChanged() {
	if err := h.recompute(); err != nil {
		h.logf("重新计算任务失败: %v", err)
	}
}

// Handler returns the HTTP handler.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	h.routes(mux)
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// Run serves HTTP(S) and the background loops until ctx is cancelled.
func (h *Hub) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", h.opts.Listen)
	if err != nil {
		return err
	}
	return h.Serve(ctx, ln)
}

// Serve is Run with a caller-provided listener.
func (h *Hub) Serve(ctx context.Context, ln net.Listener) error {
	bg, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{
		Handler:           h.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(discardTLSNoise{h.opts.Logger}, "", 0),
		// Request contexts end with ctx, so long polls return at once
		// on shutdown instead of holding it for up to PollWait.
		BaseContext: func(net.Listener) context.Context { return bg },
	}
	if h.cert != nil {
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*h.cert}, MinVersion: tls.VersionTLS12}
		ln = tls.NewListener(ln, srv.TLSConfig)
	}
	go h.backgroundLoops(bg)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	scheme := "http"
	if h.cert != nil {
		scheme = "https"
	}
	h.logf("汇总端已启动: %s://%s", scheme, ln.Addr())
	if h.pin != "" {
		h.logf("证书指纹: %s", h.pin)
	}
	avail := 0
	for _, f := range h.distFiles() {
		if f.Available {
			avail++
		}
	}
	h.logf("探针安装包目录: %s（%d/%d 个平台可用）", h.opts.DistDir, avail, len(ReleaseTargets))
	select {
	case <-ctx.Done():
		sctx, c2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer c2()
		if srv.Shutdown(sctx) != nil {
			_ = srv.Close()
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// discardTLSNoise drops the handshake errors browsers cause with a
// self-signed certificate; other server errors are logged.
type discardTLSNoise struct{ l *log.Logger }

func (d discardTLSNoise) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, "TLS handshake error") {
		return len(p), nil
	}
	d.l.Print(strings.TrimSpace(s))
	return len(p), nil
}

// ---- HTTP helpers ----

type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(format string, a ...any) error {
	return &apiError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

func notFound(what string) error { return &apiError{http.StatusNotFound, what + "不存在"} }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		writeJSON(w, ae.status, map[string]string{"error": ae.msg})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func readJSON(r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	if err := dec.Decode(v); err != nil {
		return badRequest("请求格式错误: %v", err)
	}
	return nil
}

// handle adapts a handler returning (value, error).
func handle(fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := fn(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func bearer(r *http.Request) string {
	a := r.Header.Get("Authorization")
	if len(a) > 7 && strings.EqualFold(a[:7], "bearer ") {
		return strings.TrimSpace(a[7:])
	}
	return ""
}

func (h *Hub) admin(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := bearer(r)
		if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(h.adminToken)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "需要登录（管理令牌无效）"})
			return
		}
		fn(w, r)
	}
}

// clientIP returns the caller's IP address.
func (h *Hub) clientIP(r *http.Request) string {
	if h.opts.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
		if xr := r.Header.Get("X-Real-IP"); xr != "" {
			return strings.TrimSpace(xr)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
