//go:build linux

package cli

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// testRelayExtras is a relay line to a landing with TUIC and Trojan.
func testRelayExtras(t *testing.T) relayLine {
	t.Helper()
	ep := testEndpoint(t, false)
	ep.Extras = []line.Extra{{Proto: line.ProtoTUIC, Port: 8443}, {Proto: line.ProtoTrojan, Port: 8447}}
	ep.XPass = "landing-pass-1"
	if err := ep.Validate(); err != nil {
		t.Fatal(err)
	}
	return relayLine{Port: 30000, Addr: "198.51.100.9", Name: "jp 经 hk", Landing: ep,
		ExtraPorts: map[string]int{line.ProtoTUIC: 30001, line.ProtoTrojan: 30002}}
}

func TestRelayPorts(t *testing.T) {
	r := testRelayExtras(t)
	var got []string
	for _, f := range r.forwardRules() {
		got = append(got, f.Target+"/"+f.Protocols())
	}
	if strings.Join(got, " ") != "198.51.100.7:443/TCP+UDP 198.51.100.7:8443/UDP 198.51.100.7:8447/TCP" {
		t.Fatalf("rules %v", got)
	}
	if e := r.endpoint(); len(e.Extras) != 2 || e.Extras[1].Port != 30002 || e.Validate() != nil {
		t.Fatalf("endpoint %+v", e)
	}

	// TCP only drops TUIC and Hysteria2; a protocol not passed on is not listed.
	r.TCPOnly = true
	delete(r.ExtraPorts, line.ProtoTrojan)
	if ls := r.listeners(); len(ls) != 1 || ls[0].UDP {
		t.Fatalf("tcp only %+v", ls)
	}

	// Tunnel and iptables lines have no forwarding rules.
	r = testRelayExtras(t)
	r.Mode = line.ModeQUIC
	if len(r.forwardRules()) != 0 {
		t.Fatal("tunnel line has forward rules")
	}
	tn := r.tunnel()
	if tn.Mode != line.ModeQUIC || len(tn.Ports) != 3 || tn.Ports[1] != (line.TunnelPort{Listen: 30001, Target: 8443, UDP: true}) {
		t.Fatalf("tunnel %+v", tn)
	}
	if _, err := line.RelayTunnelConfig("::", []line.Tunnel{tn}); err != nil {
		t.Fatal(err)
	}

	// A port of the line is refused for another of its protocols on the
	// same network only.
	if relayConflict(&r, line.ProtoTrojan, 30000) == nil || relayConflict(&r, line.ProtoTUIC, 30002) != nil {
		t.Fatal("relayConflict")
	}
	if p := suggestRelayPort(&r, line.ProtoTrojan, busy()); p != 8447 {
		t.Fatalf("suggest %d", p)
	}
	if p := suggestRelayPort(&r, line.ProtoTrojan, busy(8447)); p < 20000 || p >= 50000 {
		t.Fatalf("suggest random %d", p)
	}
}

func TestNATRules(t *testing.T) {
	r := testRelayExtras(t)
	r.Mode = line.ModeIPTables
	other := testRelayExtras(t)
	other.Port = 31000 // forward mode: not in iptables
	rules := natRules(context.Background(), []relayLine{r, other}, map[string]netip.Addr{})
	if len(rules) != 4 || rules[0] != (natRule{Proto: "tcp", Port: 30000, IP: netip.MustParseAddr("198.51.100.7"), Target: 443}) || rules[2].Proto != "udp" || rules[2].Port != 30001 {
		t.Fatalf("rules %+v", rules)
	}
	s := natScript(rules)
	for _, want := range []string{
		"*nat\n:NETTEST-PRE - [0:0]\n:NETTEST-POST - [0:0]\n",
		"-A NETTEST-PRE -p tcp -m addrtype --dst-type LOCAL --dport 30000 -j DNAT --to-destination 198.51.100.7:443\n",
		"-A NETTEST-POST -p udp -d 198.51.100.7 --dport 8443 -m conntrack --ctstate DNAT -j MASQUERADE\n",
		"*filter\n:NETTEST-FWD - [0:0]\n",
		"-A NETTEST-FWD -p tcp -s 198.51.100.7 --sport 8447 -m conntrack --ctstate DNAT -j ACCEPT\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Count(s, "COMMIT\n") != 2 {
		t.Error(s)
	}

	// A landing domain that does not resolve keeps its last address.
	r.Landing.Host = "landing.invalid"
	cache := map[string]netip.Addr{"landing.invalid": netip.MustParseAddr("203.0.113.9")}
	if rules := natRules(context.Background(), []relayLine{r}, cache); len(rules) != 4 || rules[0].IP != cache["landing.invalid"] {
		t.Fatalf("cached %+v", rules)
	}
	if rules := natRules(context.Background(), []relayLine{r}, map[string]netip.Addr{}); len(rules) != 0 {
		t.Fatalf("unresolved %+v", rules)
	}
	if natUsable("2001:db8::1") == nil {
		t.Error("IPv6 landing accepted")
	}
}
