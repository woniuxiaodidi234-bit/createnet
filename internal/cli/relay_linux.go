//go:build linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/forward"
	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// relayLine passes local ports on to a landing (docs/07 section 3.2).
type relayLine struct {
	Port       int            `json:"port"`                  // local port of VLESS+REALITY (and Hysteria2)
	PublicPort int            `json:"public_port,omitempty"` // port clients use, when NAT maps another
	Addr       string         `json:"addr"`                  // address clients use
	Name       string         `json:"name"`
	TCPOnly    bool           `json:"tcp_only,omitempty"`    // TCP only: no Hysteria2, no UDP
	Mode       string         `json:"mode,omitempty"`        // line.Mode*; "" is forward
	ExtraPorts map[string]int `json:"extra_ports,omitempty"` // local port of each extra protocol passed on
	Landing    line.Endpoint  `json:"landing"`
}

func (r relayLine) mode() string {
	if r.Mode == "" {
		return line.ModeForward
	}
	return r.Mode
}

// relayPort is one local port of a relay line.
type relayPort struct {
	line.Listener     // Port is the local port
	Target        int // the port on the landing
}

// ports lists the local ports of the line, the main one first.
func (r relayLine) ports() []relayPort {
	out := []relayPort{{
		Listener: line.Listener{Proto: "reality", Port: r.Port, TCP: true, UDP: r.Landing.HasHY2() && !r.TCPOnly},
		Target:   r.Landing.Port,
	}}
	for _, x := range r.Landing.Extras {
		p, ok := r.ExtraPorts[x.Proto]
		if !ok {
			continue
		}
		info, _ := line.ExtraInfoOf(x.Proto)
		if info.Direct {
			continue
		}
		o := relayPort{Listener: line.Listener{Proto: x.Proto, Port: p, TCP: info.TCP, UDP: info.UDP && !r.TCPOnly}, Target: x.Port}
		if o.TCP || o.UDP {
			out = append(out, o)
		}
	}
	return out
}

func (r relayLine) listeners() []line.Listener {
	var out []line.Listener
	for _, p := range r.ports() {
		out = append(out, p.Listener)
	}
	return out
}

func (r relayLine) endpoint() line.Endpoint {
	p := r.PublicPort
	if p == 0 {
		p = r.Port
	}
	return r.Landing.Via(r.Name, r.Addr, p).Relayed(r.ExtraPorts, r.TCPOnly)
}

// target is the landing's main port.
func (r relayLine) target() string { return r.targetOf(r.Landing.Port) }

func (r relayLine) targetOf(port int) string {
	return net.JoinHostPort(r.Landing.Host, strconv.Itoa(port))
}

func (r relayLine) rule(p relayPort) forward.Rule {
	return forward.Rule{Port: p.Port, Target: r.targetOf(p.Target), TCP: p.TCP, UDP: p.UDP}
}

// forwardRules are the rules of the line in nettest-forward (forward mode).
func (r relayLine) forwardRules() []forward.Rule {
	if r.mode() != line.ModeForward {
		return nil
	}
	var out []forward.Rule
	for _, p := range r.ports() {
		out = append(out, r.rule(p))
	}
	return out
}

func (r relayLine) tunnel() line.Tunnel {
	t := line.Tunnel{Mode: r.mode(), Landing: r.Landing}
	for _, p := range r.ports() {
		t.Ports = append(t.Ports, line.TunnelPort{Listen: p.Port, Target: p.Target, TCP: p.TCP, UDP: p.UDP})
	}
	return t
}

// hasUDP reports whether the landing offers anything over UDP.
func hasUDP(e line.Endpoint) bool {
	return slices.ContainsFunc(e.Listeners(), func(o line.Listener) bool { return o.UDP })
}

