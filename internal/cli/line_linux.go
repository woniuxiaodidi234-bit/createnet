//go:build linux

package cli

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/forward"
	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
	"github.com/woniuxiaodidi234-bit/nettest/internal/probe"
	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

// Files of the line (docs/07 section 6); variables so tests can move them.
var (
	lineDir     = "/etc/nettest/line"
	singBoxPath = "/usr/local/lib/nettest/sing-box"
	sysctlPath  = "/etc/sysctl.d/90-nettest-line.conf"
)

func lineStatePath() string         { return filepath.Join(lineDir, "state.json") }
func singBoxConfigPath() string     { return filepath.Join(lineDir, "sing-box.json") }
func hy2CertPath() string           { return filepath.Join(lineDir, "hy2.crt") }
func hy2KeyPath() string            { return filepath.Join(lineDir, "hy2.key") }
func clashPath(which string) string { return filepath.Join(lineDir, "clash-"+which+".yaml") }

func landingUnit() unit {
	return unit{
		name:     "nettest-landing",
		desc:     "nettest line landing (sing-box)",
		argv:     [][]string{{"run", "-c", singBoxConfigPath()}},
		log:      "/var/log/nettest-landing.log",
		exes:     []string{singBoxPath},
		hardened: true,
	}
}

// lineState is what this machine runs for lines (state.json, mode 0600:
// it holds the keys).
type lineState struct {
	Landing  *line.Landing `json:"landing,omitempty"`
	Relays   []relayLine   `json:"relays,omitempty"`
	Firewall []fwRule      `json:"firewall,omitempty"` // ports this tool opened
}

// relayLine forwards a local port to a landing.
type relayLine struct {
	Port       int           `json:"port"`                  // local port
	PublicPort int           `json:"public_port,omitempty"` // port clients use, when NAT maps another
	Addr       string        `json:"addr"`                  // address clients use
	Name       string        `json:"name"`
	TCPOnly    bool          `json:"tcp_only,omitempty"` // forward TCP only: REALITY without Hysteria2
	Landing    line.Endpoint `json:"landing"`
}

func (r relayLine) endpoint() line.Endpoint {
	p := r.PublicPort
	if p == 0 {
		p = r.Port
	}
	e := r.Landing.Via(r.Name, r.Addr, p)
	if r.TCPOnly {
		e.Password, e.CertSHA256, e.HY2SNI = "", "", ""
	}
	return e
}

func (r relayLine) target() string {
	return net.JoinHostPort(r.Landing.Host, strconv.Itoa(r.Landing.Port))
}

func (r relayLine) rule() forward.Rule {
	return forward.Rule{Port: r.Port, Target: r.target(), TCP: true, UDP: r.Landing.HasHY2() && !r.TCPOnly}
}

func loadLineState() (lineState, error) {
	var st lineState
	b, err := os.ReadFile(lineStatePath())
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("%s 损坏: %w", lineStatePath(), err)
	}
	return st, nil
}

func saveLineState(st lineState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeSecret(lineStatePath(), append(b, '\n'))
}

// writeFileAtomic replaces path with data (the directory is created
// with mode 0700: it holds keys).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil { // an old .new may have kept other bits
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func writeSecret(path string, data []byte) error { return writeFileAtomic(path, data, 0o600) }

// setFlags lists the flags given on the command line.
func setFlags(fset *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fset.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// shortHostname is this machine's host name for default line names.
func shortHostname() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	h = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, h)
	if len(h) > 20 {
		h = h[:20]
	}
	if h == "" || h == "localhost" {
		return "nettest"
	}
	return h
}

// hubInfo is the hub this machine knows: from the /line.sh launcher, or
// from the probe's config file.
func hubInfo() (hub, pin string) {
	if h := os.Getenv("NETTEST_HUB"); h != "" {
		return strings.TrimRight(h, "/"), os.Getenv("NETTEST_PIN")
	}
	if cfg, err := probe.LoadConfig(probe.DefaultConfigPath()); err == nil {
		return strings.TrimRight(cfg.Hub, "/"), cfg.Pin
	}
	return "", ""
}

