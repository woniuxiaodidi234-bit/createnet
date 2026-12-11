//go:build linux

package cli

import (
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net"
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
)

// "line gost" is the menu of Multi-EasyGost (docs/07 section 12) on the
// real GOST v2 program. It keeps that script's files, so either tool
// reads the rules of the other: /usr/bin/gost, /etc/gost/rawconf and
// config.json, the service "gost", /root/gost_cert and /root/<list>.txt.
// Variables so tests can move them.
var (
	gostBin     = "/usr/bin/gost"
	gostDir     = "/etc/gost"
	gostHome    = "/root"
	gostOldUnit = "/usr/lib/systemd/system/gost.service" // Multi-EasyGost's
)

func gostRawPath() string     { return filepath.Join(gostDir, "rawconf") }
func gostConfPath() string    { return filepath.Join(gostDir, "config.json") }
func gostCertDir() string     { return filepath.Join(gostHome, "gost_cert") }
func gostSelfDir() string     { return filepath.Join(gostDir, "self-cert") }
func gostACMEPath() string    { return filepath.Join(gostDir, "acme.json") }
func gostAccountPath() string { return filepath.Join(gostDir, "acme-account.pem") }
func gostListPath(name string) string {
	return filepath.Join(gostHome, name+".txt")
}

// Crontab markers of the scheduled restart and certificate renewal.
const (
	gostRestartMark = "# nettest-gost-restart"
	gostRenewMark   = "# nettest-gost-renew"
)

func gostUnit() unit {
	return unit{
		name: "gost",
		desc: "gost (nettest line gost)",
		argv: [][]string{{"-C", gostConfPath()}},
		log:  "/var/log/gost.log",
		exes: []string{gostBin},
	}
}

func cmdLineGost(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			fmt.Println(`用法: line gost            打开菜单（和 Multi-EasyGost 的 gost.sh 一样）
      line gost start|restart  按 /etc/gost/rawconf 重新生成配置并（重新）启动
      line gost stop           停止 gost
      line gost list           查看现有配置
      line gost renew          续签 ACME 证书（定时任务调用，快到期才续签）`)
			return nil
		}
		if err := checkPrivileges(); err != nil {
			return err
		}
		switch args[0] {
		case "start", "restart":
			msg, err := gostApply()
			if err == nil {
				fmt.Println(msg)
			}
			return err
		case "stop":
			gostStop()
			fmt.Println("已停止")
			return nil
		case "list", "status":
			return gostShow()
		case "renew":
			return gostRenew(false)
		}
		return fmt.Errorf("未知的参数 %q（不带参数运行打开菜单）", args[0])
	}
	if err := checkPrivileges(); err != nil {
		return err
	}
	p, closeTTY := openTTY()
	defer closeTTY()
	if p == nil {
		return errors.New("菜单要在终端里运行（没有找到终端）")
	}
	for {
		gostBanner()
		a, err := p.ask(" 请输入数字 [0-11]", "")
		if err != nil {
			return nil // end of input: leave the menu
		}
		if a == "0" || a == "q" {
			return nil
		}
		err = gostAction(p, a)
		if errors.Is(err, errNoAnswer) {
			return nil
		}
		if err != nil {
			fmt.Println("错误:", err)
		}
		fmt.Println()
	}
}

func gostBanner() {
	v := line.GostInstalled(gostBin)
	state := "未安装"
	if v != "" {
		state = "gost " + v + "，" + gostServiceState()
	}
	rs, _ := loadGostRules()
	fmt.Printf(`
  gost 一键配置（菜单和 Multi-EasyGost 的 gost.sh 相同，配置文件通用）
  当前: %s，%d 条配置
  功能: (1)tcp+udp不加密转发, (2)中转机加密转发, (3)落地机解密对接转发

 1. 安装 gost
 2. 更新 gost
 3. 卸载 gost
————————————
 4. 启动 gost
 5. 停止 gost
 6. 重启 gost
————————————
 7. 新增gost转发配置
 8. 查看现有gost配置
 9. 删除一则gost配置
————————————
 10. gost定时重启配置
 11. 自定义TLS证书配置
————————————
 0. 退出
`, state, len(rs))
}

func gostAction(p *prompter, a string) error {
	switch a {
	case "1":
		return gostInstall(p, false)
	case "2":
		return gostInstall(p, true)
	case "3":
		return gostUninstall(p)
	case "4", "6":
		msg, err := gostApply()
		if err == nil {
			fmt.Println(msg)
		}
		return err
	case "5":
		gostStop()
		fmt.Println("已停止")
		return nil
	case "7":
		return gostAdd(p)
	case "8":
		return gostShow()
	case "9":
		return gostDelete(p)
	case "10":
		return gostCron(p)
	case "11":
		return gostCert(p)
	}
	fmt.Println("请输入正确数字 [0-11]")
	return nil
}

// ---- rules and service ----

