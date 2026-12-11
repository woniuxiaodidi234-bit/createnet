//go:build linux

package cli

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// ---- kernel tuning (docs/07 section 6) ----

// lineSysctl is what lines want from the kernel: BBR for the TCP legs
// (the relay splits TCP, so its own leg to the landing uses BBR too) and
// UDP socket buffers big enough for QUIC (Hysteria2) and the forwarder.
var lineSysctl = []struct{ key, value string }{
	{"net.core.default_qdisc", "fq"},
	{"net.ipv4.tcp_congestion_control", "bbr"},
	{"net.core.rmem_max", "16777216"},
	{"net.core.wmem_max", "16777216"},
}

func sysctlFile(key string) string { return "/proc/sys/" + strings.ReplaceAll(key, ".", "/") }

func readSysctl(key string) string {
	b, _ := os.ReadFile(sysctlFile(key))
	return strings.TrimSpace(string(b))
}

func writeSysctl(key, value string) error {
	return os.WriteFile(sysctlFile(key), []byte(value), 0o644)
}

// planTuning decides what lineSysctl needs: it returns the keys to set
// now and updates keep, the values sysctlPath holds for the next boot
// (it starts as what that file holds already). cur reads a running value.
func planTuning(cur func(string) string, bbrOK bool, keep map[string]string) []string {
	var set []string
	for _, s := range lineSysctl {
		v := cur(s.key)
		switch s.key {
		case "net.core.default_qdisc", "net.ipv4.tcp_congestion_control":
			if !bbrOK {
				continue
			}
		default: // buffer limits: only ever raised
			want, _ := strconv.Atoi(s.value)
			if n, err := strconv.Atoi(v); err == nil && n > want {
				delete(keep, s.key) // someone else raised it further: theirs to keep
				continue
			}
		}
		if v != s.value {
			set = append(set, s.key)
		}
		// Keep it for the next boot even when it is in effect already: it
		// may only last until then (set by hand, or by a line since removed).
		keep[s.key] = s.value
	}
	return set
}

// applyTuning sets lineSysctl where it is not in effect yet and keeps it in
// sysctlPath for the next boot. It returns a summary.
func applyTuning() string {
	keep := map[string]string{}
	if b, err := os.ReadFile(sysctlPath); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
				keep[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	hasBBR := func() bool {
		return slices.Contains(strings.Fields(readSysctl("net.ipv4.tcp_available_congestion_control")), "bbr")
	}
	if !hasBBR() {
		_ = exec.Command("modprobe", "tcp_bbr").Run()
	}
	bbrOK, bbr, failed := hasBBR(), "", false
	if !bbrOK {
		bbr = "内核没有 BBR（需要 4.9 以上的内核）"
	}
	for _, key := range planTuning(readSysctl, bbrOK, keep) {
		if err := writeSysctl(key, keep[key]); err != nil {
			failed = true
			delete(keep, key) // read-only here (OpenVZ, LXC): no use at boot either
		}
	}
	if len(keep) == 0 {
		_ = os.Remove(sysctlPath)
	} else {
		var b strings.Builder
		b.WriteString("# nettest 线路（docs/07）：BBR 和 UDP 缓冲区。卸载线路时会删除这个文件。\n")
		for _, s := range lineSysctl {
			if v, ok := keep[s.key]; ok {
				fmt.Fprintf(&b, "%s = %s\n", s.key, v)
			}
		}
		if err := os.MkdirAll(filepath.Dir(sysctlPath), 0o755); err == nil {
			_ = os.WriteFile(sysctlPath, []byte(b.String()), 0o644)
		}
	}
	switch {
	case bbr != "":
		return bbr
	case readSysctl("net.ipv4.tcp_congestion_control") == "bbr":
		return "已开启（拥塞控制 bbr）"
	case failed:
		return "无法修改内核参数（OpenVZ、LXC 这类容器通常由宿主机决定），跳过"
	}
	return "没有开启（当前拥塞控制 " + readSysctl("net.ipv4.tcp_congestion_control") + "）"
}

// ---- firewall ----

// fwRule is a port this tool opened in the host firewall.
type fwRule struct {
	Tool  string `json:"tool"` // ufw or firewalld
	Port  int    `json:"port"`
	Proto string `json:"proto"` // tcp or udp
}

func (r fwRule) spec() string { return strconv.Itoa(r.Port) + "/" + r.Proto }

// cmdC runs a command in the C locale (ufw translates its output).
func cmdC(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	return cmd.CombinedOutput()
}

// activeFirewall names the firewall manager in use, if any.
func activeFirewall() string {
	if _, err := exec.LookPath("ufw"); err == nil {
		if out, err := cmdC("ufw", "status"); err == nil && strings.Contains(string(out), "Status: active") {
			return "ufw"
		}
	}
	if _, err := exec.LookPath("firewall-cmd"); err == nil {
		if out, err := cmdC("firewall-cmd", "--state"); err == nil && strings.TrimSpace(string(out)) == "running" {
			return "firewalld"
		}
	}
	return ""
}

func (r fwRule) isOpen() bool {
	switch r.Tool {
	case "ufw":
		out, _ := cmdC("ufw", "status")
		sc := bufio.NewScanner(strings.NewReader(string(out)))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 && (f[0] == r.spec() || f[0] == strconv.Itoa(r.Port)) && f[1] == "ALLOW" {
				return true
			}
		}
	case "firewalld":
		_, err := cmdC("firewall-cmd", "--permanent", "--query-port="+r.spec())
		return err == nil
	}
	return false
}