// launcher is the line.sh another machine runs, such as a relay for this
// landing: the launcher this command was started from (the hub's
// /line.sh, or a GitHub release's line.sh, which sets NETTEST_LINE_URL),
// else the hub of the probe's config file, else the release this program
// belongs to. pin is the hub's key pin; url is "" when none is known.
func launcher() (url, pin string) {
	if os.Getenv("NETTEST_HUB") == "" {
		if u := os.Getenv("NETTEST_LINE_URL"); strings.HasPrefix(u, "https://") && !strings.ContainsAny(u, " \t\n'\"\\$`") {
			return u, ""
		}
	}
	if hub, pin := hubInfo(); hub != "" {
		return hub + "/line.sh", pin
	}
	if version.Repo != "" {
		return line.ReleaseURL(version.Repo), ""
	}
	return "", ""
}

// publicAddr decides the address that clients and relays connect to: the
// --addr value, else what the hub sees, else a public address of a
// network interface.
func publicAddr(ctx context.Context, given string) (addr, source string, err error) {
	if given != "" && given != "auto" {
		if !line.ValidHost(given) {
			return "", "", fmt.Errorf("--addr %q 应为 IP 地址或域名", given)
		}
		return given, "--addr 指定", nil
	}
	if hub, pin := hubInfo(); hub != "" {
		a, err := line.HubIP(ctx, hub, pin)
		if err == nil && line.IsPublic(a) {
			return a.String(), "汇总端看到的地址", nil
		}
	}
	if addrs := line.LocalPublicAddrs(); len(addrs) > 0 {
		return addrs[0].String(), "本机网卡上的地址", nil
	}
	return "", "", errors.New("无法确定本机的公网地址（网卡上只有内网地址，云服务器常见）：请在命令末尾加上 --addr 公网IP 再运行一次")
}

// tcpRTT is the best TCP connect time of three tries.
func tcpRTT(target string) (time.Duration, error) {
	best := time.Duration(0)
	var lastErr error
	for range 3 {
		start := time.Now()
		c, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		rtt := time.Since(start)
		c.Close()
		if best == 0 || rtt < best {
			best = rtt
		}
	}
	if best == 0 {
		return 0, lastErr
	}
	return best, nil
}

func fmtMS(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000) }

// ---- landing ----

