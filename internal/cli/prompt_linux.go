//go:build linux

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// prompter asks the person at the terminal for line settings. line.sh
// runs the program with stdin from /dev/null (the script itself came in
// on the shell's stdin), so the questions go through /dev/tty.
type prompter struct {
	in  *bufio.Reader
	out io.Writer
}

// openTTY gives a prompter on the controlling terminal, or nil when there
// is none (cron, ssh without a terminal, CI): then nothing is asked.
// A variable so tests never touch the real terminal.
var openTTY = func() (*prompter, func()) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, func() {}
	}
	return &prompter{in: bufio.NewReader(f), out: f}, func() { f.Close() }
}

var errNoAnswer = errors.New("没有读到输入，已取消（不想回答问题可以加 -y，或者用参数给出设置）")

// ask shows q with its default and returns the answer, or def for Enter.
func (p *prompter) ask(q, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", q)
	}
	s, err := p.in.ReadString('\n')
	if err != nil && (err != io.EOF || s == "") {
		fmt.Fprintln(p.out)
		return "", errNoAnswer
	}
	if s = strings.TrimSpace(s); s == "" {
		return def, nil
	}
	return s, nil
}

// askPort asks until the answer is a port that check accepts.
func (p *prompter) askPort(q string, def int, check func(int) error) (int, error) {
	for {
		a, err := p.ask(q, strconv.Itoa(def))
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(a)
		if err != nil || n < 1 || n > 65535 {
			fmt.Fprintln(p.out, "  请输入 1–65535 之间的数字")
			continue
		}
		if err := check(n); err != nil {
			fmt.Fprintln(p.out, "  "+err.Error())
			continue
		}
		return n, nil
	}
}

// landingPorts are tried in order when the landing's port is taken: 443
// first (looks like any HTTPS site), then the other ports CDNs use for
// HTTPS so the line still looks ordinary.
var landingPorts = []int{443, 8443, 2053, 2083, 2087, 2096}

// freeLandingPort is the first of landingPorts that check accepts, or 0.
func freeLandingPort(check func(int) error) int {
	for _, p := range landingPorts {
		if check(p) == nil {
			return p
		}
	}
	return 0
}

// landingAsk says which landing settings to ask for: those not given as
// flags.
type landingAsk struct {
	proto, port, password bool
	hasPassword           bool // Enter keeps the current password
}

// askLanding asks for the protocols, the port and the password, in that
// order (the protocols decide whether the UDP port must be free too).
// check tells whether a port is free for the given protocols. It returns
// the password the person typed, or "" for "random" or "keep".
func askLanding(p *prompter, l *line.Landing, what landingAsk, check func(port int, tcpOnly bool) error) (string, error) {
	fmt.Fprintln(p.out, "设置落地：直接回车用方括号里的默认值（加 -y 不再询问）")
	if what.proto {
		fmt.Fprintln(p.out, "协议：")
		fmt.Fprintln(p.out, "  1) VLESS+REALITY（TCP）+ Hysteria2（UDP，同一个端口号）：推荐。游戏走 Hysteria2，UDP 被限速时还有 REALITY")
		fmt.Fprintln(p.out, "  2) 只开 VLESS+REALITY（TCP）：机房或运营商封 UDP 时用")
		def := "1"
		if l.TCPOnly {
			def = "2"
		}
		for {
			a, err := p.ask("选择协议", def)
			if err != nil {
				return "", err
			}
			if a == "1" || a == "2" {
				l.TCPOnly = a == "2"
				break
			}
			fmt.Fprintln(p.out, "  请输入 1 或 2")
		}
	}
	if what.port {
		chk := func(n int) error { return check(n, l.TCPOnly) }
		def := l.Port
		if err := chk(def); err != nil {
			if free := freeLandingPort(chk); free != 0 {
				fmt.Fprintf(p.out, "  %v；建议用 %d\n", err, free)
				def = free
			}
		}
		n, err := p.askPort("端口（TCP 和 UDP 同号；443 最像普通网站，被别的程序占用时可以用 8443、2053 等）", def, chk)
		if err != nil {
			return "", err
		}
		l.Port = n
	}
	if what.password {
		hint := "直接回车随机生成"
		if what.hasPassword {
			hint = "直接回车保留原来的"
		}
		for {
			a, err := p.ask("密码（8–128 位，英文字母、数字或 . _ ~ -；"+hint+"）", "")
			if err != nil {
				return "", err
			}
			if a == "" {
				return "", nil
			}
			if err := line.ValidatePassword(a); err != nil {
				fmt.Fprintln(p.out, "  "+err.Error())
				continue
			}
			return a, nil
		}
	}
	return "", nil
}