// relayConflict says which other port of the line already uses port on
// one of the networks of proto.
func relayConflict(r *relayLine, proto string, port int) error {
	var tcp, udp bool
	for _, o := range r.ports() {
		if o.Proto == proto {
			tcp, udp = o.TCP, o.UDP
		}
	}
	for _, o := range r.ports() {
		if o.Proto != proto && o.Port == port && ((tcp && o.TCP) || (udp && o.UDP)) {
			return fmt.Errorf("%d 端口已经给 %s 用了", port, listenerTitle(o.Proto))
		}
	}
	return nil
}

// suggestRelayPort picks a local port for an extra protocol: the one the
// landing uses if it is free here, else a random free one.
func suggestRelayPort(r *relayLine, proto string, check netCheck) int {
	var o relayPort
	for _, p := range r.ports() {
		if p.Proto == proto {
			o = p
		}
	}
	ok := func(n int) bool { return relayConflict(r, proto, n) == nil && check(n, o.TCP, o.UDP) == nil }
	if ok(o.Target) {
		return o.Target
	}
	for range 200 {
		if n := 20000 + rand.IntN(30000); ok(n) {
			return n
		}
	}
	return 0
}

func modeNames() string {
	var names []string
	for _, m := range line.Modes {
		names = append(names, m.Mode)
	}
	return strings.Join(names, " ")
}