func cmdLineLanding(prog string, args []string) error {
	fset := flag.NewFlagSet("line landing", flag.ContinueOnError)
	port := fset.Int("port", line.DefaultPort, "端口：TCP 给 VLESS+REALITY，同号 UDP 给 Hysteria2（第一次搭建时被占用就自动换一个）")
	proto := fset.String("proto", "both", "协议：both 是 REALITY（TCP）+ Hysteria2（UDP），reality 只开 REALITY")
	password := fset.String("password", "", "密码：Hysteria2 的密码，VLESS 的 UUID 也由它生成（默认随机）")
	uuid := fset.String("uuid", "", "单独指定 VLESS 的 UUID（默认随机，或者由 --password 生成）")
	var yes bool
	fset.BoolVar(&yes, "y", false, "不询问，全部用参数和默认值")
	fset.BoolVar(&yes, "yes", false, "同 -y")
	askAgain := fset.Bool("ask", false, "已经搭好时，重新询问端口、协议和密码")
	sni := fset.String("sni", line.DefaultSNI, "REALITY 伪装的网站域名（要支持 TLS 1.3）")
	dest := fset.String("dest", "", "REALITY 握手转发到的 主机:端口（默认 伪装网站:443）")
	hy2SNI := fset.String("hy2-sni", "", "Hysteria2 自签名证书上的域名（默认和 --sni 相同）")
	tcpOnly := fset.Bool("tcp-only", false, "同 --proto reality；--tcp-only=false 同 --proto both")
	addr := fset.String("addr", "", "中转和客户端连接这台落地用的地址（默认自动检测公网 IP；auto 表示重新检测）")
	name := fset.String("name", "", "线路名称，显示在客户端里（默认主机名）")
	tarball := fset.String("sing-box", "", "离线安装：本机上的 sing-box "+line.SingBoxVersion+" 发布压缩包")
	reset := fset.Bool("reset", false, "重新生成密钥和证书（旧的线路码、分享链接全部作废）")
	noCheck := fset.Bool("no-check", false, "不检查伪装网站")
	pos, err := parse(fset, args, "")
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("多余的参数 %q", pos[0])
	}
	set := setFlags(fset)
	if err := checkPrivileges(); err != nil {
		return err
	}
	st, err := loadLineState()
	if err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()

	// Settings: kept from the last run unless given again.
	prev := st.Landing
	var l line.Landing
	if prev != nil {
		l = *prev
	}
	if prev == nil || set["port"] {
		l.Port = *port
	}
	if l.Port < 1 || l.Port > 65535 {
		return fmt.Errorf("端口 %d 无效", l.Port)
	}
	if set["proto"] && set["tcp-only"] {
		return errors.New("--proto 和 --tcp-only 只用一个")
	}
	switch {
	case set["proto"]:
		switch strings.ToLower(strings.TrimSpace(*proto)) {
		case "both", "all":
			l.TCPOnly = false
		case "reality", "tcp":
			l.TCPOnly = true
		default:
			return fmt.Errorf("--proto %q 只能是 both（REALITY + Hysteria2）或 reality（只开 REALITY）", *proto)
		}
	case prev == nil || set["tcp-only"]:
		l.TCPOnly = *tcpOnly
	}
	pw := ""
	if set["password"] {
		pw = strings.TrimSpace(*password)
		if err := line.ValidatePassword(pw); err != nil {
			return fmt.Errorf("--password: %v", err)
		}
	}
	if set["uuid"] {
		*uuid = strings.ToLower(strings.TrimSpace(*uuid))
		if !line.ValidUUID(*uuid) {
			return fmt.Errorf("--uuid %q 不是 UUID（例如 %s）", *uuid, line.PasswordUUID("example"))
		}
	}
	if prev == nil || set["sni"] {
		l.SNI = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(*sni), "."))
		if !line.ValidHostname(l.SNI) {
			return fmt.Errorf("--sni %q 应为网站域名，例如 %s", *sni, line.DefaultSNI)
		}
	}
	switch {
	case set["dest"]:
		d := strings.TrimSpace(*dest)
		if _, _, err := net.SplitHostPort(d); err != nil {
			d = net.JoinHostPort(d, "443")
		}
		host, p, _ := net.SplitHostPort(d)
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || !line.ValidHost(host) {
			return fmt.Errorf("--dest %q 应为 主机:端口", *dest)
		}
		l.Dest = d
	case prev == nil || set["sni"]:
		l.Dest = net.JoinHostPort(l.SNI, "443")
	}
	if set["hy2-sni"] {
		l.HY2SNI = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(*hy2SNI), "."))
		if l.HY2SNI != "" && !line.ValidHostname(l.HY2SNI) {
			return fmt.Errorf("--hy2-sni %q 应为域名", *hy2SNI)
		}
	}
	if prev == nil || set["name"] {
		l.Name = strings.TrimSpace(*name)
		if l.Name == "" {
			l.Name = shortHostname()
		}
	}
	if err := line.ValidateName(l.Name); err != nil {
		return err
	}
	if set["addr"] {
		if l.Addr = normAddr(*addr); l.Addr != "" && l.Addr != "auto" {
			if err := validAddr(l.Addr); err != nil {
				return fmt.Errorf("--addr %q: %v", *addr, err)
			}
		}
	}

	// Ports are settled before anything is downloaded. A port the running
	// landing holds is not "taken".
	u := landingUnit()
	running := unitInstalled(u)
	checkPort := func(p int, tcpOnly bool) error {
		need := forward.Rule{Port: p, TCP: true, UDP: !tcpOnly}
		if prev != nil && running && prev.Port == p {
			need.TCP = false
			need.UDP = need.UDP && prev.TCPOnly
		}
		if !need.TCP && !need.UDP {
			return nil
		}
		return portFree(need)
	}
	var report []string
	detected := ""
	if !yes && (prev == nil || *askAgain) {
		if p, done := openTTY(); p != nil {
			if !set["addr"] && (l.Addr == "" || l.Addr == "auto") {
				if a, source, err := publicAddr(ctx, l.Addr); err == nil {
					l.Addr, detected = a, "地址: "+a+"（"+source+"）"
				} else {
					l.Addr = ""
					fmt.Fprintln(p.out, "  没有检测到本机的公网地址，问到地址时请手动输入")
				}
			}
			what := landingAsk{
				proto:       !set["proto"] && !set["tcp-only"],
				port:        !set["port"],
				password:    !set["password"] && !set["uuid"],
				addr:        !set["addr"],
				sni:         !set["sni"] && !set["dest"],
				name:        !set["name"],
				hasPassword: prev != nil && !*reset,
			}
			typed, err := askLanding(p, &l, what, checkPort)
			done()
			if err != nil {
				return err
			}
			if detected != "" && !strings.HasPrefix(detected, "地址: "+l.Addr+"（") {
				detected = ""
			}
			if typed != "" {
				pw = typed
			}
			set["port"] = true // chosen by the person: never moved below
		} else {
			done()
		}
	}
	if err := checkPort(l.Port, l.TCPOnly); err != nil {
		free := 0
		if prev == nil && !set["port"] {
			free = freeLandingPort(func(p int) error { return checkPort(p, l.TCPOnly) })
		}
		if free == 0 {
			if alt := freeLandingPort(func(p int) error { return checkPort(p, l.TCPOnly) }); alt != 0 {
				return fmt.Errorf("%v；%d 端口空着，可以加 --port %d", err, alt, alt)
			}
			return fmt.Errorf("%v；请用 --port 换一个端口", err)
		}
		report = append(report, fmt.Sprintf("端口: %d 已被别的程序占用，自动改用 %d（想用别的端口请加 --port）", l.Port, free))
		l.Port = free
	}

	if !*noCheck {
		fmt.Printf("检查伪装网站 %s（%s）...\n", l.SNI, l.Dest)
		info, err := line.CheckDest(ctx, l.Dest, l.SNI)
		if err != nil {
			return err
		}
		s := fmt.Sprintf("伪装: %s（TLS 1.3", l.SNI)
		if info.ALPN != "" {
			s += "，" + info.ALPN
		}
		report = append(report, s+"，"+fmtMS(info.RTT)+"）")
		if !info.NameMatch {
			report = append(report, "注意: "+l.Dest+" 的证书不包含 "+l.SNI+"，被探测时容易露馅，建议 --dest 留空或换一个网站")
		}
	}

	if err := ensureSingBox(ctx, *tarball); err != nil {
		return err
	}
	if prev == nil || *reset || l.UUID == "" {
		if err := l.NewKeys(); err != nil {
			return err
		}
	}
	if pw != "" {
		l.Password = pw
		l.UUID = line.PasswordUUID(pw)
	}
	if set["uuid"] {
		l.UUID = *uuid
	}
	if !l.TCPOnly {
		if err := ensureCert(&l, *reset); err != nil {
			return err
		}
	}
	switch {
	case l.Addr == "" || l.Addr == "auto":
		a, source, err := publicAddr(ctx, l.Addr)
		if err != nil {
			return err
		}
		l.Addr = a
		report = append(report, "地址: "+a+"（"+source+"）")
	case detected != "":
		report = append(report, detected)
	default:
		report = append(report, "地址: "+l.Addr)
	}
	if err := l.Validate(); err != nil {
		return err
	}

	// The sing-box config is checked before it replaces the running one.
	listen := "0.0.0.0"
	if exists("/proc/net/if_inet6") {
		listen = "::"
	}
	cfg, err := l.SingBoxConfig(listen, hy2CertPath(), hy2KeyPath())
	if err != nil {
		return err
	}
	tmp := singBoxConfigPath() + ".check"
	if err := writeSecret(tmp, cfg); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, singBoxPath, "check", "-c", tmp).CombinedOutput()
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("sing-box 认为配置有误: %v %s", err, strings.TrimSpace(string(out)))
	}
	if err := os.Rename(tmp, singBoxConfigPath()); err != nil {
		return err
	}

	how, err := installUnit(u, service{Bin: singBoxPath, Args: []string{"run", "-c", singBoxConfigPath()}, Config: singBoxConfigPath(), Log: u.log})
	if err != nil {
		return err
	}
	st.Landing = &l
	if err := saveLineState(st); err != nil {
		return err
	}
	report = append(report, "BBR: "+applyTuning())
	report = append(report, syncFirewall(&st)...)
	if err := saveLineState(st); err != nil {
		return err
	}
	ep := l.Endpoint()
	clash := clashPath("direct")
	if err := writeSecret(clash, []byte(line.ClashConfig([]line.Endpoint{ep}, time.Now()))); err != nil {
		return err
	}

	protos := "TCP: VLESS+REALITY，UDP: Hysteria2"
	if l.TCPOnly {
		protos = "TCP: VLESS+REALITY，没有开 Hysteria2"
	}
	fmt.Printf("\n落地已就绪: %s\n  服务: %s\n  端口: %d（%s）\n", l.Name, how, l.Port, protos)
	fmt.Printf("  VLESS UUID: %s\n", l.UUID)
	if !l.TCPOnly {
		fmt.Printf("  Hysteria2 密码: %s\n", l.Password)
	}
	for _, s := range report {
		fmt.Println("  " + s)
	}
	if l.TCPOnly {
		fmt.Printf("  提醒: 云服务器还要在控制台的安全组（防火墙）里放行 TCP %d 端口\n", l.Port)
	} else {
		fmt.Printf("  提醒: 云服务器还要在控制台的安全组（防火墙）里放行 TCP 和 UDP %d 端口\n", l.Port)
	}
	if prev != nil && prev.Endpoint() != ep {
		fmt.Println("\n线路参数变了：已经搭好的中转机要用下面的新线路码重新运行 relay，客户端也要重新导入配置。")
	}
	printLanding(prog, l)
	return nil
}