func loadGostRules() ([]line.GostRule, error) {
	b, err := os.ReadFile(gostRawPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return line.ParseGostRaw(string(b)), nil
}

func saveGostRules(rs []line.GostRule) error {
	return writeFileAtomic(gostRawPath(), []byte(line.GostRawText(rs)), 0o600)
}

// gostOptions finds the certificate for tls/wss decryption: the custom
// one in /root/gost_cert, or else a self-signed one made for this machine
// (GOST's built-in certificate names GOST, which marks the traffic).
func gostOptions(rs []line.GostRule) (line.GostOptions, error) {
	o := line.GostOptions{ListDir: gostHome}
	cert, key := filepath.Join(gostCertDir(), "cert.pem"), filepath.Join(gostCertDir(), "key.pem")
	if exists(cert) && exists(key) {
		o.CertFile, o.KeyFile = cert, key
		return o, nil
	}
	if !slices.ContainsFunc(rs, func(r line.GostRule) bool { return r.Kind == line.GostDecTLS || r.Kind == line.GostDecWSS }) {
		return o, nil
	}
	cert, key = filepath.Join(gostSelfDir(), "cert.pem"), filepath.Join(gostSelfDir(), "key.pem")
	if !exists(cert) || !exists(key) {
		c, k, err := line.NewCertificate(gostSelfName())
		if err != nil {
			return o, err
		}
		if err := writeSecret(key, k); err != nil {
			return o, err
		}
		if err := writeFileAtomic(cert, c, 0o644); err != nil {
			return o, err
		}
	}
	o.CertFile, o.KeyFile = cert, key
	return o, nil
}

// gostSelfName is a plain-looking name for the self-signed certificate.
func gostSelfName() string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 6+rand.IntN(5))
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))]
	}
	return "www." + string(b) + ".com"
}

// gostApply writes config.json from rawconf and (re)starts gost, or stops
// it when there is no rule.
func gostApply() (string, error) {
	if line.GostInstalled(gostBin) == "" {
		return "", errors.New("gost 还没有安装（菜单 1）")
	}
	rs, err := loadGostRules()
	if err != nil {
		return "", err
	}
	defer gostFirewall()
	o, err := gostOptions(rs)
	if err != nil {
		return "", err
	}
	data, err := line.GostConfig(rs, o)
	if err != nil {
		gostStop()
		return "还没有 gost 配置，gost 没有启动（菜单 7 新增配置）", nil
	}
	if err := writeSecret(gostConfPath(), data); err != nil {
		return "", err
	}
	how, err := installUnit(gostUnit(), service{Bin: gostBin, Args: []string{"-C", gostConfPath()}, Log: gostUnit().log})
	if err != nil {
		return "", err
	}
	return "已重读配置并启动 gost（" + how + "）", nil
}

func gostStop() {
	if exists(gostOldUnit) && !exists(gostUnit().systemdPath()) {
		_ = runCmd("systemctl", "stop", "gost")
	}
	_ = stopUnit(gostUnit())
}

func gostServiceState() string {
	u := gostUnit()
	if exists(u.systemdPath()) || exists(gostOldUnit) {
		if runCmd("systemctl", "is-active", "--quiet", u.name) == nil {
			return "运行中"
		}
		return "没有运行"
	}
	if len(unitPIDs(u)) > 0 {
		return "运行中"
	}
	return "没有运行"
}

// gostFirewall opens the rules' ports in ufw or firewalld, like the line
// ports (wantedPorts reads rawconf).
func gostFirewall() {
	st, err := loadLineState()
	if err != nil {
		return
	}
	before := len(st.Firewall)
	notes := syncFirewall(&st)
	for _, n := range notes {
		fmt.Println(n)
	}
	if len(st.Firewall) != before || st.Landing != nil || len(st.Relays) > 0 {
		_ = saveLineState(st)
	}
}

// gostListeners are the ports of the gost rules, for the firewall.
func gostListeners() []line.Listener {
	rs, _ := loadGostRules()
	var ls []line.Listener
	for _, r := range rs {
		if n := r.Port(); n > 0 {
			ls = append(ls, line.Listener{Proto: "gost", Port: n, TCP: true, UDP: r.UDP()})
		}
	}
	return ls
}

// gostStatusLine adds gost to "line status" when it is installed.
func gostStatusLine() {
	v := line.GostInstalled(gostBin)
	if v == "" {
		return
	}
	rs, _ := loadGostRules()
	fmt.Printf("gost %s: %s，%d 条配置（line gost 打开菜单）\n", v, gostServiceState(), len(rs))
}

// ---- install ----