func cmdLineRelay(prog string, bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("line relay", flag.ContinueOnError)
	port := fset.Int("port", 0, "本机监听的端口（默认在 20000–50000 之间随机选一个空闲端口）")
	addr := fset.String("addr", "", "客户端连接这台中转用的地址（默认自动检测公网 IP；auto 表示重新检测）")
	publicPort := fset.Int("public-port", 0, "客户端连接用的端口：NAT 机映射到外面的端口（默认同 --port）")
	name := fset.String("name", "", "线路名称，显示在客户端里（默认「落地名称 经 本机主机名」）")
	proto := fset.String("proto", "both", "转发哪些协议：both 是 TCP 和 UDP，reality 只转发 TCP（没有 Hysteria2 和 TUIC）")
	mode := fset.String("mode", "", "中转到落地怎么走: "+modeNames()+"（默认 forward）")
	extra := fset.String("extra", "", "落地的其他协议在本机用哪个端口，例如 tuic=30001,ss（不写端口自动选）；all 全部（默认），none 都不转发")
	tarball := fset.String("sing-box", "", "隧道方式离线安装：本机上的 sing-box "+line.SingBoxVersion+" 发布压缩包")
	var yes bool
	fset.BoolVar(&yes, "y", false, "不询问，全部用参数和默认值")
	fset.BoolVar(&yes, "yes", false, "同 -y")
	askAgain := fset.Bool("ask", false, "已经搭好时，重新询问转发方式、协议、端口、地址和名称")
	pos, err := parse(fset, args, "线路码（在落地机上运行 landing 或 links 得到）")
	if err != nil {
		return err
	}
	set := setFlags(fset)
	ep, err := line.ParseCode(pos[0])
	if err != nil {
		return err
	}
	if err := checkPrivileges(); err != nil {
		return err
	}
	st, err := loadLineState()
	if err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()

	idx := slices.IndexFunc(st.Relays, func(r relayLine) bool { return r.Landing.Host == ep.Host && r.Landing.Port == ep.Port })
	before := slices.Clone(st.Relays)
	var prev *relayLine
	r := relayLine{}
	if idx >= 0 {
		prev = &before[idx]
		r = st.Relays[idx]
	}
	r.ExtraPorts = maps.Clone(r.ExtraPorts)
	r.Landing = ep
	relayable := func(proto string) bool {
		info, _ := line.ExtraInfoOf(proto)
		return ep.HasExtra(proto) && !info.Direct
	}
	// Extra protocols: all of them on a new line; on a known line also
	// those the landing has added since.
	if r.ExtraPorts == nil {
		r.ExtraPorts = map[string]int{}
	}
	for _, x := range ep.Extras {
		if prev == nil || !prev.Landing.HasExtra(x.Proto) {
			r.ExtraPorts[x.Proto] = 0
		}
	}
	maps.DeleteFunc(r.ExtraPorts, func(p string, _ int) bool { return !relayable(p) })
	if set["extra"] {
		if v := strings.ToLower(strings.TrimSpace(*extra)); v == "all" {
			for _, x := range ep.Extras {
				if _, ok := r.ExtraPorts[x.Proto]; !ok && relayable(x.Proto) {
					r.ExtraPorts[x.Proto] = 0
				}
			}
		} else {
			xs, err := line.ParseExtras(v)
			if err != nil {
				return fmt.Errorf("--extra: %v", err)
			}
			ports := map[string]int{}
			for _, x := range xs {
				info, _ := line.ExtraInfoOf(x.Proto)
				if !ep.HasExtra(x.Proto) {
					return fmt.Errorf("--extra: 落地没有开 %s（在落地上运行 landing --extra 加上）", info.Title)
				}
				if info.Direct {
					return fmt.Errorf("--extra: %s 只能直连落地，中转不转发它", info.Title)
				}
				ports[x.Proto] = r.ExtraPorts[x.Proto]
				if x.Port != 0 {
					ports[x.Proto] = x.Port
				}
			}
			r.ExtraPorts = ports
		}
	}
	if set["port"] {
		if *port < 1 || *port > 65535 {
			return fmt.Errorf("端口 %d 无效", *port)
		}
		r.Port = *port
	}
	if set["public-port"] {
		if *publicPort < 0 || *publicPort > 65535 {
			return fmt.Errorf("端口 %d 无效", *publicPort)
		}
		r.PublicPort = *publicPort
	}
	if set["proto"] {
		switch strings.ToLower(strings.TrimSpace(*proto)) {
		case "both", "all":
			r.TCPOnly = false
		case "reality", "tcp":
			r.TCPOnly = true
		default:
			return fmt.Errorf("--proto %q 只能是 both（TCP 和 UDP）或 reality（只转发 TCP）", *proto)
		}
	}
	if set["mode"] {
		m := strings.ToLower(strings.TrimSpace(*mode))
		if _, ok := line.ModeInfoOf(m); !ok {
			return fmt.Errorf("--mode %q 不认识，可以用: %s", *mode, modeNames())
		}
		r.Mode = m
	}
	if r.Mode == "" {
		r.Mode = line.ModeForward
	}
	if !hasUDP(ep) {
		r.TCPOnly = false // nothing over UDP anyway
	}
	if set["name"] || r.Name == "" {
		r.Name = strings.TrimSpace(*name)
		if r.Name == "" {
			r.Name = ep.Name + " 经 " + shortHostname()
			if rs := []rune(r.Name); len(rs) > 40 {
				r.Name = string(rs[:40])
			}
		}
	}
	if err := line.ValidateName(r.Name); err != nil {
		return err
	}
	if set["addr"] {
		if r.Addr = normAddr(*addr); r.Addr != "" && r.Addr != "auto" {
			if err := validAddr(r.Addr); err != nil {
				return fmt.Errorf("--addr %q: %v", *addr, err)
			}
		}
	}
	// A port is free when no other program holds it; the ports of this
	// line's running forwarding or tunnel count as free, those of other
	// lines do not.
	checkNet := func(p int, tcp, udp bool) error {
		for i, o := range st.Relays {
			if i == idx {
				continue
			}
			for _, l := range o.listeners() {
				if l.Port == p && ((tcp && l.TCP) || (udp && l.UDP)) {
					return fmt.Errorf("本机的 %d 端口已经给中转 %s 用了，请换一个端口", p, o.Name)
				}
			}
		}
		if prev != nil && prev.mode() != line.ModeIPTables {
			for _, l := range prev.listeners() {
				if l.Port == p {
					tcp, udp = tcp && !l.TCP, udp && !l.UDP
				}
			}
		}
		if !tcp && !udp {
			return nil
		}
		return portFree(forward.Rule{Port: p, TCP: tcp, UDP: udp})
	}

	var report []string
	detected := ""
	if !yes && (prev == nil || *askAgain) {
		if p, done := openTTY(); p != nil {
			if r.Port == 0 {
				if r.Port, err = pickPort(); err != nil {
					done()
					return err
				}
			}
			if !set["addr"] && (r.Addr == "" || r.Addr == "auto") {
				if a, source, err := publicAddr(ctx, r.Addr); err == nil {
					r.Addr, detected = a, "地址: "+a+"（"+source+"）"
				} else {
					r.Addr = ""
					fmt.Fprintln(p.out, "  没有检测到本机的公网地址，问到地址时请手动输入")
				}
			}
			err := askRelay(p, &r, relayAsk{
				mode:       !set["mode"],
				proto:      hasUDP(ep) && !set["proto"],
				port:       !set["port"],
				extras:     !set["extra"],
				extraPorts: true,
				addr:       !set["addr"],
				publicPort: !set["public-port"],
				name:       !set["name"],
			}, checkNet)
			done()
			if err != nil {
				return err
			}
			if detected != "" && !strings.HasPrefix(detected, "地址: "+r.Addr+"（") {
				detected = ""
			}
		} else {
			done()
		}
	}
	if err := line.ModeUsable(r.mode(), ep); err != nil {
		return err
	}
	if r.mode() == line.ModeIPTables {
		if err := natUsable(ep.Host); err != nil {
			return err
		}
	}
	if r.Port == 0 {
		if r.Port, err = pickPort(); err != nil {
			return err
		}
	}
	main := r.ports()[0]
	if err := checkNet(r.Port, main.TCP, main.UDP); err != nil {
		return fmt.Errorf("%v（用 --port 换一个端口）", err)
	}
	for _, x := range ep.Extras {
		n, ok := r.ExtraPorts[x.Proto]
		if !ok {
			continue
		}
		info, _ := line.ExtraInfoOf(x.Proto)
		if n == 0 {
			if n = suggestRelayPort(&r, x.Proto, checkNet); n == 0 {
				return fmt.Errorf("找不到给 %s 用的空闲端口，请用 --extra %s=端口 指定", info.Title, x.Proto)
			}
			r.ExtraPorts[x.Proto] = n
		}
		if err := relayConflict(&r, x.Proto, n); err != nil {
			return fmt.Errorf("%s: %v", info.Title, err)
		}
		if err := checkNet(n, info.TCP, info.UDP && !r.TCPOnly); err != nil {
			return fmt.Errorf("%s: %v（用 --extra %s=端口 换一个）", info.Title, err, x.Proto)
		}
	}
	for _, p := range r.ports() {
		rule := r.rule(p)
		if err := rule.Validate(); err != nil {
			return err
		}
		if loopsBack(rule) {
			return fmt.Errorf("落地 %s 就是本机的 %d 端口，请换一个端口", rule.Target, rule.Port)
		}
	}

	switch {
	case r.Addr == "" || r.Addr == "auto":
		a, source, err := publicAddr(ctx, r.Addr)
		if err != nil {
			return err
		}
		r.Addr = a
		report = append(report, "地址: "+a+"（"+source+"）")
	case detected != "":
		report = append(report, detected)
	default:
		report = append(report, "地址: "+r.Addr)
	}
	if err := r.endpoint().Validate(); err != nil {
		return err
	}

	// A line that changes its mode first leaves the old service, so that
	// the new one finds its ports free.
	if idx >= 0 {
		st.Relays[idx] = r
	} else {
		st.Relays = append(st.Relays, r)
	}
	if err := saveLineState(st); err != nil {
		return err
	}
	from := before
	if prev != nil && prev.mode() != r.mode() {
		others := slices.Delete(slices.Clone(before), idx, idx+1)
		if _, err := applyRelays(ctx, bin, before, others, *tarball); err != nil {
			return err
		}
		from = others
	}
	hows, err := applyRelays(ctx, bin, from, st.Relays, *tarball)
	if err != nil {
		return err
	}
	if rtt, err := tcpRTT(r.target()); err != nil {
		report = append(report, "中转 → 落地: TCP 连不上（"+err.Error()+"），请检查落地的服务和防火墙")
	} else {
		report = append(report, "中转 → 落地: TCP 连接 "+fmtMS(rtt))
	}
	report = append(report, "BBR: "+applyTuning())
	report = append(report, syncFirewall(&st)...)
	if err := saveLineState(st); err != nil {
		return err
	}
	clash := clashPath(strconv.Itoa(r.Port))
	if err := writeSecret(clash, []byte(line.ClashConfig([]line.Endpoint{r.endpoint()}, time.Now()))); err != nil {
		return err
	}

	mi, _ := line.ModeInfoOf(r.mode())
	fmt.Printf("\n中转已就绪: %s\n  方式: %s\n", r.Name, mi.Title)
	printRelayPorts(r)
	for _, s := range append(hows, report...) {
		fmt.Println("  " + s)
	}
	fmt.Println("  提醒: 云服务器还要在控制台的安全组（防火墙）里放行 " + portsText(r.listeners()))
	if r.PublicPort == 0 && !isPublicHost(r.Addr) {
		fmt.Println("  注意: 这个地址不是公网 IP；NAT 机请用 --addr 和 --public-port 填外部地址和端口")
	}
	if r.PublicPort != 0 && len(r.ExtraPorts) > 0 {
		fmt.Println("  注意: NAT 机上其他协议的端口要映射成外面同号的端口，或者用 --extra none 只转发主端口")
	}
	printRelay(prog, r)
	return nil
}