// ensureSingBox installs the pinned sing-box release unless it is there.
func ensureSingBox(ctx context.Context, tarball string) error {
	if tarball == "" && line.SingBoxInstalled(singBoxPath) == line.SingBoxVersion {
		return nil
	}
	arch := runtime.GOARCH
	if tarball == "" {
		_, url, err := line.SingBoxAsset(arch)
		if err != nil {
			return err
		}
		fmt.Printf("下载 sing-box %s: %s\n", line.SingBoxVersion, url)
		dir, err := os.MkdirTemp("", "nettest-sing-box-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if tarball, err = line.DownloadSingBox(ctx, arch, dir); err != nil {
			return err
		}
	}
	if err := line.InstallSingBox(tarball, arch, singBoxPath); err != nil {
		return err
	}
	if v := line.SingBoxInstalled(singBoxPath); v != line.SingBoxVersion {
		return fmt.Errorf("安装的 sing-box 无法运行（版本 %q），请确认压缩包是 %s 架构的 %s 版", v, arch, line.SingBoxVersion)
	}
	fmt.Printf("已安装 sing-box %s（SHA-256 校验通过）: %s\n", line.SingBoxVersion, singBoxPath)
	return nil
}

// ensureCert keeps the Hysteria2 certificate unless it is missing, for
// another name, or reset is asked; it sets l.CertSHA256.
func ensureCert(l *line.Landing, reset bool) error {
	name := l.HY2SNI
	if name == "" {
		name = l.SNI
	}
	certPEM, err := os.ReadFile(hy2CertPath())
	if reset || err != nil || !exists(hy2KeyPath()) || certName(certPEM) != name {
		c, k, err := line.NewCertificate(name)
		if err != nil {
			return err
		}
		if err := writeSecret(hy2KeyPath(), k); err != nil {
			return err
		}
		if err := writeFileAtomic(hy2CertPath(), c, 0o644); err != nil {
			return err
		}
		certPEM = c
	}
	l.CertSHA256, err = line.CertSHA256(certPEM)
	return err
}

