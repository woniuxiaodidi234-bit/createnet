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
func busy(ports ...int) func(int, bool) error {
	return func(p int, tcpOnly bool) error {
		for _, b := range ports {
			if b == p || (b == -p && !tcpOnly) {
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
	p, out := testPrompter("3\n2\n\n")
	l = line.Landing{Port: 443}
	if _, err := askLanding(p, &l, landingAsk{proto: true, port: true}, busy(443)); err != nil || l.Port != 8443 || !l.TCPOnly {
		t.Fatalf("busy 443: %+v %v", l, err)
	}
	if !strings.Contains(out.String(), "请输入 1 或 2") || !strings.Contains(out.String(), "建议用 8443") {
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
	p, _ = testPrompter("2\n\n")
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
		return func(p int) error { return f(p, false) }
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