// printRelayPorts lists where each local port goes.
func printRelayPorts(r relayLine) {
	for _, p := range r.ports() {
		title := listenerTitle(p.Proto)
		if p.Proto == "reality" && p.UDP {
			title += " + Hysteria2"
		}
		fmt.Printf("  转发: 本机 %d → 落地 %s（%s，%s）\n", p.Port, r.targetOf(p.Target), title, r.rule(p).Protocols())
	}
}

// ---- the services of the relay lines ----

func relayTunnelConfigPath() string { return filepath.Join(lineDir, "relay-sing-box.json") }

func relayTunnelUnit() unit {
	return unit{
		name:     "nettest-relay-tunnel",
		desc:     "nettest relay line tunnels (sing-box)",
		argv:     [][]string{{"run", "-c", relayTunnelConfigPath()}},
		log:      "/var/log/nettest-relay-tunnel.log",
		exes:     []string{singBoxPath},
		hardened: true,
	}
}

// natUnit sets up and keeps the iptables rules; it needs CAP_NET_ADMIN,
// so it is not hardened.
var natUnit = unit{
	name: "nettest-relay-nat",
	desc: "nettest relay line kernel forwarding (iptables)",
	argv: [][]string{{"line", "nat-run"}},
	log:  "/var/log/nettest-relay-nat.log",
}