func gostInstall(p *prompter, update bool) error {
	v := line.GostInstalled(gostBin)
	switch {
	case update && v == "":
		fmt.Println("还没有安装 gost，现在安装")
	case update && v == line.GostVersion:
		fmt.Printf("你的 gost 版本为: %s，已经是本工具使用的版本\n", v)
		return nil
	case update:
		fmt.Printf("你的 gost 版本为: %s\n", v)
		if ok, err := askYes(p, "更新到 "+line.GostVersion+" 吗？", true); err != nil || !ok {
			return err
		}
	case v == line.GostVersion:
		if ok, err := askYes(p, "已经安装了 gost "+v+"，重新安装吗？", false); err != nil || !ok {
			return err
		}
	}
	file, url, err := line.GostAsset(runtime.GOARCH)
	if err != nil {
		return err
	}
	fmt.Printf("安装包: 直接回车从 GitHub 下载 %s\n        这台机器连不上 GitHub 时，先在别处下载 %s，传到本机，再输入它的路径\n", url, file)
	src, err := p.ask("安装包路径", "")
	if err != nil {
		return err
	}
	ctx := context.Background()
	if src == "" {
		dir, err := os.MkdirTemp("", "nettest-gost-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		fmt.Println("下载", url, "...")
		if src, err = line.DownloadGost(ctx, runtime.GOARCH, dir); err != nil {
			return err
		}
	}
	if err := line.InstallGost(src, runtime.GOARCH, gostBin); err != nil {
		return err
	}
	if got := line.GostInstalled(gostBin); got != line.GostVersion {
		return fmt.Errorf("安装的 gost 无法运行（版本 %q）", got)
	}
	if err := os.MkdirAll(gostDir, 0o700); err != nil {
		return err
	}
	fmt.Printf("gost %s 安装成功（SHA-256 校验通过）: %s\n", line.GostVersion, gostBin)
	rs, _ := loadGostRules()
	if len(rs) == 0 {
		fmt.Println("下一步: 菜单 7 新增转发配置")
		return nil
	}
	msg, err := gostApply()
	if err == nil {
		fmt.Println(msg)
	}
	return err
}

func gostUninstall(p *prompter) error {
	ok, err := askYes(p, "确定卸载 gost 吗？会停止服务，删除 "+gostBin+" 和 "+gostDir+"（全部 gost 配置）", false)
	if err != nil || !ok {
		return err
	}
	if _, err := uninstallUnit(gostUnit()); err != nil {
		return err
	}
	if exists(gostOldUnit) {
		_ = runCmd("systemctl", "disable", "--now", "gost")
		if err := os.Remove(gostOldUnit); err != nil {
			return err
		}
		_ = runCmd("systemctl", "daemon-reload")
	}
	if err := os.Remove(gostBin); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(gostDir); err != nil {
		return err
	}
	gostCronRemove(gostRestartMark)
	gostCronRemove(gostRenewMark)
	gostFirewall()
	fmt.Println("gost已经成功删除")
	if exists(gostCertDir()) {
		fmt.Println("（证书目录 " + gostCertDir() + " 和均衡负载的落地列表文件留着，不需要可以手动删除）")
	}
	return nil
}

// ---- add, show, delete ----

func gostAdd(p *prompter) error {
	if line.GostInstalled(gostBin) == "" {
		ok, err := askYes(p, "还没有安装 gost，现在安装吗？", true)
		if err != nil || !ok {
			return err
		}
		if err := gostInstall(p, false); err != nil {
			return err
		}
	}
	rs, err := loadGostRules()
	if err != nil {
		return err
	}
	st, _ := loadLineState()
	lineUsed := st.wantedPorts()
	check := func(port int, tcp, udp bool) error {
		for _, r := range rs {
			if r.Port() == port {
				return fmt.Errorf("端口 %d 已经用在第 %d 条 gost 配置里了", port, slices.Index(rs, r)+1)
			}
		}
		for _, w := range lineUsed {
			if w.Port == port && (w.Proto == "tcp" && tcp || w.Proto == "udp" && udp) {
				return fmt.Errorf("端口 %d 已经被本机的线路（line landing/relay）使用", port)
			}
		}
		return portFree(forward.Rule{Port: port, TCP: tcp, UDP: udp})
	}
	r, err := askGostRule(p, check, gostWriteList)
	if err != nil {
		return err
	}
	rs = append(rs, r)
	if err := saveGostRules(rs); err != nil {
		return err
	}
	msg, err := gostApply()
	if err != nil {
		return err
	}
	fmt.Println(msg)
	fmt.Println("配置已生效，当前配置如下")
	if err := gostShow(); err != nil {
		return err
	}
	gostAfterAdd(r)
	return nil
}

// gostAfterAdd tells what to do with the new rule.
func gostAfterAdd(r line.GostRule) {
	switch {
	case strings.HasPrefix(r.Kind, "encrypt"):
		where := r.D + " 上"
		if r.D == "127.0.0.1" || r.D == "localhost" || r.D == "::1" {
			where = "本机"
		}
		fmt.Printf("下一步: 在%s运行本菜单，选 7 → [3] 解密，传输类型选 %s，端口填 %s\n",
			where, strings.TrimPrefix(r.Kind, "encrypt"), strings.TrimSuffix(r.P, "?secure=true"))
	case r.Kind == line.GostSS:
		fmt.Printf("客户端: 服务器填本机 IP，端口 %s，加密 %s，密码 %s\n", r.P, r.D, r.S)
	case r.Kind == line.GostSocks || r.Kind == line.GostHTTP:
		fmt.Printf("客户端: 服务器填本机 IP，端口 %s，用户名 %s，密码 %s\n", r.P, r.D, r.S)
	}
	if r.Port() > 0 {
		fmt.Printf("记得在云厂商的安全组里放行端口 %d\n", r.Port())
	}
}

func gostShow() error {
	rs, err := loadGostRules()
	if err != nil {
		return err
	}
	fmt.Println("                      GOST 配置")
	fmt.Println("--------------------------------------------------------")
	fmt.Println("序号|方法            |本地端口|目的地")
	fmt.Println("--------------------------------------------------------")
	for i, r := range rs {
		port := "-"
		if n := r.Port(); n > 0 {
			port = strconv.Itoa(n)
		}
		fmt.Printf(" %-3d|%s|%-8s|%s\n", i+1, padWidth(r.Title(), 16), port, r.Target())
		fmt.Println("--------------------------------------------------------")
	}
	if len(rs) == 0 {
		fmt.Println(" （还没有配置）")
	}
	return nil
}

// padWidth pads s to w columns, counting CJK characters as two.
func padWidth(s string, w int) string {
	n := 0
	for _, r := range s {
		if r > 0x2e80 {
			n += 2
		} else {
			n++
		}
	}
	if n < w {
		s += strings.Repeat(" ", w-n)
	}
	return s
}

func gostDelete(p *prompter) error {
	rs, err := loadGostRules()
	if err != nil {
		return err
	}
	if err := gostShow(); err != nil || len(rs) == 0 {
		return err
	}
	a, err := p.askValid("请输入你要删除的配置编号（0 取消）", "", func(a string) error {
		if n, err := strconv.Atoi(a); err != nil || n < 0 || n > len(rs) {
			return fmt.Errorf("请输入 0–%d", len(rs))
		}
		return nil
	})
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(a)
	if n == 0 {
		return nil
	}
	gone := rs[n-1]
	rs = slices.Delete(rs, n-1, n)
	if err := saveGostRules(rs); err != nil {
		return err
	}
	if _, err := gostApply(); err != nil {
		return err
	}
	fmt.Println("配置已删除，服务已重启")
	if strings.HasPrefix(gone.Kind, "peer") {
		fmt.Printf("（落地列表 %s 留着，不需要可以手动删除）\n", gostListPath(gone.D))
	}
	return nil
}

// gostWriteList writes a load balancing list, keeping its lines first
// when the person wants to add to it.
func gostWriteList(name string, peers []string) error {
	return writeFileAtomic(gostListPath(name), []byte(line.GostListText(peers)), 0o644)
}

// askMenu shows numbered items and returns the 1-based choice.
func askMenu(p *prompter, title, note string, items []string, q string) (int, error) {
	fmt.Fprintln(p.out, "------------------------------------------------------------------")
	fmt.Fprintln(p.out, title)
	fmt.Fprintln(p.out, "-----------------------------------")
	for i, it := range items {
		fmt.Fprintf(p.out, "[%d] %s\n", i+1, it)
	}
	if note != "" {
		fmt.Fprintln(p.out, note)
	}
	fmt.Fprintln(p.out, "-----------------------------------")
	a, err := p.askValid(q, "", func(a string) error {
		if n, err := strconv.Atoi(a); err != nil || n < 1 || n > len(items) {
			return fmt.Errorf("请输入 1–%d", len(items))
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	n, _ := strconv.Atoi(a)
	return n, nil
}

func askYes(p *prompter, q string, def bool) (bool, error) {
	d := "y/N"
	if def {
		d = "Y/n"
	}
	a, err := p.askValid(q+" ["+d+"]", "", func(a string) error {
		switch strings.ToLower(a) {
		case "", "y", "yes", "n", "no":
			return nil
		}
		return errors.New("请输入 y 或 n")
	})
	if err != nil {
		return false, err
	}
	if a == "" {
		return def, nil
	}
	return strings.HasPrefix(strings.ToLower(a), "y"), nil
}

// askGostRule asks for one rule the way Multi-EasyGost does (functions
// read_protocol, read_s_port, read_d_ip and read_d_port of gost.sh).
func askGostRule(p *prompter, check netCheck, writeList func(string, []string) error) (line.GostRule, error) {
	var r line.GostRule
	fail := func(err error) (line.GostRule, error) { return line.GostRule{}, err }
	fmt.Fprint(p.out, `请问您要设置哪种功能:
-----------------------------------
[1] tcp+udp流量转发, 不加密
说明: 一般设置在国内中转机上
-----------------------------------
[2] 加密隧道流量转发
说明: 用于转发原本加密等级较低的流量, 一般设置在国内中转机上
     选择此协议意味着你还有一台机器用于接收此加密流量, 之后须在那台机器上配置协议[3]进行对接
-----------------------------------
[3] 解密由gost传输而来的流量并转发
说明: 对于经由gost加密中转的流量, 通过此选项进行解密并转发给本机的代理服务端口或转发给其他远程机器
      一般设置在用于接收中转流量的国外机器上
-----------------------------------
[4] 一键安装ss/socks5/http代理
说明: 使用gost内置的代理协议，轻量且易于管理
-----------------------------------
[5] 进阶：多落地均衡负载
说明: 支持各种加密方式的简单均衡负载
-----------------------------------
[6] 进阶：转发CDN自选节点
说明: 只需在中转机设置
-----------------------------------
`)
	a, err := p.askValid("请选择", "", func(a string) error {
		if n, err := strconv.Atoi(a); err != nil || n < 1 || n > 6 {
			return errors.New("请输入 1–6")
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	secure := false
	switch a {
	case "1":
		r.Kind = line.GostPlain
	case "2":
		n, err := askMenu(p, "请问您要设置的转发传输类型: ", "注意: 同一则转发，中转与落地传输类型必须对应！本工具默认开启tcp+udp",
			[]string{"tls隧道", "ws隧道", "wss隧道"}, "请选择转发传输类型")
		if err != nil {
			return fail(err)
		}
		r.Kind = []string{line.GostEncTLS, line.GostEncWS, line.GostEncWSS}[n-1]
		if r.Kind != line.GostEncWS {
			fmt.Fprintln(p.out, "注意: 选择 是 将针对落地的自定义证书开启证书校验保证安全性，稍后落地机务必填写域名")
			if secure, err = askYes(p, "落地机是否开启了自定义tls证书？", false); err != nil {
				return fail(err)
			}
		}
	case "3":
		n, err := askMenu(p, "请问您要设置的解密传输类型: ", "注意: 同一则转发，中转与落地传输类型必须对应！本工具默认开启tcp+udp",
			[]string{"tls", "ws", "wss"}, "请选择解密传输类型")
		if err != nil {
			return fail(err)
		}
		r.Kind = []string{line.GostDecTLS, line.GostDecWS, line.GostDecWSS}[n-1]
	case "4":
		n, err := askMenu(p, "请问您要设置的代理类型: ", "", []string{"shadowsocks", "socks5(强烈建议加隧道用于Telegram代理)", "http"}, "请选择代理类型")
		if err != nil {
			return fail(err)
		}
		r.Kind = []string{line.GostSS, line.GostSocks, line.GostHTTP}[n-1]
	case "5":
		n, err := askMenu(p, "请问您要设置的均衡负载传输类型: ",
			"注意: 同一则转发，中转与落地传输类型必须对应！本工具默认同一配置的传输类型相同\n此功能仅支持简单型均衡负载，具体可参考官方文档 https://v2.gost.run/load-balancing/",
			[]string{"不加密转发", "tls隧道", "ws隧道", "wss隧道"}, "请选择转发传输类型")
		if err != nil {
			return fail(err)
		}
		r.Kind = []string{line.GostPeerPlain, line.GostPeerTLS, line.GostPeerWS, line.GostPeerWSS}[n-1]
	case "6":
		n, err := askMenu(p, "请问您要设置的CDN传输类型: ", "注意: 同一则转发，中转与落地传输类型必须对应！\n此功能只需在中转机设置",
			[]string{"不加密转发", "ws隧道", "wss隧道"}, "请选择CDN转发传输类型")
		if err != nil {
			return fail(err)
		}
		r.Kind = []string{line.GostCDNPlain, line.GostCDNWS, line.GostCDNWSS}[n-1]
	}

	switch r.Kind {
	case line.GostSS, line.GostSocks, line.GostHTTP:
		name := map[string]string{line.GostSS: "ss", line.GostSocks: "socks", line.GostHTTP: "http"}[r.Kind]
		fmt.Fprintln(p.out, "-----------------------------------")
		if r.S, err = p.askValid("请输入"+name+"密码", randomGostPassword(), line.GostCheckPassword); err != nil {
			return fail(err)
		}
		if r.Kind == line.GostSS {
			n, err := askMenu(p, "请问您要设置的ss加密(仅提供常用的几种): ", "", line.GostSSMethods, "请选择ss加密方式")
			if err != nil {
				return fail(err)
			}
			r.D = line.GostSSMethods[n-1]
		} else {
			fmt.Fprintln(p.out, "-----------------------------------")
			if r.D, err = p.askValid("请输入"+name+"用户名", "", line.GostCheckUser); err != nil {
				return fail(err)
			}
		}
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintf(p.out, "请问你要设置%s代理服务的端口?\n", name)
		port, err := askGostPort(p, check, true, r.Kind == line.GostSS)
		if err != nil {
			return fail(err)
		}
		r.P = port
		return r, r.Check()
	}

	fmt.Fprintln(p.out, "------------------------------------------------------------------")
	fmt.Fprintln(p.out, "请问你要将本机哪个端口接收到的流量进行转发?")
	if r.S, err = askGostPort(p, check, true, !strings.HasPrefix(r.Kind, "decrypt")); err != nil {
		return fail(err)
	}

	switch {
	case strings.HasPrefix(r.Kind, "peer"):
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintln(p.out, "请输入落地列表文件名")
		if r.D, err = p.askValid("自定义但不同配置应不重复，不用输入后缀，例如ips1、iplist2", "", line.GostCheckListName); err != nil {
			return fail(err)
		}
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintln(p.out, "请依次输入你要均衡负载的落地ip与端口")
		var peers []string
		for {
			fmt.Fprintf(p.out, "请问你要将本机从%s接收到的流量转发向的IP或域名?\n", r.S)
			ip, err := p.askValid("请输入", "", line.GostCheckHost)
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(p.out, "请问你要将本机从%s接收到的流量转发向%s的哪个端口?\n", r.S, ip)
			port, err := p.askValid("请输入", "", line.GostCheckPort)
			if err != nil {
				return fail(err)
			}
			peers = append(peers, hostPortText(ip, port))
			more, err := askYes(p, "是否继续添加落地？", true)
			if err != nil {
				return fail(err)
			}
			if !more {
				break
			}
			fmt.Fprintln(p.out, "------------------------------------------------------------------")
			fmt.Fprintln(p.out, "继续添加均衡负载落地配置")
		}
		if err := writeList(r.D, peers); err != nil {
			return fail(err)
		}
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintf(p.out, "已创建 %s，您可以随时编辑该文件修改落地信息，重启gost即可生效\n", gostListPath(r.D))
		n, err := askMenu(p, "您要设置的均衡负载策略: ", "", []string{"round - 轮询", "random - 随机", "fifo - 自上而下"}, "请选择均衡负载类型")
		if err != nil {
			return fail(err)
		}
		r.P = line.GostStrategies[n-1]
	case strings.HasPrefix(r.Kind, "cdn"):
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintf(p.out, "将本机从%s接收到的流量转发向的自选ip:\n", r.S)
		ip, err := p.askValid("请输入", "", line.GostCheckHost)
		if err != nil {
			return fail(err)
		}
		n, err := askMenu(p, fmt.Sprintf("请问你要将本机从%s接收到的流量转发向%s的哪个端口?", r.S, ip), "", []string{"80", "443", "自定义端口（如8080等）"}, "请选择端口")
		if err != nil {
			return fail(err)
		}
		port := []string{"80", "443"}[min(n, 2)-1]
		if n == 3 {
			if port, err = p.askValid("请输入自定义端口", "", line.GostCheckPort); err != nil {
				return fail(err)
			}
		}
		r.D = hostPortText(ip, port)
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		if r.P, err = p.askValid("请输入host", "", func(s string) error {
			if line.GostCheckHost(s) != nil || net.ParseIP(s) != nil {
				return errors.New("请输入域名")
			}
			return nil
		}); err != nil {
			return fail(err)
		}
	default:
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintf(p.out, "请问你要将本机从%s接收到的流量转发向哪个IP或域名?\n", r.S)
		fmt.Fprintln(p.out, "注: IP既可以是[远程机器/当前机器]的公网IP, 也可是以本机本地回环IP(即127.0.0.1)")
		def := ""
		if strings.HasPrefix(r.Kind, "decrypt") {
			fmt.Fprintln(p.out, "    解密后交给本机的代理服务（例如 line landing 装的 sing-box）时填 127.0.0.1")
			def = "127.0.0.1"
		}
		if secure {
			fmt.Fprintln(p.out, "注意: 落地机开启自定义tls证书，务必填写域名")
		}
		if r.D, err = p.askValid("请输入", def, func(s string) error {
			if err := line.GostCheckHost(s); err != nil {
				return err
			}
			if secure && net.ParseIP(s) != nil {
				return errors.New("落地机开了自定义证书，这里要填证书上的域名")
			}
			return nil
		}); err != nil {
			return fail(err)
		}
		fmt.Fprintln(p.out, "------------------------------------------------------------------")
		fmt.Fprintf(p.out, "请问你要将本机从%s接收到的流量转发向%s的哪个端口?\n", r.S, r.D)
		if r.P, err = p.askValid("请输入", "", line.GostCheckPort); err != nil {
			return fail(err)
		}
		if secure {
			r.P += "?secure=true"
		}
	}
	return r, r.Check()
}

func hostPortText(host, port string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

// askGostPort asks for a local port that check accepts.
func askGostPort(p *prompter, check netCheck, tcp, udp bool) (string, error) {
	return p.askValid("请输入", "", func(s string) error {
		if err := line.GostCheckPort(s); err != nil {
			return err
		}
		n, _ := strconv.Atoi(s)
		return check(n, tcp, udp)
	})
}

func randomGostPassword() string {
	const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 16)
	for i := range b {
		b[i] = chars[rand.IntN(len(chars))]
	}
	return string(b)
}

// ---- scheduled restart ----

func gostCron(p *prompter) error {
	n, err := askMenu(p, "gost定时重启任务: ", "", []string{"配置gost定时重启任务", "删除gost定时重启任务"}, "请选择")
	if err != nil {
		return err
	}
	if n == 1 {
		if _, err := lookCrontab(); err != nil {
			return err
		}
	}
	if n == 2 {
		gostCronRemove(gostRestartMark)
		gostOldCronRemove()
		fmt.Println("定时重启任务删除完成！")
		return nil
	}
	t, err := askMenu(p, "gost定时重启任务类型: ", "", []string{"每？小时重启", "每日？点重启"}, "请选择")
	if err != nil {
		return err
	}
	var spec string
	if t == 1 {
		h, err := p.askValid("每？小时重启", "", rangeCheck(1, 23, "请输入 1–23 小时"))
		if err != nil {
			return err
		}
		spec = "0 */" + h + " * * *"
	} else {
		h, err := p.askValid("每日？点重启（0–23，服务器时区）", "", rangeCheck(0, 23, "请输入 0–23 点"))
		if err != nil {
			return err
		}
		spec = "0 " + h + " * * *"
	}
	if err := gostCronSet(gostRestartMark, spec, "restart"); err != nil {
		return err
	}
	gostOldCronRemove()
	fmt.Println("定时重启设置成功！")
	return nil
}

func rangeCheck(lo, hi int, msg string) func(string) error {
	return func(s string) error {
		if n, err := strconv.Atoi(s); err != nil || n < lo || n > hi {
			return errors.New(msg)
		}
		return nil
	}
}

// gostCronSet puts "spec <this program> line gost <cmd>" in root's crontab.
func gostCronSet(mark, spec, cmd string) error {
	if _, err := lookCrontab(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	entry := spec + " " + shQuote(exe) + " line gost " + cmd + " >/dev/null 2>&1 " + mark
	return editCrontab(mark, func(l []string) []string { return append(l, entry) })
}

func gostCronRemove(mark string) {
	if _, err := lookCrontab(); err == nil {
		_ = editCrontab(mark, func(l []string) []string { return l })
	}
}

// gostOldCronRemove drops the restart lines Multi-EasyGost wrote in
// /etc/crontab (they use a format cron does not run).
func gostOldCronRemove() {
	b, err := os.ReadFile("/etc/crontab")
	if err != nil {
		return
	}
	var keep []string
	lines := strings.Split(string(b), "\n")
	for _, l := range lines {
		if !strings.Contains(l, "systemctl restart gost") {
			keep = append(keep, l)
		}
	}
	if len(keep) != len(lines) {
		_ = writeFileAtomic("/etc/crontab", []byte(strings.Join(keep, "\n")), 0o644)
	}
}

func lookCrontab() (string, error) {
	if p, err := exec.LookPath("crontab"); err == nil {
		return p, nil
	}
	return "", errors.New("这台机器没有 crontab，请先安装 cron（Debian/Ubuntu: apt install -y cron；CentOS: yum install -y cronie）")
}

// ---- certificates ----

// gostACME is what the renewal needs (acme.json, mode 0600).
type gostACME struct {
	Domain  string `json:"domain"`
	Method  string `json:"method"` // http or cloudflare
	CFEmail string `json:"cf_email,omitempty"`
	CFKey   string `json:"cf_key,omitempty"`
}

func gostCert(p *prompter) error {
	n, err := askMenu(p, "自定义TLS证书配置: ",
		"说明: 仅用于落地机配置，默认使用的gost内置的证书可能带来安全问题，使用自定义证书提高安全性\n     配置后对本机所有tls/wss解密生效，无需再次设置\n     （本工具没有自定义证书时，会给本机生成一张自签名证书，不用 gost 内置的那张）",
		[]string{"ACME一键申请证书（Let's Encrypt，自动续签）", "手动上传证书", "查看或删除自定义证书"}, "请选择证书生成方式")
	if err != nil {
		return err
	}
	switch n {
	case 1:
		return gostACMEIssue(p)
	case 2:
		if err := os.MkdirAll(gostCertDir(), 0o700); err != nil {
			return err
		}
		fmt.Println("-----------------------------------")
		fmt.Printf("已建立 %s 目录，请将证书文件 cert.pem 与秘钥文件 key.pem 上传到该目录\n", gostCertDir())
		fmt.Println("证书与秘钥文件名必须与上述一致，目录名也请勿更改")
		fmt.Println("上传成功后，用菜单 6 重启gost会自动启用，无需再设置; 删除 gost_cert 目录后重启, 即改用自签名证书")
		return nil
	}
	cert, key := filepath.Join(gostCertDir(), "cert.pem"), filepath.Join(gostCertDir(), "key.pem")
	cb, err1 := os.ReadFile(cert)
	kb, err2 := os.ReadFile(key)
	if err1 != nil || err2 != nil {
		fmt.Println("没有自定义证书（" + gostCertDir() + " 里没有 cert.pem 和 key.pem），tls/wss 解密用的是自动生成的自签名证书")
		return nil
	}
	names, until, err := line.CertInfo(cb, kb)
	if err != nil {
		fmt.Println("自定义证书有问题:", err)
	} else {
		fmt.Printf("自定义证书: %s，有效期到 %s\n", strings.Join(names, ", "), until.Local().Format("2006-01-02 15:04"))
	}
	if exists(gostACMEPath()) {
		fmt.Println("这张证书由 ACME 申请，每天检查一次，到期前 30 天自动续签")
	}
	del, err := askYes(p, "删除自定义证书吗？（之后 tls/wss 解密改用自签名证书，加密端开了证书校验的要改掉）", false)
	if err != nil || !del {
		return err
	}
	if err := os.RemoveAll(gostCertDir()); err != nil {
		return err
	}
	_ = os.Remove(gostACMEPath())
	gostCronRemove(gostRenewMark)
	msg, err := gostApply()
	if err == nil {
		fmt.Println("已删除。" + msg)
	}
	return err
}

func gostACMEIssue(p *prompter) error {
	domain, err := p.askValid("请输入解析到本机的域名", "", func(s string) error {
		if line.GostCheckHost(s) != nil || net.ParseIP(s) != nil || !strings.Contains(s, ".") {
			return errors.New("请输入域名")
		}
		return nil
	})
	if err != nil {
		return err
	}
	n, err := askMenu(p, "证书申请方式: ", "", []string{"HTTP申请（需要80端口未占用）", "Cloudflare DNS API 申请（需要输入APIKEY）"}, "请选择证书申请方式")
	if err != nil {
		return err
	}
	cfg := gostACME{Domain: domain, Method: "http"}
	if n == 2 {
		cfg.Method = "cloudflare"
		fmt.Println("Global API Key 要同时填账户邮箱；用 API 令牌（权限 区域.DNS 编辑）时邮箱直接回车")
		if cfg.CFEmail, err = p.ask("请输入Cloudflare账户邮箱", ""); err != nil {
			return err
		}
		if cfg.CFKey, err = p.askValid("请输入Cloudflare Global API Key 或 API 令牌", "", func(s string) error {
			if s == "" || strings.ContainsAny(s, " \t") {
				return errors.New("请输入密钥")
			}
			return nil
		}); err != nil {
			return err
		}
	} else {
		fmt.Println("请确认本机80端口未被占用，并且在防火墙和云厂商安全组里放行了 80 端口, 否则会申请失败")
	}
	if err := gostIssue(cfg); err != nil {
		return err
	}
	if err := writeSecret(gostACMEPath(), mustJSON(cfg)); err != nil {
		return err
	}
	spec := fmt.Sprintf("%d %d * * *", rand.IntN(60), rand.IntN(24))
	if err := gostCronSet(gostRenewMark, spec, "renew"); err != nil {
		fmt.Println("注意: 没有设置自动续签:", err)
	}
	fmt.Printf("SSL 证书配置成功，且会自动续签，证书及秘钥位于 %s 目录\n", gostCertDir())
	fmt.Println("证书目录名与证书文件名请勿更改; 删除 gost_cert 目录后重启gost, 即改用自签名证书")
	if line.GostInstalled(gostBin) != "" {
		msg, err := gostApply()
		if err == nil {
			fmt.Println(msg)
		}
		return err
	}
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return b
}

// gostIssue gets a certificate for cfg and writes it to /root/gost_cert.
func gostIssue(cfg gostACME) error {
	if err := os.MkdirAll(gostDir, 0o700); err != nil {
		return err
	}
	acct, err := loadAccountKey()
	if err != nil {
		return err
	}
	req := line.CertRequest{
		Directory:  acmeDirectory,
		Domain:     cfg.Domain,
		AccountKey: acct,
		HTTPAddr:   ":80",
		Log:        func(s string) { fmt.Println(s) },
	}
	if cfg.Method == "cloudflare" {
		req.DNS = line.Cloudflare{Email: cfg.CFEmail, Key: cfg.CFKey}
	}
	fmt.Printf("向 Let's Encrypt 申请 %s 的证书 ...\n", cfg.Domain)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	certPEM, keyPEM, err := line.IssueCert(ctx, req)
	if err != nil {
		return fmt.Errorf("SSL 证书生成失败: %w", err)
	}
	if err := os.MkdirAll(gostCertDir(), 0o700); err != nil {
		return err
	}
	if err := writeSecret(filepath.Join(gostCertDir(), "key.pem"), keyPEM); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(gostCertDir(), "cert.pem"), certPEM, 0o644); err != nil {
		return err
	}
	fmt.Println("SSL 证书生成成功，默认申请高安全性的ECC证书")
	return nil
}

// acmeDirectory is the ACME CA; a variable so tests can use a local one.
var acmeDirectory = line.LetsEncrypt

func loadAccountKey() (crypto.Signer, error) {
	if b, err := os.ReadFile(gostAccountPath()); err == nil {
		return line.ParseKeyPEM(b)
	}
	k, err := line.NewACMEKey()
	if err != nil {
		return nil, err
	}
	b, err := line.KeyPEM(k)
	if err != nil {
		return nil, err
	}
	return k, writeSecret(gostAccountPath(), b)
}

// gostRenew renews the ACME certificate when it expires within 30 days
// (or always with force) and restarts gost.
func gostRenew(force bool) error {
	b, err := os.ReadFile(gostACMEPath())
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Println("没有用 ACME 申请的证书")
		return nil
	}
	if err != nil {
		return err
	}
	var cfg gostACME
	if err := json.Unmarshal(b, &cfg); err != nil {
		return fmt.Errorf("%s 损坏: %w", gostACMEPath(), err)
	}
	cb, _ := os.ReadFile(filepath.Join(gostCertDir(), "cert.pem"))
	if _, until, err := line.CertInfo(cb, nil); err == nil && !force && time.Until(until) > 30*24*time.Hour {
		fmt.Printf("证书有效期到 %s，还不需要续签\n", until.Local().Format("2006-01-02"))
		return nil
	}
	if cfg.Method == "http" {
		// gost may hold port 80 itself (a rule on 80); stop it meanwhile.
		if slices.ContainsFunc(gostListeners(), func(l line.Listener) bool { return l.Port == 80 }) {
			gostStop()
		}
	}
	if err := gostIssue(cfg); err != nil {
		_, _ = gostApply()
		return err
	}
	msg, err := gostApply()
	if err == nil {
		fmt.Println(msg)
	}
	return err
}
