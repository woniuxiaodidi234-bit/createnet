//go:build linux

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

func testPrompter(input string) (*prompter, *strings.Builder) {
	out := &strings.Builder{}
	return &prompter{in: bufio.NewReader(strings.NewReader(input)), out: out}, out
}

func TestPrompterAsk(t *testing.T) {
	p, out := testPrompter("\n  abc  \nlast")
	if a, err := p.ask("Q", "def"); err != nil || a != "def" {
		t.Fatalf("Enter: %q %v", a, err)
	}
	if a, err := p.ask("Q", "def"); err != nil || a != "abc" {
		t.Fatalf("answer: %q %v", a, err)
	}
	if a, err := p.ask("Q", ""); err != nil || a != "last" { // no newline before EOF
		t.Fatalf("last line: %q %v", a, err)
	}
	if _, err := p.ask("Q", "def"); !errors.Is(err, errNoAnswer) {
		t.Fatalf("EOF: %v", err)
	}
	if !strings.Contains(out.String(), "Q [def]: ") {
		t.Fatalf("output %q", out.String())
	}
}

// busy makes a port checker where the listed ports are taken; UDP-only
// entries (negative) are taken for UDP only.
func busy(ports ...int) netCheck {
	return func(p int, tcp, udp bool) error {
		for _, b := range ports {
			if (b == p && (tcp || udp)) || (b == -p && udp) {
				return fmt.Errorf("本机的 %d 端口已被占用", p)
			}
		}
		return nil
	}
}

func TestAskLanding(t *testing.T) {
	all := landingAsk{proto: true, port: true, password: true}

	// All defaults: both protocols, 443, random password.
	p, _ := testPrompter("\n\n\n")
	l := line.Landing{Port: 443}
	pw, err := askLanding(p, &l, all, busy())
	if err != nil || pw != "" || l.Port != 443 || l.TCPOnly {
		t.Fatalf("defaults: %+v %q %v", l, pw, err)
	}

	// 443 is taken (nginx): 8443 is offered and taken with Enter. Bad
	// answers are asked again.
	p, out := testPrompter("3\n0\n\n")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, port: true}, busy(443)); err != nil || l.Port != 8443 || !l.TCPOnly {
		t.Fatalf("busy 443: %+v %v", l, err)
	}
	if !strings.Contains(out.String(), "请输入 1–1 之间的编号") || !strings.Contains(out.String(), "建议用 8443") {
		t.Fatalf("output %q", out.String())
	}

	// A taken port, a bad number and a bad password are refused.
	p, out = testPrompter("443\n70000\n9000\nshort\n" + "my-Pass.word_1\n")
	l = line.Landing{Port: 443}
	pw, err = askLanding(p, &l, landingAsk{port: true, password: true, hasPassword: true}, busy(443))
	if err != nil || l.Port != 9000 || pw != "my-Pass.word_1" {
		t.Fatalf("answers: %+v %q %v", l, pw, err)
	}
	for _, want := range []string{"443 端口已被占用", "1–65535", "8–128 位", "直接回车保留原来的"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q: %q", want, out.String())
		}
	}

	// UDP 443 taken: fine for REALITY only, not for both.
	p, _ = testPrompter("0\n\n")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, port: true}, busy(-443)); err != nil || l.Port != 443 {
		t.Fatalf("UDP busy, TCP only: %+v %v", l, err)
	}
	p, _ = testPrompter("1\n\n")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, port: true}, busy(-443)); err != nil || l.Port != 8443 {
		t.Fatalf("UDP busy, both: %+v %v", l, err)
	}

	// Nothing asked when everything came as flags.
	p, out = testPrompter("")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{}, busy()); err != nil || strings.Contains(out.String(), "协议") {
		t.Fatalf("nothing to ask: %v %q", err, out.String())
	}

	// Input ends: the setup stops instead of looping.
	p, _ = testPrompter("abc\n")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, all, busy()); !errors.Is(err, errNoAnswer) {
		t.Fatalf("EOF: %v", err)
	}
}

func TestFreeLandingPort(t *testing.T) {
	chk := func(b ...int) func(int) error {
		f := busy(b...)
		return func(p int) error { return f(p, true, true) }
	}
	if p := freeLandingPort(chk()); p != 443 {
		t.Fatal(p)
	}
	if p := freeLandingPort(chk(443, 8443)); p != 2053 {
		t.Fatal(p)
	}
	if p := freeLandingPort(chk(landingPorts...)); p != 0 {
		t.Fatal(p)
	}
}