func certName(certPEM []byte) string {
	b, _ := pem.Decode(certPEM)
	if b == nil {
		return ""
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return ""
	}
	return c.Subject.CommonName
}

func unitInstalled(u unit) bool {
	return exists(u.systemdPath()) || exists(u.initPath()) || len(unitPIDs(u)) > 0
}

func printLanding(prog string, l line.Landing) {
	e := l.Endpoint()
	code := e.Code()
	fmt.Println("\n线路码（中转机用它连接这台落地；它相当于密码，不要外传）:")
	fmt.Println(code)
	fmt.Println("\n在中转机上用 root 执行:")
	if url, pin := launcher(); url != "" {
		fmt.Println("  " + line.OneLiner(url, pin, "relay "+code))
		fmt.Println("  （中转机上已经装了 nettest-probe 的，也可以直接执行 nettest-probe line relay 线路码）")
	} else {
		fmt.Println("  nettest-probe line relay " + code)
		fmt.Println("  （中转机要先装好 nettest-probe；安装命令在汇总端网页「探针」页的「搭建线路」里）")
	}
	fmt.Println("\n不经过中转、直接连这台落地（用来对比测试）:")
	if link := e.HY2Link(); link != "" {
		fmt.Println("  " + link)
	}
	fmt.Println("  " + e.VLESSLink())
	fmt.Println("  Clash Verge Rev 配置文件: " + clashPath("direct"))
	fmt.Printf("\n以后再看这些信息: %s line links\n", prog)
}

// ---- relay ----

