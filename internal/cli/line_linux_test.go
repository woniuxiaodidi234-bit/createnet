//go:build linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

func testEndpoint(t *testing.T, tcpOnly bool) line.Endpoint {
	t.Helper()
	l := line.Landing{Name: "jp", Addr: "198.51.100.7", Port: 443, SNI: line.DefaultSNI, Dest: line.DefaultSNI + ":443", TCPOnly: tcpOnly}
	if err := l.NewKeys(); err != nil {
		t.Fatal(err)
	}
	c, _, err := line.NewCertificate(l.SNI)
	if err != nil {
		t.Fatal(err)
	}
	if l.CertSHA256, err = line.CertSHA256(c); err != nil {
		t.Fatal(err)
	}
	return l.Endpoint()
}

func TestLineState(t *testing.T) {
	old := lineDir
	lineDir = filepath.Join(t.TempDir(), "line")
	t.Cleanup(func() { lineDir = old })

	st, err := loadLineState()
	if err != nil || st.Landing != nil || len(st.Relays) != 0 {
		t.Fatalf("missing state: %+v %v", st, err)
	}
	ep := testEndpoint(t, false)
	st.Relays = []relayLine{{Port: 20443, Addr: "198.51.100.9", Name: "jp 经 hk", Landing: ep}}
	if err := saveLineState(st); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(lineStatePath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file %v %v", fi, err)
	}
	if di, _ := os.Stat(lineDir); di.Mode().Perm() != 0o700 {
		t.Errorf("line directory mode %v", di.Mode())
	}
	got, err := loadLineState()
	if err != nil || len(got.Relays) != 1 || !got.Relays[0].Landing.Equal(ep) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if err := os.WriteFile(lineStatePath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLineState(); err == nil {
		t.Error("broken state accepted")
	}
}

func TestRelayLine(t *testing.T) {
	ep := testEndpoint(t, false)
	r := relayLine{Port: 20443, Addr: "198.51.100.9", Name: "jp 经 hk", Landing: ep}
	if e := r.endpoint(); e.Host != "198.51.100.9" || e.Port != 20443 || e.Name != "jp 经 hk" || e.UUID != ep.UUID {
		t.Errorf("endpoint %+v", e)
	}
	r.PublicPort = 30001 // NAT machine
	if e := r.endpoint(); e.Port != 30001 {
		t.Errorf("public port: %+v", e)
	}
	if rule := r.forwardRules()[0]; rule.Port != 20443 || rule.Target != "198.51.100.7:443" || !rule.TCP || !rule.UDP {
		t.Errorf("rule %+v", rule)
	}
	r.Landing = testEndpoint(t, true)
	if rule := r.forwardRules()[0]; !rule.TCP || rule.UDP {
		t.Errorf("TCP-only rule %+v", rule)
	}
	r.Landing.Host = "2001:db8::7"
	if r.target() != "[2001:db8::7]:443" {
		t.Errorf("target %s", r.target())
	}
}

func TestRelayTCPOnly(t *testing.T) {
	ep := testEndpoint(t, false)
	r := relayLine{Port: 20443, Addr: "198.51.100.9", Name: "jp 经 hk", Landing: ep, TCPOnly: true}
	if e := r.endpoint(); e.HasHY2() || e.CertSHA256 != "" || e.UUID != ep.UUID || e.Validate() != nil {
		t.Fatalf("TCP-only endpoint: %+v", e)
	}
	if rule := r.forwardRules()[0]; !rule.TCP || rule.UDP {
		t.Fatalf("TCP-only rule: %+v", rule)
	}
	st := lineState{Relays: []relayLine{r}}
	if w := st.wantedPorts(); len(w) != 1 || w[0].Proto != "tcp" {
		t.Fatalf("wanted %v", w)
	}
}

func TestWantedPorts(t *testing.T) {
	st := lineState{
		Landing: &line.Landing{Port: 443, Password: "landing-pass-1"},
		Relays: []relayLine{
			{Port: 20443, Landing: testEndpoint(t, false)},
			{Port: 20444, Landing: testEndpoint(t, true)},
		},
	}
	var got []string
	for _, w := range st.wantedPorts() {
		got = append(got, w.spec())
	}
	if strings.Join(got, " ") != "443/tcp 443/udp 20443/tcp 20443/udp 20444/tcp" {
		t.Errorf("wanted %v", got)
	}
	// A rule this tool opened for a port no longer used is closed (the
	// unknown tool here does nothing).
	st = lineState{Firewall: []fwRule{{Tool: "test", Port: 1, Proto: "tcp"}}}
	notes := syncFirewall(&st)
	if len(st.Firewall) != 0 || len(notes) == 0 || !strings.Contains(notes[0], "1/tcp") {
		t.Errorf("stale rule kept: %+v %v", st.Firewall, notes)
	}
}

func TestLineHelpers(t *testing.T) {
	// The launcher this command was started from is the one to print:
	// the hub's (with its pin), else a GitHub release's.
	rel := "https://github.com/o/r/releases/latest/download/line.sh"
	t.Setenv("NETTEST_HUB", "https://1.2.3.4:9480/")
	t.Setenv("NETTEST_PIN", "sha256//abc=")
	t.Setenv("NETTEST_LINE_URL", rel)
	if u, pin := launcher(); u != "https://1.2.3.4:9480/line.sh" || pin != "sha256//abc=" {
		t.Errorf("hub launcher %q %q", u, pin)
	}
	t.Setenv("NETTEST_HUB", "")
	if u, pin := launcher(); u != rel || pin != "" {
		t.Errorf("release launcher %q %q", u, pin)
	}
	t.Setenv("NETTEST_LINE_URL", "https://x/'; reboot")
	if u, _ := launcher(); strings.Contains(u, "reboot") {
		t.Errorf("unsafe launcher address used: %q", u)
	}
	if h := shortHostname(); h == "" || len(h) > 20 || strings.ContainsAny(h, ". ,") {
		t.Errorf("hostname %q", h)
	}
	if a, src, err := publicAddr(context.Background(), "relay.example.com"); err != nil || a != "relay.example.com" || src == "" {
		t.Errorf("given address: %q %q %v", a, src, err)
	}
	if _, _, err := publicAddr(context.Background(), "bad host"); err == nil {
		t.Error("bad --addr accepted")
	}
	if !isPublicHost("1.1.1.1") || isPublicHost("10.0.0.1") || !isPublicHost("relay.example.com") {
		t.Error("isPublicHost")
	}
}

func TestPlanTuning(t *testing.T) {
	const big = "16777216"
	all := map[string]string{"net.core.default_qdisc": "fq", "net.ipv4.tcp_congestion_control": "bbr", "net.core.rmem_max": big, "net.core.wmem_max": big}
	reader := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	same := func(a, b map[string]string) bool {
		if len(a) != len(b) {
			return false
		}
		for k, v := range a {
			if b[k] != v {
				return false
			}
		}
		return true
	}
	for _, c := range []struct {
		name    string
		running map[string]string
		bbrOK   bool
		keep    map[string]string // the file before
		set     int
		want    map[string]string // the file after
	}{
		{"fresh kernel", map[string]string{"net.core.default_qdisc": "fq_codel", "net.ipv4.tcp_congestion_control": "cubic", "net.core.rmem_max": "212992", "net.core.wmem_max": "212992"}, true, map[string]string{}, 4, all},
		// Already in effect but saved nowhere (set by hand, or by a line
		// that was uninstalled): kept for the next boot all the same.
		{"in effect, not saved", all, true, map[string]string{}, 0, all},
		{"no BBR", map[string]string{"net.ipv4.tcp_congestion_control": "cubic", "net.core.rmem_max": "212992", "net.core.wmem_max": big}, false, map[string]string{},
			1, map[string]string{"net.core.rmem_max": big, "net.core.wmem_max": big}},
		{"raised further by someone else", map[string]string{"net.core.default_qdisc": "fq", "net.ipv4.tcp_congestion_control": "bbr", "net.core.rmem_max": "33554432", "net.core.wmem_max": big}, true,
			map[string]string{"net.core.rmem_max": big}, 0, map[string]string{"net.core.default_qdisc": "fq", "net.ipv4.tcp_congestion_control": "bbr", "net.core.wmem_max": big}},
	} {
		keep := c.keep
		set := planTuning(reader(c.running), c.bbrOK, keep)
		if len(set) != c.set || !same(keep, c.want) {
			t.Errorf("%s: set %v, keep %v; want %d set, keep %v", c.name, set, keep, c.set, c.want)
		}
	}
}
