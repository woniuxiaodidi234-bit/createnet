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
