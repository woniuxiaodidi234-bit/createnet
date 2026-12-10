package hub

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

func (h *Hub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version.Version})
	})
	h.probeRoutes(mux)
	h.adminRoutes(mux)
	h.jobRoutes(mux)
	h.dataRoutes(mux)
	h.estimateRoutes(mux)
	h.installRoutes(mux)
	h.lineRoutes(mux)
	h.alertRoutes(mux)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	})
	mux.HandleFunc("/", h.serveWeb)
}

func (h *Hub) backgroundLoops(ctx context.Context) {
	go h.jobTimeoutLoop(ctx)
	go h.ipinfoLoop(ctx)
	go h.pruneLoop(ctx)
	go h.alertLoop(ctx)
}

// serveWeb serves the embedded web UI.
func (h *Hub) serveWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.opts.WebFS == nil {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "nettest 汇总端运行中（这个版本没有内嵌 Web 界面）")
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", `"`+h.webTag+r.URL.Path+`"`)
	h.webFiles.ServeHTTP(w, r)
}

// estCache caches estimate results for a short time; configuration
// changes clear it.
type estCache struct {
	mu  sync.Mutex
	gen uint64
	m   map[string]estEntry
	// inflight deduplicates concurrent computations of the same key.
	inflight map[string]*estCall
}

type estEntry struct {
	at  time.Time
	val any
}

type estCall struct {
	done chan struct{}
	val  any
	err  error
}

const estTTL = 60 * time.Second

func newEstCache() *estCache {
	return &estCache{m: map[string]estEntry{}, inflight: map[string]*estCall{}}
}

func (c *estCache) clear() {
	c.mu.Lock()
	c.gen++
	clear(c.m)
	c.mu.Unlock()
}

// get returns the cached value of key or computes it.
func (c *estCache) get(key string, compute func() (any, error)) (any, error) {
	c.mu.Lock()
	if e, ok := c.m[key]; ok && time.Since(e.at) < estTTL {
		c.mu.Unlock()
		return e.val, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.val, call.err
	}
	call := &estCall{done: make(chan struct{})}
	c.inflight[key] = call
	gen := c.gen
	c.mu.Unlock()

	call.val, call.err = compute()
	close(call.done)

	c.mu.Lock()
	delete(c.inflight, key)
	if call.err == nil && gen == c.gen {
		c.m[key] = estEntry{at: time.Now(), val: call.val}
	}
	c.mu.Unlock()
	return call.val, call.err
}

func cacheKey(parts ...any) string {
	s := ""
	for _, p := range parts {
		switch v := p.(type) {
		case string:
			s += v + "|"
		case int:
			s += strconv.Itoa(v) + "|"
		case int64:
			s += strconv.FormatInt(v, 10) + "|"
		default:
			s += fmt.Sprint(v) + "|"
		}
	}
	return s
}