func (r fwRule) open() error {
	switch r.Tool {
	case "ufw":
		return runCmd("ufw", "allow", r.spec())
	case "firewalld":
		if err := runCmd("firewall-cmd", "--permanent", "--add-port="+r.spec()); err != nil {
			return err
		}
		return runCmd("firewall-cmd", "--add-port="+r.spec())
	}
	return nil
}

func (r fwRule) close() error {
	switch r.Tool {
	case "ufw":
		return runCmd("ufw", "delete", "allow", r.spec())
	case "firewalld":
		_ = runCmd("firewall-cmd", "--remove-port="+r.spec())
		return runCmd("firewall-cmd", "--permanent", "--remove-port="+r.spec())
	}
	return nil
}

// wantedPorts lists the ports the lines of this machine listen on.
func (st *lineState) wantedPorts() []fwRule {
	var want []fwRule
	addAll := func(ls []line.Listener) {
		for _, o := range ls {
			if o.TCP {
				want = append(want, fwRule{Port: o.Port, Proto: "tcp"})
			}
			if o.UDP {
				want = append(want, fwRule{Port: o.Port, Proto: "udp"})
			}
		}
	}
	if l := st.Landing; l != nil {
		addAll(l.Endpoint().Listeners())
	}
	for _, r := range st.Relays {
		addAll(r.listeners())
	}
	addAll(gostListeners())
	return want
}

// syncFirewall opens the line ports in ufw or firewalld and closes the
// ones it opened before that are no longer used. Ports that were open
// already are left alone (and never closed). It returns messages.
func syncFirewall(st *lineState) []string {
	var notes, opened, closed []string
	want := st.wantedPorts()
	wanted := func(r fwRule) bool {
		return slices.ContainsFunc(want, func(w fwRule) bool { return w.Port == r.Port && w.Proto == r.Proto })
	}
	kept := st.Firewall[:0]
	for _, r := range st.Firewall {
		if wanted(r) {
			kept = append(kept, r)
			continue
		}
		if err := r.close(); err != nil {
			notes = append(notes, fmt.Sprintf("防火墙: %s 关闭 %s 失败: %v", r.Tool, r.spec(), err))
			continue
		}
		closed = append(closed, r.spec())
	}
	st.Firewall = kept
	if len(closed) > 0 {
		notes = append(notes, "防火墙: 已关闭不再使用的 "+strings.Join(closed, " "))
	}
	tool := activeFirewall()
	if tool == "" {
		if hint := iptablesHint(want); hint != "" {
			notes = append(notes, hint)
		}
		return notes
	}
	for _, w := range want {
		if slices.ContainsFunc(st.Firewall, func(r fwRule) bool { return r.Port == w.Port && r.Proto == w.Proto }) {
			continue
		}
		w.Tool = tool
		if w.isOpen() {
			continue
		}
		if err := w.open(); err != nil {
			notes = append(notes, fmt.Sprintf("防火墙: %s 放行 %s 失败: %v", tool, w.spec(), err))
			continue
		}
		st.Firewall = append(st.Firewall, w)
		opened = append(opened, w.spec())
	}
	if len(opened) > 0 {
		notes = append(notes, "防火墙: "+tool+" 已放行 "+strings.Join(opened, " "))
	}
	return notes
}

// iptablesHint warns when plain iptables rejects new ports (common on
// Oracle Cloud images); this tool does not edit raw iptables rules.
func iptablesHint(want []fwRule) string {
	if len(want) == 0 {
		return ""
	}
	if _, err := exec.LookPath("iptables"); err != nil {
		return ""
	}
	out, err := cmdC("iptables", "-S", "INPUT")
	if err != nil {
		return ""
	}
	blocks := false
	for _, l := range strings.Split(string(out), "\n") {
		if l == "-P INPUT DROP" || strings.HasPrefix(l, "-A INPUT") && (strings.HasSuffix(l, "-j DROP") || strings.Contains(l, "-j REJECT")) {
			blocks = true
		}
	}
	if !blocks {
		return ""
	}
	var cmds []string
	for _, w := range want {
		cmds = append(cmds, fmt.Sprintf("iptables -I INPUT -p %s --dport %d -j ACCEPT", w.Proto, w.Port))
	}
	return "防火墙: iptables 的 INPUT 链有拦截规则，连不上时请放行（并按系统的方式保存，例如 netfilter-persistent save）: " + strings.Join(cmds, "; ")
}