func cmdLineRelay(prog string, bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("line relay", flag.ContinueOnError)
	port := fset.Int("port", 0, "本机监听的端口（默认在 20000–50000 之间随机选一个空闲端口）")
	addr := fset.String("addr", "", "客户端连接这台中转用的地址（默认自动检测公网 IP；auto 表示重新检测）")
	publicPort := fset.Int("public-port", 0, "客户端连接用的端口：NAT 机映射到外面的端口（默认同 --port）")
	name := fset.String("name", "", "线路名称，显示在客户端里（默认「落地名称 经 本机主机名」）")
	proto := fset.String("proto", "both", "转发哪些协议：both 是 TCP 和 UDP（REALITY + Hysteria2），reality 只转发 TCP")
	var yes bool
	fset.BoolVar(&yes, "y", false, "不询问，全部用参数和默认值")
	fset.BoolVar(&yes, "yes", false, "同 -y")
	askAgain := fset.Bool("ask", false, "已经搭好时，重新询问协议、端口、地址和名称")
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
	r := relayLine{}
	if idx >= 0 {
		r = st.Relays[idx]
	}
	oldPort := r.Port
	r.Landing = ep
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
	if !ep.HasHY2() {
		r.TCPOnly = false // the landing has no Hysteria2: TCP is all there is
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
	taken := func(p int) error {
		for i, o := range st.Relays {
			if i != idx && o.Port == p {
				return fmt.Errorf("本机的 %d 端口已经转发到落地 %s，请换一个端口", p, o.Landing.Name)
			}
		}
		return nil
	}
	// A port this line's forwarding already holds is not "taken".
	old := relayLine{}
	if idx >= 0 {
		old = st.Relays[idx]
	}
	checkPort := func(p int, tcpOnly bool) error {
		if err := taken(p); err != nil {
			return err
		}
		need := forward.Rule{Port: p, TCP: true, UDP: ep.HasHY2() && !tcpOnly}
		if idx >= 0 && p == oldPort {
			need.TCP = false
			need.UDP = need.UDP && !old.rule().UDP
		}
		if !need.TCP && !need.UDP {
			return nil
		}
		return portFree(need)
	}

	var report []string
	detected := ""
	if !yes && (idx < 0 || *askAgain) {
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
				proto:      ep.HasHY2() && !set["proto"],
				port:       !set["port"],
				addr:       !set["addr"],
				publicPort: !set["public-port"],
				name:       !set["name"],
			}, checkPort)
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
	if r.Port == 0 {
		if r.Port, err = pickPort(); err != nil {
			return err
		}
	}
	if err := checkPort(r.Port, r.TCPOnly); err != nil {
		return fmt.Errorf("%v（用 --port 换一个端口）", err)
	}
	rule := r.rule()
	if err := rule.Validate(); err != nil {
		return err
	}
	if loopsBack(rule) {
		return fmt.Errorf("落地 %s 就是本机的 %d 端口，请用 --port 换一个端口", rule.Target, rule.Port)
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

	fwd, err := filepath.Abs(defaultForwardConfig())
	if err != nil {
		return err
	}
	if oldPort != 0 && oldPort != r.Port {
		if _, _, _, err := removeForwardRule(bin, fwd, oldPort); err != nil {
			return err
		}
	}
	_, _, how, err := addForwardRule(bin, fwd, rule)
	if err != nil {
		return err
	}
	if idx >= 0 {
		st.Relays[idx] = r
	} else {
		st.Relays = append(st.Relays, r)
	}
	if err := saveLineState(st); err != nil {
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

	fmt.Printf("\n中转已就绪: %s\n  转发: 本机 %d → 落地 %s（%s）\n  服务: %s\n", r.Name, r.Port, r.target(), rule.Protocols(), how)
	for _, s := range report {
		fmt.Println("  " + s)
	}
	fmt.Printf("  提醒: 云服务器还要在控制台的安全组（防火墙）里放行 %s %d 端口\n", strings.ReplaceAll(rule.Protocols(), "+", " 和 "), r.Port)
	if r.PublicPort == 0 && !isPublicHost(r.Addr) {
		fmt.Println("  注意: 这个地址不是公网 IP；NAT 机请用 --addr 和 --public-port 填外部地址和端口")
	}
	printRelay(prog, r)
	return nil
}

func isPublicHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return line.IsPublic(a)
	}
	return true // a domain name
}

// pickPort finds a free TCP+UDP port in 20000–50000.
func pickPort() (int, error) {
	for range 100 {
		p := 20000 + rand.IntN(30000)
		if portFree(forward.Rule{Port: p, TCP: true, UDP: true}) == nil {
			return p, nil
		}
	}
	return 0, errors.New("找不到空闲端口，请用 --port 指定")
}