// applyRelays makes the services match the relay lines rs; old are the
// lines before (their forwarding rules go unless rs still has them). It
// returns how the services it (re)started run.
func applyRelays(ctx context.Context, bin ProbeBin, old, rs []relayLine, tarball string) ([]string, error) {
	var hows []string
	// Userspace forwarding. forward.json may also hold rules added by
	// hand with "forward add": only the lines' own rules are touched.
	path, err := filepath.Abs(defaultForwardConfig())
	if err != nil {
		return nil, err
	}
	cfg, err := loadForwardConfig(path)
	if err != nil {
		return nil, err
	}
	was := slices.Clone(cfg.Rules)
	for _, r := range old {
		for _, f := range r.forwardRules() {
			if slices.ContainsFunc(cfg.Rules, func(c forward.Rule) bool { return c.Port == f.Port && c.Target == f.Target }) {
				cfg.Remove(f.Port)
			}
		}
	}
	want := 0
	for _, r := range rs {
		for _, f := range r.forwardRules() {
			cfg.Set(f)
			want++
		}
	}
	changed := !slices.Equal(was, cfg.Rules)
	switch {
	case len(cfg.Rules) == 0:
		if changed || unitInstalled(forwardUnit) {
			if _, err := forwardUninstall(); err != nil {
				return hows, err
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return hows, err
			}
		}
	case changed || (want > 0 && !unitInstalled(forwardUnit)):
		if err := cfg.Save(path); err != nil {
			return hows, fmt.Errorf("写入转发配置失败: %w", err)
		}
		how, err := forwardInstall(bin, path)
		if err != nil {
			return hows, err
		}
		hows = append(hows, "转发服务: "+how)
	}

	// Kernel forwarding: the service reads state.json.
	if slices.ContainsFunc(rs, func(r relayLine) bool { return r.mode() == line.ModeIPTables }) {
		exe, err := installBinary(bin.Name)
		if err != nil {
			return hows, fmt.Errorf("复制程序失败: %w", err)
		}
		how, err := installUnit(natUnit, service{Bin: exe, Args: []string{"line", "nat-run"}, Config: lineStatePath(), Log: natUnit.log})
		if err != nil {
			return hows, err
		}
		hows = append(hows, "iptables 转发服务: "+how)
	} else if unitInstalled(natUnit) {
		if _, err := uninstallUnit(natUnit); err != nil {
			return hows, err
		}
	}

	// Tunnels: one sing-box for all tunnel lines.
	var tunnels []line.Tunnel
	for _, r := range rs {
		if line.IsTunnel(r.mode()) {
			tunnels = append(tunnels, r.tunnel())
		}
	}
	tu := relayTunnelUnit()
	if len(tunnels) == 0 {
		if unitInstalled(tu) {
			if _, err := uninstallUnit(tu); err != nil {
				return hows, err
			}
		}
		_ = os.Remove(relayTunnelConfigPath())
		return hows, nil
	}
	if err := ensureSingBox(ctx, tarball); err != nil {
		return hows, err
	}
	data, err := line.RelayTunnelConfig(listenAll(), tunnels)
	if err != nil {
		return hows, err
	}
	if err := replaceSingBoxConfig(ctx, relayTunnelConfigPath(), data); err != nil {
		return hows, err
	}
	how, err := installUnit(tu, service{Bin: singBoxPath, Args: []string{"run", "-c", relayTunnelConfigPath()}, Config: relayTunnelConfigPath(), Log: tu.log})
	if err != nil {
		return hows, err
	}
	return append(hows, "隧道服务: "+how), nil
}

