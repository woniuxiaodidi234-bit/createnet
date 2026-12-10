package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

type hookCall struct {
	Path, Title, Message, Kind, Time string
}

func hookServer(t *testing.T) (*httptest.Server, func() []hookCall) {
	var mu sync.Mutex
	var calls []hookCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("webhook body is not JSON: %v %s", err, b)
		}
		mu.Lock()
		calls = append(calls, hookCall{Path: r.URL.Path, Title: m["title"], Message: m["message"], Kind: m["kind"], Time: m["time"]})
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv, func() []hookCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]hookCall(nil), calls...)
	}
}

func TestAlerts(t *testing.T) {
	srv, calls := hookServer(t)
	th := startHub(t, t.TempDir())
	o, l, _, _ := th.setup()
	var c store.Candidate
	th.mustAdmin("POST", "/api/candidates", map[string]any{"name": `香港 "NAT" & 测试`, "type": "nat", "status": "active",
		"targets": []map[string]any{{"host": "1.1.1.1"}}}, &c)
	th.mustAdmin("PUT", "/api/settings", map[string]any{"alert": map[string]any{
		"enabled": true, "loss_pct": 2, "rtt_increase_pct": 50, "window_min": 5, "cooldown_min": 30,
		"webhook": map[string]any{"method": "POST", "url": srv.URL + "/hook/{{title}}",
			"headers": map[string]string{"Content-Type": "application/json"},
			"body":    `{"title":"{{title}}","message":"{{message}}","kind":"{{kind}}","time":"{{time}}"}`},
	}}, nil)

	key := proto.TargetKey(c.Targets[0].ID, "icmp")
	f := func(v float64) *float64 { return &v }
	seed := func(probe int64, from, to int64, p50 float64, recv int) {
		var rs []proto.Round
		for ts := from; ts < to; ts += 60 {
			rs = append(rs, proto.Round{Key: key, TS: ts, Sent: 30, Recv: recv, P50: f(p50), Min: f(p50), Avg: f(p50),
				P95: f(p50 + 1), Max: f(p50 + 2), Jitter: f(1)})
		}
		if err := th.Store().UpsertRounds(probe, rs); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 1, 20, 0, 30, 0, time.UTC)
	end := now.Unix() / 60 * 60
	seed(o, end-26*3600, end+3600, 20, 30)
	seed(l, end-26*3600, end+3600, 30, 30)
	ctx := context.Background()
	check := func(at time.Time) {
		t.Helper()
		if err := th.checkAlerts(ctx, at); err != nil {
			t.Fatal(err)
		}
	}

	check(now)
	if n := len(calls()); n != 0 {
		t.Fatalf("alerts on healthy data: %d", n)
	}
	// The first leg starts losing 10% of its packets.
	seed(o, end-10*60, end+3600, 20, 27)
	check(now)
	cs := calls()
	if len(cs) != 1 || cs[0].Kind != "alert" || !strings.Contains(cs[0].Title, "线路异常") ||
		!strings.Contains(cs[0].Message, "中转第一段（入口）异常") || !strings.Contains(cs[0].Message, "丢包") {
		t.Fatalf("first alert %+v", cs)
	}
	if cs[0].Path != "/hook/"+cs[0].Title || cs[0].Time != "2026-12-02 04:00:30" {
		t.Errorf("placeholders: path %q time %q", cs[0].Path, cs[0].Time)
	}
	// Cooldown: no repeat while it stays abnormal for less than 30 minutes.
	check(now.Add(time.Minute))
	check(now.Add(20 * time.Minute))
	if n := len(calls()); n != 1 {
		t.Fatalf("cooldown ignored: %d alerts", n)
	}
	check(now.Add(31 * time.Minute))
	cs = calls()
	if len(cs) != 2 || !strings.Contains(cs[1].Title, "仍然异常") {
		t.Fatalf("repeat after cooldown %+v", cs)
	}
	// Recovery sends one notice.
	seed(o, end+30*60, end+3600, 20, 30)
	check(now.Add(45 * time.Minute))
	check(now.Add(46 * time.Minute))
	cs = calls()
	if len(cs) != 3 || cs[2].Kind != "recovery" || !strings.Contains(cs[2].Title, "已恢复") {
		t.Fatalf("recovery %+v", cs)
	}

	var list struct {
		Alerts []store.AlertRec `json:"alerts"`
	}
	th.mustAdmin("GET", "/api/alerts?limit=10", nil, &list)
	if len(list.Alerts) != 3 || !list.Alerts[0].Sent || list.Alerts[0].Kind != "recovery" || *list.Alerts[2].CandidateID != c.ID {
		t.Errorf("alert records %+v", list.Alerts)
	}

	// Test alerts use the webhook from the request when given.
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	th.mustAdmin("POST", "/api/alerts/test", map[string]any{"webhook": map[string]any{
		"method": "POST", "url": srv.URL + "/test", "body": `{"kind":"{{kind}}","title":"{{title}}"}`}}, &res)
	if cs = calls(); !res.OK || cs[len(cs)-1].Kind != "test" || cs[len(cs)-1].Path != "/test" {
		t.Errorf("test alert %+v %+v", res, cs[len(cs)-1])
	}
	th.mustAdmin("POST", "/api/alerts/test", map[string]any{"webhook": map[string]any{"url": "http://127.0.0.1:1/x"}}, &res)
	if res.OK || res.Error == "" {
		t.Errorf("unreachable webhook reported %+v", res)
	}

	// Turning alerts off clears the state.
	th.mustAdmin("PUT", "/api/settings", map[string]any{}, nil)
	check(now.Add(time.Hour))
	if n := len(calls()); n != 4 {
		t.Errorf("alerts while disabled: %d", n)
	}
}

func TestWebhookEscaping(t *testing.T) {
	vals := map[string]string{"title": "a \"b\"\n<c> & d/e+f", "message": "x"}
	body := expand(`{"t":"{{title}}","m":"{{message}}"}`, vals, jsonEscape)
	var m map[string]string
	if err := json.Unmarshal([]byte(body), &m); err != nil || m["t"] != vals["title"] {
		t.Errorf("json escaping: %v %q", err, body)
	}
	u := expand("https://x/{{title}}?q={{title}}", vals, urlEscape)
	if strings.ContainsAny(u[len("https://x/"):], " \"\n<>&+") {
		t.Errorf("url escaping left raw characters: %s", u)
	}
	if got := fmt.Sprint(headerValue("a\r\nb")); got != "a  b" {
		t.Errorf("header value %q", got)
	}
}