func printRelay(prog string, r relayLine) {
	e := r.endpoint()
	clash := clashPath(strconv.Itoa(r.Port))
	fmt.Println("\n电脑上用 Clash Verge Rev（Windows 和 macOS 通用）:")
	fmt.Println("  配置文件: " + clash)
	fmt.Printf("  把它下载到电脑上（例如 scp root@%s:%s .），或者在这里执行 %s line links --yaml --port %d 复制全部输出\n",
		e.Host, clash, prog, r.Port)
	fmt.Println("  Clash Verge Rev →「订阅」→「新建」→ 类型选 Local → 选择这个文件；再到「设置」里打开「虚拟网卡模式」")
	if e.HasHY2() {
		fmt.Println("  游戏走「游戏」组（默认 Hysteria2），推流软件走「直播推流」组（默认 REALITY），可以在「代理」页切换")
	} else {
		fmt.Println("  这条线路只有 REALITY（TCP），游戏和推流都走它")
	}
	fmt.Println("\n分享链接（v2rayN、Shadowrocket、NekoBox 等可以直接导入）:")
	if link := e.HY2Link(); link != "" {
		fmt.Println("  " + link)
	}
	fmt.Println("  " + e.VLESSLink())
	fmt.Println("\n配置和链接里有线路密码，不要外传。")
}

// ---- links, status, uninstall ----

func cmdLineLinks(prog string, args []string) error {
	fset := flag.NewFlagSet("line links", flag.ContinueOnError)
	yaml := fset.Bool("yaml", false, "只输出 Clash Verge Rev / mihomo 配置（可以重定向到文件）")
	port := fset.Int("port", 0, "只看本机这个端口的中转线路")
	pos, err := parse(fset, args, "")
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("多余的参数 %q", pos[0])
	}
	st, err := loadLineState()
	if errors.Is(err, fs.ErrPermission) {
		return errors.New("需要 root 权限，请用 sudo 运行")
	}
	if err != nil {
		return err
	}
	var relays []relayLine
	for _, r := range st.Relays {
		if *port == 0 || r.Port == *port {
			relays = append(relays, r)
		}
	}
	if *port != 0 && len(relays) == 0 {
		return fmt.Errorf("本机没有端口 %d 的中转线路", *port)
	}
	if *yaml {
		var eps []line.Endpoint
		for _, r := range relays {
			eps = append(eps, r.endpoint())
		}
		if len(eps) == 0 && st.Landing != nil {
			eps = append(eps, st.Landing.Endpoint())
		}
		if len(eps) == 0 {
			return errors.New("这台机器上还没有搭建线路")
		}
		fmt.Print(line.ClashConfig(eps, time.Now()))
		return nil
	}
	if st.Landing == nil && len(relays) == 0 {
		fmt.Println("这台机器上还没有搭建线路")
		return nil
	}
	if st.Landing != nil && *port == 0 {
		fmt.Printf("落地: %s（%s，端口 %d）\n", st.Landing.Name, st.Landing.Addr, st.Landing.Port)
		printLanding(prog, *st.Landing)
	}
	for _, r := range relays {
		fmt.Printf("\n中转: %s（本机 %d → 落地 %s）\n", r.Name, r.Port, r.target())
		printRelay(prog, r)
	}
	return nil
}

func cmdLineStatus(args []string) error {
	if _, err := parse(flag.NewFlagSet("line status", flag.ContinueOnError), args, ""); err != nil {
		return err
	}
	st, err := loadLineState()
	if errors.Is(err, fs.ErrPermission) {
		return errors.New("需要 root 权限，请用 sudo 运行")
	}
	if err != nil {
		return err
	}
	if st.Landing == nil && len(st.Relays) == 0 {
		fmt.Println("这台机器上还没有搭建线路")
		return nil
	}
	if l := st.Landing; l != nil {
		v := line.SingBoxInstalled(singBoxPath)
		if v == "" {
			v = "没有安装或无法运行"
		}
		fmt.Printf("落地: %s\n  服务: %s\n  sing-box: %s\n  地址: %s\n", l.Name, unitStatus(landingUnit()), v, l.Addr)
		fmt.Printf("  端口: TCP %d %s", l.Port, listenState("tcp", l.Port))
		if !l.TCPOnly {
			fmt.Printf("，UDP %d %s", l.Port, listenState("udp", l.Port))
		}
		fmt.Println()
	}
	if len(st.Relays) > 0 {
		cfg, _ := loadForwardConfig(defaultForwardConfig())
		fmt.Println("中转转发服务:", forwardStatus())
		for _, r := range st.Relays {
			fmt.Printf("中转: %s\n  转发: 本机 %d → %s（%s）", r.Name, r.Port, r.target(), r.rule().Protocols())
			if !slices.ContainsFunc(cfg.Rules, func(f forward.Rule) bool { return f.Port == r.Port && f.Target == r.target() }) {
				fmt.Print("  ⚠ 转发配置里没有这条规则，请重新运行 relay")
			}
			fmt.Println()
			if rtt, err := tcpRTT(r.target()); err != nil {
				fmt.Println("  到落地: TCP 连不上（" + err.Error() + "）")
			} else {
				fmt.Println("  到落地: TCP 连接 " + fmtMS(rtt))
			}
		}
	}
	return nil
}

