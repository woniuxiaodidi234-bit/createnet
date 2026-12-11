//go:build linux

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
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

// askValid asks until valid accepts the answer.
func (p *prompter) askValid(q, def string, valid func(string) error) (string, error) {
	for {
		a, err := p.ask(q, def)
		if err != nil {
			return "", err
		}
		if err := valid(a); err != nil {
			fmt.Fprintln(p.out, "  "+err.Error())
			continue
		}
		return a, nil
	}
}

// askChoice asks for 1 or 2 and reports whether it was 2.
func (p *prompter) askChoice(q string, second bool) (bool, error) {
	def := "1"
	if second {
		def = "2"
	}
	a, err := p.askValid(q, def, func(a string) error {
		if a != "1" && a != "2" {
			return errors.New("请输入 1 或 2")
		}
		return nil
	})
	return a == "2", err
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
	proto, extras, port, extraPorts, password, addr, sni, name bool
	hasPassword                                                bool // Enter keeps the current password
}

// netCheck tells whether a port is free on the given networks.
type netCheck func(port int, tcp, udp bool) error

// parseChoices reads numbers 1..n separated by spaces or commas; "0"
// alone means none.
func parseChoices(s string, n int) ([]int, error) {
	s = strings.TrimSpace(s)
	if s == "0" {
		return nil, nil
	}
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '，' || r == '、' }) {
		k, err := strconv.Atoi(f)
		if err != nil || k < 1 || k > n {
			return nil, fmt.Errorf("请输入 1–%d 之间的编号，多个用空格或逗号分开；都不开输入 0", n)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// extraConflict says which other listener of the landing already uses the
// port on one of the networks of proto.
func extraConflict(l *line.Landing, proto string, port int) error {
	info, _ := line.ExtraInfoOf(proto)
	for _, o := range l.Endpoint().Listeners() {
		if o.Proto == proto || o.Port != port {
			continue
		}
		if (info.TCP && o.TCP) || (info.UDP && o.UDP) {
			return fmt.Errorf("%d 端口已经给 %s 用了", port, listenerTitle(o.Proto))
		}
	}
	return nil
}

func listenerTitle(proto string) string {
	if proto == "reality" {
		return "VLESS+REALITY"
	}
	info, _ := line.ExtraInfoOf(proto)
	return info.Title
}

// suggestExtraPort is the first port after from that is free and that
// no other listener of the landing uses (even on the other network: one
// number per protocol is easier to follow), or 0.
func suggestExtraPort(l *line.Landing, proto string, from int, check netCheck) int {
	info, _ := line.ExtraInfoOf(proto)
	used := func(p int) bool {
		return slices.ContainsFunc(l.Endpoint().Listeners(), func(o line.Listener) bool { return o.Proto != proto && o.Port == p })
	}
	for p := from; p <= 65535 && p < from+2000; p++ {
		if !used(p) && check(p, info.TCP, info.UDP) == nil {
			return p
		}
	}
	return 0
}

// keepExtras makes the extras list for protos, keeping the port and path
// of those the landing already has (a new one gets port 0: pick later).
func keepExtras(old []line.Extra, protos []string) []line.Extra {
	var out []line.Extra
	for _, proto := range protos {
		x := line.Extra{Proto: proto}
		for _, o := range old {
			if o.Proto == proto {
				x = o
			}
		}
		out = append(out, x)
	}
	return out
}

// askLanding asks for the protocols, the extra protocols, the ports, the
// password, the address, the site REALITY borrows and the name, in that
// order (the protocols decide which networks of a port must be free).
// check tells whether a port is free on given networks. It returns the
// password the person typed, or "" for "random" or "keep".
func askLanding(p *prompter, l *line.Landing, what landingAsk, check netCheck) (string, error) {
	fmt.Fprintln(p.out, "设置落地：直接回车用方括号里的默认值（加 -y 不再询问）")
	if what.proto || what.extras {
		// One list: Hysteria2 (on REALITY's port number) and the extra
		// protocols. REALITY itself is always on: the line is built on it.
		type choice struct {
			proto, text string
			on          bool
		}
		var cs []choice
		if what.proto {
			cs = append(cs, choice{"hysteria2", "Hysteria2（UDP，和 REALITY 同一个端口号）：推荐，适合游戏；UDP 被限速时还有 REALITY", !l.TCPOnly})
		}
		if what.extras {
			for _, info := range line.ExtraInfos {
				on := slices.ContainsFunc(l.Extras, func(x line.Extra) bool { return x.Proto == info.Proto })
				cs = append(cs, choice{info.Proto, info.Title + "：" + info.Desc, on})
			}
		}
		fmt.Fprintln(p.out, "协议：VLESS+REALITY（TCP）总是开着，它是线路的基础；下面的可以多选，每个协议在客户端里是一个节点，用哪个你自己选")
		var def []string
		for i, c := range cs {
			fmt.Fprintf(p.out, "  %d) %s\n", i+1, c.text)
			if c.on {
				def = append(def, strconv.Itoa(i+1))
			}
		}
		d := strings.Join(def, ",")
		if d == "" {
			d = "0"
		}
		var picked []int
		none := "0 = 列出的都不开"
		if what.proto {
			none = "0 = 只开 REALITY"
		}
		if _, err := p.askValid("输入编号，多个用空格或逗号分开（"+none+"）", d, func(a string) error {
			var err error
			picked, err = parseChoices(a, len(cs))
			return err
		}); err != nil {
			return "", err
		}
		var protos []string
		hy2 := false
		for _, k := range picked {
			if c := cs[k-1]; c.proto == "hysteria2" {
				hy2 = true
			} else {
				protos = append(protos, c.proto)
			}
		}
		if what.proto {
			l.TCPOnly = !hy2
		}
		if what.extras {
			l.Extras = keepExtras(l.Extras, protos)
		}
	}
	if what.port {
		chk := func(n int) error { return check(n, true, !l.TCPOnly) }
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
	if what.extraPorts {
		// Every extra protocol gets a port; new ones start after the main port.
		for i := range l.Extras {
			x := &l.Extras[i]
			info, _ := line.ExtraInfoOf(x.Proto)
			chk := func(n int) error {
				if err := extraConflict(l, x.Proto, n); err != nil {
					return err
				}
				return check(n, info.TCP, info.UDP)
			}
			def := x.Port
			if def == 0 || chk(def) != nil {
				def = suggestExtraPort(l, x.Proto, l.Port+1, check)
			}
			if def == 0 {
				def = 20000
			}
			n, err := p.askPort(info.Title+" 的端口", def, chk)
			if err != nil {
				return "", err
			}
			x.Port = n
		}
	}
	pw := ""
	if what.password {
		hint := "直接回车随机生成"
		if what.hasPassword {
			hint = "直接回车保留原来的"
		}
		var err error
		pw, err = p.askValid("密码（8–128 位，英文字母、数字或 . _ ~ -；"+hint+"）", "", func(a string) error {
			if a == "" {
				return nil
			}
			return line.ValidatePassword(a)
		})
		if err != nil {
			return "", err
		}
	}
	if what.addr {
		a, err := p.askValid("中转和客户端连接这台落地用的地址（IP 或域名；家宽动态 IP 可以填 DDNS 域名）", l.Addr, validAddr)
		if err != nil {
			return "", err
		}
		l.Addr = normAddr(a)
	}
	if what.sni {
		a, err := p.askValid("伪装的网站（REALITY 借它的 TLS 握手，要支持 TLS 1.3；不懂就直接回车）", l.SNI, func(a string) error {
			if !line.ValidHostname(normHost(a)) {
				return errors.New("请输入网站域名，例如 " + line.DefaultSNI)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if a = normHost(a); a != l.SNI {
			l.SNI, l.Dest = a, net.JoinHostPort(a, "443")
		}
	}
	if what.name {
		a, err := p.askValid("线路名称（显示在客户端里）", l.Name, line.ValidateName)
		if err != nil {
			return "", err
		}
		l.Name = a
	}
	return pw, nil
}

// normHost is a host name as typed, made canonical.
func normHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

// normAddr is an address as typed (IP or domain), made canonical:
// IPv6 without brackets, domains in lower case without the final dot.
func normAddr(a string) string {
	a = strings.TrimSpace(a)
	a = strings.TrimSuffix(strings.TrimPrefix(a, "["), "]")
	return strings.ToLower(strings.TrimSuffix(a, "."))
}

// validAddr accepts an IP address or a domain name.
func validAddr(a string) error {
	if !line.ValidHost(normAddr(a)) {
		return errors.New("请输入 IP 地址（例如 203.0.113.5）或域名（例如 hk.example.com）")
	}
	return nil
}

// relayAsk says which relay settings to ask for.
type relayAsk struct {
	mode, proto, port, extras, extraPorts, addr, publicPort, name bool
}

// askRelay asks how the relay passes traffic on, what it passes, its
// ports, the address and port clients use, and the name. check tells
// whether a port is free on given networks.
func askRelay(p *prompter, r *relayLine, what relayAsk, check netCheck) error {
	fmt.Fprintln(p.out, "设置中转：直接回车用方括号里的默认值（加 -y 不再询问）")
	fmt.Fprintln(p.out, "  中转不解密；密码在落地上设置，客户端用的就是落地的密码")
	if what.mode {
		fmt.Fprintln(p.out, "中转到落地怎么走：")
		def := 1
		for i, m := range line.Modes {
			note := ""
			if err := line.ModeUsable(m.Mode, r.Landing); err != nil {
				note = "（现在不能用：" + err.Error() + "）"
			}
			fmt.Fprintf(p.out, "  %d) %s：%s%s\n", i+1, m.Title, m.Desc, note)
			if m.Mode == r.mode() {
				def = i + 1
			}
		}
		a, err := p.askValid("选择", strconv.Itoa(def), func(a string) error {
			k, err := strconv.Atoi(a)
			if err != nil || k < 1 || k > len(line.Modes) {
				return fmt.Errorf("请输入 1–%d", len(line.Modes))
			}
			return line.ModeUsable(line.Modes[k-1].Mode, r.Landing)
		})
		if err != nil {
			return err
		}
		k, _ := strconv.Atoi(a)
		r.Mode = line.Modes[k-1].Mode
	}
	if what.proto {
		fmt.Fprintln(p.out, "转发哪些协议：")
		fmt.Fprintln(p.out, "  1) TCP 和 UDP：落地开的协议都能用，推荐")
		fmt.Fprintln(p.out, "  2) 只转发 TCP：没有 Hysteria2 和 TUIC，中转机房封 UDP 或 UDP 很差时用")
		tcpOnly, err := p.askChoice("选择", r.TCPOnly)
		if err != nil {
			return err
		}
		r.TCPOnly = tcpOnly
	}
	if what.port {
		main := r.ports()[0]
		n, err := p.askPort("本机监听的端口（VLESS+REALITY 和 Hysteria2 用，TCP 和 UDP 同号；国内服务器别用 80、443，会查备案）", r.Port, func(n int) error {
			if err := relayConflict(r, "reality", n); err != nil {
				return err
			}
			return check(n, main.TCP, main.UDP)
		})
		if err != nil {
			return err
		}
		r.Port = n
	}
	// The landing's extra protocols this relay can pass on.
	var can []line.ExtraInfo
	for _, x := range r.Landing.Extras {
		if info, _ := line.ExtraInfoOf(x.Proto); !info.Direct && (info.TCP || !r.TCPOnly) {
			can = append(can, info)
		}
	}
	if what.extras && len(can) > 0 {
		fmt.Fprintln(p.out, "落地还开着这些协议，中转也转发哪些（每个用本机的一个端口）：")
		var def []string
		for i, info := range can {
			fmt.Fprintf(p.out, "  %d) %s\n", i+1, info.Title)
			if _, ok := r.ExtraPorts[info.Proto]; ok {
				def = append(def, strconv.Itoa(i+1))
			}
		}
		d := strings.Join(def, ",")
		if d == "" {
			d = "0"
		}
		var picked []int
		if _, err := p.askValid("输入编号，多个用空格或逗号分开（0 = 都不转发）", d, func(a string) error {
			var err error
			picked, err = parseChoices(a, len(can))
			return err
		}); err != nil {
			return err
		}
		ports := map[string]int{}
		for _, k := range picked {
			ports[can[k-1].Proto] = r.ExtraPorts[can[k-1].Proto]
		}
		r.ExtraPorts = ports
	}
	if what.extraPorts {
		for _, info := range can {
			n, ok := r.ExtraPorts[info.Proto]
			if !ok {
				continue
			}
			o := r.ports()[slices.IndexFunc(r.ports(), func(o relayPort) bool { return o.Proto == info.Proto })]
			chk := func(n int) error {
				if err := relayConflict(r, info.Proto, n); err != nil {
					return err
				}
				return check(n, o.TCP, o.UDP)
			}
			if n == 0 || chk(n) != nil {
				n = suggestRelayPort(r, info.Proto, check)
			}
			if n == 0 {
				n = 20000
			}
			n, err := p.askPort(info.Title+" 在本机的端口", n, chk)
			if err != nil {
				return err
			}
			r.ExtraPorts[info.Proto] = n
		}
	}
	if what.addr {
		a, err := p.askValid("客户端连接这台中转用的地址（IP 或域名；NAT 机填商家给的外部地址）", r.Addr, validAddr)
		if err != nil {
			return err
		}
		r.Addr = normAddr(a)
	}
	if what.publicPort {
		def := r.PublicPort
		if def == 0 {
			def = r.Port
		}
		n, err := p.askPort("客户端连接用的端口（NAT 机填映射到外面的端口；不是 NAT 机直接回车）", def, func(int) error { return nil })
		if err != nil {
			return err
		}
		r.PublicPort = n
		if n == r.Port {
			r.PublicPort = 0
		}
	}
	if what.name {
		a, err := p.askValid("线路名称（显示在客户端里）", r.Name, line.ValidateName)
		if err != nil {
			return err
		}
		r.Name = a
	}
	return nil
}