func TestAskLandingSiteAndName(t *testing.T) {
	p, out := testPrompter("not a host\nWWW.Apple.com.\nbad,name\n东京 落地\n")
	l := line.Landing{Port: 443, SNI: line.DefaultSNI, Dest: line.DefaultSNI + ":443", Name: "vm"}
	if _, err := askLanding(p, &l, landingAsk{sni: true, name: true}, busy()); err != nil {
		t.Fatal(err)
	}
	if l.SNI != "www.apple.com" || l.Dest != "www.apple.com:443" || l.Name != "东京 落地" {
		t.Fatalf("%+v", l)
	}
	if !strings.Contains(out.String(), "请输入网站域名") || !strings.Contains(out.String(), "逗号") {
		t.Fatalf("output %q", out.String())
	}

	// Enter keeps the site and its --dest.
	p, _ = testPrompter("\n\n")
	l = line.Landing{SNI: "www.apple.com", Dest: "203.0.113.9:443", Name: "vm"}
	if _, err := askLanding(p, &l, landingAsk{sni: true, name: true}, busy()); err != nil || l.Dest != "203.0.113.9:443" || l.Name != "vm" {
		t.Fatalf("Enter: %+v %v", l, err)
	}
}

func TestAskRelay(t *testing.T) {
	all := relayAsk{proto: true, port: true, addr: true, publicPort: true, name: true}

	// All defaults.
	p, out := testPrompter("\n\n\n\n\n")
	r := relayLine{Port: 34567, Addr: "198.51.100.7", Name: "jp 经 hk"}
	if err := askRelay(p, &r, all, busy()); err != nil {
		t.Fatal(err)
	}
	if r.TCPOnly || r.Port != 34567 || r.Addr != "198.51.100.7" || r.PublicPort != 0 || r.Name != "jp 经 hk" {
		t.Fatalf("defaults: %+v", r)
	}
	if !strings.Contains(out.String(), "密码在落地上设置") {
		t.Fatalf("output %q", out.String())
	}

	// A NAT machine: TCP only, a taken port refused, external address and port.
	p, out = testPrompter("2\n443\n20001\nnat.example.com\n41001\n港 NAT\n")
	r = relayLine{Port: 34567, Name: "x"}
	if err := askRelay(p, &r, all, busy(443)); err != nil {
		t.Fatal(err)
	}
	if !r.TCPOnly || r.Port != 20001 || r.Addr != "nat.example.com" || r.PublicPort != 41001 || r.Name != "港 NAT" {
		t.Fatalf("NAT: %+v", r)
	}
	if !strings.Contains(out.String(), "443 端口已被占用") {
		t.Fatalf("output %q", out.String())
	}

	// No address detected: Enter is not accepted.
	p, out = testPrompter("\n203.0.113.5\n")
	r = relayLine{Port: 34567, Name: "x"}
	if err := askRelay(p, &r, relayAsk{addr: true}, busy()); err != nil || r.Addr != "203.0.113.5" {
		t.Fatalf("addr: %+v %v", r, err)
	}
	if !strings.Contains(out.String(), "请输入 IP 地址（例如") {
		t.Fatalf("output %q", out.String())
	}
}

func TestAddr(t *testing.T) {
	for in, want := range map[string]string{
		" 203.0.113.5 ":      "203.0.113.5",
		"[2001:db8::1]":      "2001:db8::1",
		"HK.Example.COM.":    "hk.example.com",
		"ddns-1.example.net": "ddns-1.example.net",
	} {
		if got := normAddr(in); got != want || validAddr(in) != nil {
			t.Errorf("normAddr(%q) = %q, valid %v", in, got, validAddr(in))
		}
	}
	for _, bad := range []string{"", "a b.com", "http://x.com", "1.2.3.4:443", "fe80::1%eth0"} {
		if validAddr(bad) == nil {
			t.Errorf("validAddr(%q) accepted", bad)
		}
	}

	// The landing asks for its address: a domain (DDNS) or an IP.
	p, _ := testPrompter("not valid!\nHome.DDNS.example.\n")
	l := line.Landing{Addr: "203.0.113.5"}
	if _, err := askLanding(p, &l, landingAsk{addr: true}, busy()); err != nil || l.Addr != "home.ddns.example" {
		t.Fatalf("landing addr: %q %v", l.Addr, err)
	}
	p, _ = testPrompter("\n")
	if _, err := askLanding(p, &l, landingAsk{addr: true}, busy()); err != nil || l.Addr != "home.ddns.example" {
		t.Fatalf("Enter keeps: %q %v", l.Addr, err)
	}
}