// listenState says whether something holds a local port (a bind fails).
func listenState(network string, port int) string {
	addr := ":" + strconv.Itoa(port)
	var err error
	if network == "tcp" {
		var l net.Listener
		if l, err = net.Listen("tcp", addr); err == nil {
			l.Close()
		}
	} else {
		var c net.PacketConn
		if c, err = net.ListenPacket("udp", addr); err == nil {
			c.Close()
		}
	}
	if err == nil {
		return "没有在监听"
	}
	return "在监听"
}

func unitStatus(u unit) string {
	if exists(u.systemdPath()) {
		if runCmd("systemctl", "is-active", "--quiet", u.name) == nil {
			return "运行中（systemd，日志: journalctl -u " + u.name + "）"
		}
		return "已安装但没有运行，请用 journalctl -u " + u.name + " -n 50 查看原因"
	}
	if exists(u.initPath()) {
		return "已安装为 init 服务，日志: " + u.log
	}
	if len(unitPIDs(u)) > 0 {
		return "运行中（后台进程，日志: " + u.log + "）"
	}
	return "没有运行"
}

func cmdLineUninstall(bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("line uninstall", flag.ContinueOnError)
	port := fset.Int("port", 0, "只删除本机这个端口的中转线路")
	pos, err := parse(fset, args, "")
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("多余的参数 %q", pos[0])
	}
	if err := checkPrivileges(); err != nil {
		return err
	}
	st, err := loadLineState()
	if err != nil {
		return err
	}
	fwd, err := filepath.Abs(defaultForwardConfig())
	if err != nil {
		return err
	}
	// Only rules that still forward to the line's landing are removed.
	dropRelay := func(r relayLine) error {
		cfg, err := loadForwardConfig(fwd)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cfg.Rules, func(f forward.Rule) bool { return f.Port == r.Port && f.Target == r.target() }) {
			if _, _, _, err := removeForwardRule(bin, fwd, r.Port); err != nil {
				return err
			}
		}
		_ = os.Remove(clashPath(strconv.Itoa(r.Port)))
		fmt.Printf("已删除中转: 本机 %d → %s\n", r.Port, r.target())
		return nil
	}
	if *port != 0 {
		i := slices.IndexFunc(st.Relays, func(r relayLine) bool { return r.Port == *port })
		if i < 0 {
			return fmt.Errorf("本机没有端口 %d 的中转线路", *port)
		}
		if err := dropRelay(st.Relays[i]); err != nil {
			return err
		}
		st.Relays = slices.Delete(st.Relays, i, i+1)
		for _, s := range syncFirewall(&st) {
			fmt.Println(s)
		}
		return saveLineState(st)
	}
	for _, r := range st.Relays {
		if err := dropRelay(r); err != nil {
			return err
		}
	}
	st.Relays = nil
	u := landingUnit()
	if st.Landing != nil || unitInstalled(u) {
		how, err := uninstallUnit(u)
		if err != nil {
			return err
		}
		fmt.Printf("已卸载落地服务（%s）\n", how)
	}
	st.Landing = nil
	if err := os.Remove(singBoxPath); err == nil {
		fmt.Println("已删除", singBoxPath)
		_ = os.Remove(filepath.Dir(singBoxPath)) // only when empty
	}
	for _, s := range syncFirewall(&st) {
		fmt.Println(s)
	}
	if err := os.Remove(sysctlPath); err == nil {
		fmt.Println("已删除", sysctlPath, "（BBR 等内核参数保持到下次重启）")
	}
	if err := os.RemoveAll(lineDir); err != nil {
		return err
	}
	fmt.Println("已删除", lineDir)
	return nil
}