// listenAll is the address sing-box listens on: both IPv4 and IPv6 when
// the machine has IPv6.
func listenAll() string {
	if exists("/proc/net/if_inet6") {
		return "::"
	}
	return "0.0.0.0"
}

// replaceSingBoxConfig writes a sing-box config to path after sing-box
// has checked it, so a bad one never replaces a working one.
func replaceSingBoxConfig(ctx context.Context, path string, data []byte) error {
	tmp := path + ".check"
	if err := writeSecret(tmp, data); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, singBoxPath, "check", "-c", tmp).CombinedOutput()
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("sing-box 认为配置有误: %v %s", err, strings.TrimSpace(string(out)))
	}
	return os.Rename(tmp, path)
}

func relayServiceStatus(rs []relayLine) {
	uses := func(f func(string) bool) bool {
		return slices.ContainsFunc(rs, func(r relayLine) bool { return f(r.mode()) })
	}
	if uses(func(m string) bool { return m == line.ModeForward }) || unitInstalled(forwardUnit) {
		fmt.Println("转发服务:", forwardStatus())
	}
	if uses(func(m string) bool { return m == line.ModeIPTables }) || unitInstalled(natUnit) {
		fmt.Println("iptables 转发服务:", unitStatus(natUnit))
	}
	if uses(line.IsTunnel) || unitInstalled(relayTunnelUnit()) {
		fmt.Println("隧道服务:", unitStatus(relayTunnelUnit()))
	}
}