func TestAskLandingExtras(t *testing.T) {
	// Pick TUIC and Trojan (bad answers asked again); TUIC's suggested port
	// skips the taken 444; Trojan's port is typed and must not clash.
	// One list: 1) Hysteria2, 2) TUIC ... 6) Trojan, 7) Socks5.
	p, out := testPrompter("9\n1 2 6\n" + "\n" + "\n" + "443\n8447\n")
	l := line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, extras: true, port: true, extraPorts: true}, busy(444)); err != nil {
		t.Fatal(err)
	}
	if l.TCPOnly || len(l.Extras) != 2 || l.Extras[0] != (line.Extra{Proto: line.ProtoTUIC, Port: 445}) || l.Extras[1] != (line.Extra{Proto: line.ProtoTrojan, Port: 8447}) {
		t.Fatalf("extras %+v", l.Extras)
	}
	for _, want := range []string{"请输入 1–7 之间的编号", "REALITY（TCP）总是开着", "443 端口已经给 VLESS+REALITY 用了"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q: %q", want, out.String())
		}
	}

	// TUIC (UDP) may share the number of a TCP-only listener; Enter keeps
	// the extras and their ports; 0 drops them all.
	p, _ = testPrompter("\n\n\n")
	l = line.Landing{Port: 443, TCPOnly: true, Extras: []line.Extra{{Proto: line.ProtoTUIC, Port: 443}}}
	if _, err := askLanding(p, &l, landingAsk{extras: true, port: true, extraPorts: true}, busy()); err != nil || len(l.Extras) != 1 || l.Extras[0].Port != 443 {
		t.Fatalf("keep: %+v %v", l.Extras, err)
	}
	p, _ = testPrompter("0\n")
	if _, err := askLanding(p, &l, landingAsk{extras: true}, busy()); err != nil || len(l.Extras) != 0 {
		t.Fatalf("none: %+v %v", l.Extras, err)
	}
}

func TestParseChoices(t *testing.T) {
	if got, err := parseChoices(" 3，1 3、2 ", 6); err != nil || fmt.Sprint(got) != "[3 1 2]" {
		t.Fatal(got, err)
	}
	if got, err := parseChoices("0", 6); err != nil || got != nil {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"7", "a", "0 1", "-1"} {
		if _, err := parseChoices(bad, 6); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAskRelayModeAndExtras(t *testing.T) {
	ep := testEndpoint(t, false)
	ep.Extras = []line.Extra{{Proto: line.ProtoTUIC, Port: 8443}, {Proto: line.ProtoTrojan, Port: 8447}}
	ep.XPass = "landing-pass-1"
	if err := ep.Validate(); err != nil {
		t.Fatal(err)
	}
	what := relayAsk{mode: true, proto: true, port: true, extras: true, extraPorts: true}

	// ws needs VMess+WS, which the landing lacks: asked again; tls is fine.
	// Only Trojan is passed on, on the landing's port number (free here).
	p, out := testPrompter("3\n5\n\n\n2\n\n")
	r := relayLine{Port: 30000, Landing: ep, ExtraPorts: map[string]int{line.ProtoTUIC: 0, line.ProtoTrojan: 0}}
	if err := askRelay(p, &r, what, busy()); err != nil {
		t.Fatal(err)
	}
	if r.Mode != line.ModeTLS || r.TCPOnly || r.Port != 30000 || len(r.ExtraPorts) != 1 || r.ExtraPorts[line.ProtoTrojan] != 8447 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(out.String(), "现在不能用") || !strings.Contains(out.String(), "要求落地开着 VMess") {
		t.Fatalf("output %q", out.String())
	}

	// TCP only: TUIC is not offered; the main port is refused for Trojan.
	p, out = testPrompter("\n2\n\n1\n30000\n30001\n")
	r = relayLine{Port: 30000, Name: "x", Addr: "198.51.100.9", Landing: ep, ExtraPorts: map[string]int{line.ProtoTUIC: 0, line.ProtoTrojan: 0}}
	if err := askRelay(p, &r, what, busy()); err != nil {
		t.Fatal(err)
	}
	if r.Mode != line.ModeForward || !r.TCPOnly || r.ExtraPorts[line.ProtoTrojan] != 30001 || len(r.ExtraPorts) != 1 {
		t.Fatalf("tcp only: %+v", r)
	}
	if strings.Contains(out.String(), ") TUIC") || !strings.Contains(out.String(), "30000 端口已经给 VLESS+REALITY 用了") {
		t.Fatalf("output %q", out.String())
	}
	if e := r.endpoint(); e.HasHY2() || len(e.Extras) != 1 || e.Extras[0].Port != 30001 || e.Validate() != nil {
		t.Fatalf("endpoint %+v %v", e, e.Validate())
	}
}

func TestAskLandingProtocolList(t *testing.T) {
	// Without Hysteria2, with SS: REALITY only plus SS; Enter keeps both.
	p, out := testPrompter("3\n")
	l := line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, extras: true}, busy()); err != nil || !l.TCPOnly || len(l.Extras) != 1 || l.Extras[0].Proto != line.ProtoSS {
		t.Fatalf("%+v %v", l, err)
	}
	if !strings.Contains(out.String(), "[1]: ") || !strings.Contains(out.String(), "0 = 只开 REALITY") {
		t.Fatalf("output %q", out.String())
	}
	p, out = testPrompter("\n")
	if _, err := askLanding(p, &l, landingAsk{proto: true, extras: true}, busy()); err != nil || !l.TCPOnly || len(l.Extras) != 1 || !strings.Contains(out.String(), "[3]: ") {
		t.Fatalf("keep: %+v %v %q", l, err, out.String())
	}
}
