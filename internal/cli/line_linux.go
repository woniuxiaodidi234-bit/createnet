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
	extra := fset.String("extra", "", "其他协议，每个一个端口，例如 tuic=21003,ss,trojan（不写端口就自动选）；none 表示都不开。可用: tuic ss vmess-ws vless-ws-tls trojan socks")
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
	if set["extra"] {
		xs, err := line.ParseExtras(*extra)
		if err != nil {
			return fmt.Errorf("--extra: %v", err)
		}
		var protos []string
		for _, x := range xs {
			protos = append(protos, x.Proto)
		}
		kept := keepExtras(l.Extras, protos)
		for i, x := range xs {
			if x.Port != 0 {
				kept[i].Port = x.Port
			}
		}
		l.Extras = kept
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
	var own []line.Listener
	if prev != nil && running {
		own = prev.Endpoint().Listeners()
	}
	checkNet := func(p int, tcp, udp bool) error {
		for _, o := range own {
			if o.Port == p {
				tcp = tcp && !o.TCP
				udp = udp && !o.UDP
			}
		}
		if !tcp && !udp {
			return nil
		}
		return portFree(forward.Rule{Port: p, TCP: tcp, UDP: udp})
	}
	checkPort := func(p int, tcpOnly bool) error { return checkNet(p, true, !tcpOnly) }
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
				extras:      !set["extra"],
				extraPorts:  !set["extra"] || slices.ContainsFunc(l.Extras, func(x line.Extra) bool { return x.Port == 0 }),
				port:        !set["port"],
				password:    !set["password"] && !set["uuid"],
				addr:        !set["addr"],
				sni:         !set["sni"] && !set["dest"],
				name:        !set["name"],
				hasPassword: prev != nil && !*reset,
			}
			typed, err := askLanding(p, &l, what, checkNet)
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
	// Extra protocols: pick the ports not given, then check them all.
	for i := range l.Extras {
		x := &l.Extras[i]
		info, _ := line.ExtraInfoOf(x.Proto)
		if x.Port == 0 {
			if x.Port = suggestExtraPort(&l, x.Proto, l.Port+1, checkNet); x.Port == 0 {
				return fmt.Errorf("找不到给 %s 用的空闲端口，请用 --extra %s=端口 指定", info.Title, x.Proto)
			}
		}
		if err := extraConflict(&l, x.Proto, x.Port); err != nil {
			return fmt.Errorf("%s: %v", info.Title, err)
		}
		if err := checkNet(x.Port, info.TCP, info.UDP); err != nil {
			return fmt.Errorf("%s: %v（用 --extra %s=端口 换一个）", info.Title, err, x.Proto)
		}
		if info.WS && x.Path == "" {
			x.Path = line.NewWSPath()
		}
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
	if l.NeedsCert() {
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
	cfg, err := l.SingBoxConfig(listenAll(), hy2CertPath(), hy2KeyPath())
	if err != nil {
		return err
	}
	if err := replaceSingBoxConfig(ctx, singBoxConfigPath(), cfg); err != nil {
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
	for _, x := range l.Extras {
		info, _ := line.ExtraInfoOf(x.Proto)
		fmt.Printf("  端口: %d（%s）\n", x.Port, info.Title)
	}
	fmt.Printf("  VLESS UUID: %s\n", l.UUID)
	if !l.TCPOnly || len(l.Extras) > 0 {
		fmt.Printf("  密码: %s（Hysteria2 和其他协议共用", l.Password)
		if l.Endpoint().HasExtra(line.ProtoSS) {
			fmt.Printf("；Shadowsocks 2022 的密钥由它算出: %s", line.SSKey(l.Password))
		}
		if l.Endpoint().HasExtra(line.ProtoSocks) {
			fmt.Printf("；Socks5 用户名 %s", line.SocksUser)
		}
		fmt.Println("）")
	}
	for _, s := range report {
		fmt.Println("  " + s)
	}
	fmt.Println("  提醒: 云服务器还要在控制台的安全组（防火墙）里放行 " + portsText(l.Endpoint().Listeners()))
	if prev != nil && !prev.Endpoint().Equal(ep) {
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
	for _, link := range e.Links() {
		fmt.Println("  " + link)
	}
	fmt.Println("  Clash Verge Rev 配置文件: " + clashPath("direct"))
	fmt.Printf("\n以后再看这些信息: %s line links\n", prog)
}

// ---- relay ----

// portsText lists listeners for a firewall reminder: "TCP 443、UDP 443、TCP 8444".
func portsText(ls []line.Listener) string {
	var out []string
	for _, o := range ls {
		if o.TCP {
			out = append(out, fmt.Sprintf("TCP %d", o.Port))
		}
		if o.UDP {
			out = append(out, fmt.Sprintf("UDP %d", o.Port))
		}
	}
	return strings.Join(out, "、") + " 端口"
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
	fmt.Println("  用哪个节点（线路和协议）在「代理」页的「节点选择」里选；首页「规则」= 绕过局域网和中国大陆，「全局」= 全部走代理")
	fmt.Println("\n分享链接（v2rayN、Shadowrocket、NekoBox 等可以直接导入）:")
	for _, link := range e.Links() {
		fmt.Println("  " + link)
	}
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
	defer gostStatusLine()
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
		for _, o := range l.Endpoint().Listeners() {
			title := listenerTitle(o.Proto)
			if o.Proto == "reality" && o.UDP {
				title += " + Hysteria2"
			}
			fmt.Printf("  %s: %s\n", title, listenText(o))
		}
	}
	if len(st.Relays) > 0 {
		cfg, _ := loadForwardConfig(defaultForwardConfig())
		relayServiceStatus(st.Relays)
		for _, r := range st.Relays {
			mi, _ := line.ModeInfoOf(r.mode())
			fmt.Printf("中转: %s\n  方式: %s\n", r.Name, mi.Title)
			printRelayPorts(r)
			for _, f := range r.forwardRules() {
				if !slices.Contains(cfg.Rules, f) {
					fmt.Printf("  ⚠ 转发配置里没有本机 %d 端口的规则，请重新运行 relay\n", f.Port)
				}
			}
			if rtt, err := tcpRTT(r.target()); err != nil {
				fmt.Println("  到落地: TCP 连不上（" + err.Error() + "）")
			} else {
				fmt.Println("  到落地: TCP 连接 " + fmtMS(rtt))
			}
		}
	}
	return nil
}

// listenText says whether the networks of a port are held: "TCP 443 在监听，UDP 443 在监听".
func listenText(o line.Listener) string {
	var out []string
	if o.TCP {
		out = append(out, fmt.Sprintf("TCP %d %s", o.Port, listenState("tcp", o.Port)))
	}
	if o.UDP {
		out = append(out, fmt.Sprintf("UDP %d %s", o.Port, listenState("udp", o.Port)))
	}
	return strings.Join(out, "，")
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
	// The services keep the other lines; forwarding rules added by hand
	// stay too.
	dropRelays := func(keep []relayLine) error {
		old := st.Relays
		st.Relays = keep
		if err := saveLineState(st); err != nil {
			return err
		}
		ctx, cancel := SignalContext()
		defer cancel()
		if _, err := applyRelays(ctx, bin, old, keep, ""); err != nil {
			return err
		}
		for _, r := range old {
			if !slices.ContainsFunc(keep, func(k relayLine) bool { return k.Port == r.Port }) {
				_ = os.Remove(clashPath(strconv.Itoa(r.Port)))
				fmt.Printf("已删除中转: %s（本机 %d → %s）\n", r.Name, r.Port, r.target())
			}
		}
		return nil
	}
	if *port != 0 {
		i := slices.IndexFunc(st.Relays, func(r relayLine) bool { return r.Port == *port })
		if i < 0 {
			return fmt.Errorf("本机没有端口 %d 的中转线路", *port)
		}
		if err := dropRelays(slices.Delete(slices.Clone(st.Relays), i, i+1)); err != nil {
			return err
		}
		for _, s := range syncFirewall(&st) {
			fmt.Println(s)
		}
		return saveLineState(st)
	}
	if err := dropRelays(nil); err != nil {
		return err
	}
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
