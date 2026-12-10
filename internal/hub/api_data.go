package hub

import (
	"context"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/ipinfo"
	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

const (
	ipinfoTTL      = 7 * 24 * time.Hour
	ipinfoRetry    = time.Hour
	maxSeriesRange = 31 * 24 * 3600
)

func (h *Hub) dataRoutes(mux *http.ServeMux) {
	a := func(pattern string, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, h.admin(handle(fn)))
	}
	a("GET /api/series", h.apiSeries)
	a("GET /api/traces", h.apiTraces)
	a("GET /api/ipinfo/{ip}", h.apiIPInfo)
}

// roundView is a stored minute with nulls instead of NaN.
type roundView struct {
	TS         int64    `json:"ts"`
	Sent       int      `json:"sent"`
	Recv       int      `json:"recv"`
	Min        *float64 `json:"min"`
	P50        *float64 `json:"p50"`
	Avg        *float64 `json:"avg"`
	P95        *float64 `json:"p95"`
	Max        *float64 `json:"max"`
	Jitter     *float64 `json:"jitter"`
	Burst      int      `json:"burst"`
	UpLost     *int     `json:"up_lost"`
	DownLost   *int     `json:"down_lost"`
	UpJitter   *float64 `json:"up_jitter"`
	DownJitter *float64 `json:"down_jitter"`
	Err        string   `json:"err"`
}

func intPtr(v int) *int {
	if v < 0 {
		return nil
	}
	return &v
}

func viewRound(r store.Round) roundView {
	return roundView{
		TS: r.TS, Sent: r.Sent, Recv: r.Recv,
		Min: measure.FloatPtr(r.Min), P50: measure.FloatPtr(r.P50), Avg: measure.FloatPtr(r.Avg),
		P95: measure.FloatPtr(r.P95), Max: measure.FloatPtr(r.Max), Jitter: measure.FloatPtr(r.Jitter),
		Burst: r.Burst, UpLost: intPtr(r.UpLost), DownLost: intPtr(r.DownLost),
		UpJitter: measure.FloatPtr(r.UpJitter), DownJitter: measure.FloatPtr(r.DownJitter), Err: r.Err,
	}
}

func (h *Hub) apiSeries(r *http.Request) (any, error) {
	q := r.URL.Query()
	probe, _ := strconv.ParseInt(q.Get("probe"), 10, 64)
	key := q.Get("key")
	if probe <= 0 || !proto.ValidKey(key) {
		return nil, badRequest("需要 probe 和有效的 key 参数")
	}
	now := time.Now().Unix()
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	if to <= 0 {
		to = now + 60
	}
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	if from <= 0 {
		from = to - 24*3600
	}
	if from >= to || to-from > maxSeriesRange {
		return nil, badRequest("时间范围无效（最长 31 天）")
	}
	rs, err := h.st.Rounds(probe, key, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]roundView, 0, len(rs))
	for _, r := range rs {
		out = append(out, viewRound(r))
	}
	return out, nil
}

// enrichTrace fills ASN, AS name and route labels from the cache and sets
// the path summary.
func (h *Hub) enrichTrace(t *store.TraceRec, s settings.Settings) {
	labels := make([]string, 0, len(t.Hops))
	for i := range t.Hops {
		hp := &t.Hops[i]
		if hp.IP == "" {
			continue
		}
		if info, ok, _ := h.st.GetIPInfo(hp.IP); ok {
			hp.ASN, hp.ASName = info.ASN, info.ASName
		}
		hp.Label = ipinfo.Label(hp.IP, hp.ASN, s.RouteRules, s.ASNLabels)
		labels = append(labels, hp.Label)
	}
	t.Summary = ipinfo.Summary(labels)
}

func (h *Hub) apiTraces(r *http.Request) (any, error) {
	q := r.URL.Query()
	probe, _ := strconv.ParseInt(q.Get("probe"), 10, 64)
	key := q.Get("key")
	if probe <= 0 || !proto.ValidKey(key) {
		return nil, badRequest("需要 probe 和有效的 key 参数")
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	ts, err := h.st.Traces(probe, key, limit)
	if err != nil {
		return nil, err
	}
	s := h.Settings()
	for i := range ts {
		h.enrichTrace(&ts[i], s)
	}
	if ts == nil {
		ts = []store.TraceRec{}
	}
	return ts, nil
}

func (h *Hub) apiIPInfo(r *http.Request) (any, error) {
	addr, err := netip.ParseAddr(r.PathValue("ip"))
	if err != nil {
		return nil, badRequest("IP 地址无效")
	}
	ip := addr.Unmap().String()
	s := h.Settings()
	info, ok, err := h.st.GetIPInfo(ip)
	if err != nil {
		return nil, err
	}
	if (!ok || time.Since(time.Unix(info.UpdatedAt, 0)) > ipinfoTTL) && s.IPInfoEnabled && ipinfo.Public(addr) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if in, err := h.ipc.Lookup(ctx, addr); err == nil {
			info = store.IPInfo{IP: ip, ASN: in.ASN, ASName: in.ASName, Prefix: in.Prefix, Country: in.Country, UpdatedAt: time.Now().Unix()}
			_ = h.st.PutIPInfo(info)
			ok = true
		}
	}
	return map[string]any{
		"ip": ip, "found": ok, "asn": info.ASN, "as_name": info.ASName, "prefix": info.Prefix,
		"country": info.Country, "public": ipinfo.Public(addr),
		"label": ipinfo.Label(ip, info.ASN, s.RouteRules, s.ASNLabels),
	}, nil
}

// lookupLater queues hop IPs for background ASN lookup.
func (h *Hub) lookupLater(ips []string) {
	if len(ips) == 0 || !h.Settings().IPInfoEnabled {
		return
	}
	for _, ip := range ips {
		select {
		case h.ipq <- ip:
		default:
			return // queue full: the next traceroute will queue them again
		}
	}
}

func (h *Hub) ipinfoLoop(ctx context.Context) {
	tried := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case s := <-h.ipq:
			addr, err := netip.ParseAddr(s)
			if err != nil || !ipinfo.Public(addr) || !h.Settings().IPInfoEnabled {
				continue
			}
			ip := addr.Unmap().String()
			if at, ok := tried[ip]; ok && time.Since(at) < ipinfoRetry {
				continue
			}
			tried[ip] = time.Now()
			if len(tried) > 50000 {
				clear(tried)
			}
			if info, ok, _ := h.st.GetIPInfo(ip); ok && time.Since(time.Unix(info.UpdatedAt, 0)) < ipinfoTTL {
				continue
			}
			lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			in, err := h.ipc.Lookup(lctx, addr)
			cancel()
			if err != nil {
				continue
			}
			_ = h.st.PutIPInfo(store.IPInfo{IP: ip, ASN: in.ASN, ASName: in.ASName, Prefix: in.Prefix, Country: in.Country, UpdatedAt: time.Now().Unix()})
			select { // be gentle with the public DNS service
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

// prune deletes data past the retention periods.
func (h *Hub) prune(now time.Time) {
	s := h.Settings()
	rb := now.Add(-time.Duration(s.RetentionDays) * 24 * time.Hour).Unix()
	tb := now.Add(-time.Duration(s.TraceRetentionDays) * 24 * time.Hour).Unix()
	if err := h.st.Prune(rb, tb); err != nil {
		h.logf("清理过期数据失败: %v", err)
	}
}

func (h *Hub) pruneLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	h.prune(time.Now())
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			h.prune(now)
		}
	}
}
