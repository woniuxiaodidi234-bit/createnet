//go:build linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// The iptables mode (docs/07 section 3.2) forwards in the kernel, as the
// old natcfg.sh did: DNAT to the landing and MASQUERADE. The rules live in
// chains of their own, so nothing else in iptables is touched, and a
// service (line nat-run) sets them up, follows a landing domain whose
// address changes, and takes them away when the last such line goes.

const (
	natPre  = "NETTEST-PRE"  // nat table, from PREROUTING
	natPost = "NETTEST-POST" // nat table, from POSTROUTING
	natFwd  = "NETTEST-FWD"  // filter table, from FORWARD
)

// natJumps are the jumps into the chains.
var natJumps = [][2]string{{"nat", "PREROUTING:" + natPre}, {"nat", "POSTROUTING:" + natPost}, {"filter", "FORWARD:" + natFwd}}

// natRule is one forwarded port of the iptables mode.
type natRule struct {
	Proto  string // tcp or udp
	Port   int    // local port
	IP     netip.Addr
	Target int // port on the landing
}

// natUsable checks that the iptables mode can work here for a landing.
func natUsable(host string) error {
	for _, c := range []string{"iptables", "iptables-restore"} {
		if _, err := exec.LookPath(c); err != nil {
			return errors.New("没有 iptables 命令：请先安装（Debian/Ubuntu: apt install iptables），或者用 --mode forward")
		}
	}
	if a, err := netip.ParseAddr(host); err == nil && a.Unmap().Is6() {
		return errors.New("iptables 方式只支持 IPv4 的落地，请用 --mode forward")
	}
	return nil
}

// natScript is the iptables-restore --noflush input that fills the
// chains. Declaring a chain empties it, and each table changes at once.
func natScript(rules []natRule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*nat\n:%s - [0:0]\n:%s - [0:0]\n", natPre, natPost)
	for _, r := range rules {
		// Only packets to this machine's own addresses: traffic that a
		// router or containers send through it keeps its destination.
		fmt.Fprintf(&b, "-A %s -p %s -m addrtype --dst-type LOCAL --dport %d -j DNAT --to-destination %s\n",
			natPre, r.Proto, r.Port, net.JoinHostPort(r.IP.String(), strconv.Itoa(r.Target)))
		fmt.Fprintf(&b, "-A %s -p %s -d %s --dport %d -m conntrack --ctstate DNAT -j MASQUERADE\n", natPost, r.Proto, r.IP, r.Target)
	}
	fmt.Fprintf(&b, "COMMIT\n*filter\n:%s - [0:0]\n", natFwd)
	for _, r := range rules {
		fmt.Fprintf(&b, "-A %s -p %s -d %s --dport %d -m conntrack --ctstate DNAT -j ACCEPT\n", natFwd, r.Proto, r.IP, r.Target)
		fmt.Fprintf(&b, "-A %s -p %s -s %s --sport %d -m conntrack --ctstate DNAT -j ACCEPT\n", natFwd, r.Proto, r.IP, r.Target)
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// resolveIPv4 gives the landing's IPv4 address.
func resolveIPv4(ctx context.Context, host string) (netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		if a = a.Unmap(); !a.Is4() {
			return netip.Addr{}, errors.New("不是 IPv4 地址")
		}
		return a, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(ips) == 0 {
		return netip.Addr{}, errors.New("没有 IPv4 地址")
	}
	return ips[0].Unmap(), nil
}

// natRules lists the rules of the iptables lines. A landing whose domain
// does not resolve now keeps its last address (cache).
func natRules(ctx context.Context, rs []relayLine, cache map[string]netip.Addr) []natRule {
	var out []natRule
	for _, r := range rs {
		if r.mode() != line.ModeIPTables {
			continue
		}
		ip, err := resolveIPv4(ctx, r.Landing.Host)
		if err != nil {
			var ok bool
			if ip, ok = cache[r.Landing.Host]; !ok {
				log.Printf("解析落地 %s 失败，暂时跳过: %v", r.Landing.Host, err)
				continue
			}
		}
		cache[r.Landing.Host] = ip
		for _, p := range r.ports() {
			if p.TCP {
				out = append(out, natRule{Proto: "tcp", Port: p.Port, IP: ip, Target: p.Target})
			}
			if p.UDP {
				out = append(out, natRule{Proto: "udp", Port: p.Port, IP: ip, Target: p.Target})
			}
		}
	}
	return out
}

// natApply fills the chains, adds the jumps that are missing and turns on
// IPv4 forwarding.
func natApply(rules []natRule) error {
	c := exec.Command("iptables-restore", "--noflush")
	c.Stdin = strings.NewReader(natScript(rules))
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("iptables-restore: %v %s", err, strings.TrimSpace(string(out)))
	}
	for _, j := range natJumps {
		chain, target, _ := strings.Cut(j[1], ":")
		if exec.Command("iptables", "-t", j[0], "-C", chain, "-j", target).Run() == nil {
			continue
		}
		if out, err := exec.Command("iptables", "-t", j[0], "-I", chain, "1", "-j", target).CombinedOutput(); err != nil {
			return fmt.Errorf("iptables -I %s: %v %s", chain, err, strings.TrimSpace(string(out)))
		}
	}
	if len(rules) > 0 {
		if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0o644); err != nil {
			return fmt.Errorf("打开 IPv4 转发失败: %w", err)
		}
	}
	return nil
}

// natClear removes the jumps and the chains.
func natClear() {
	for _, j := range natJumps {
		chain, target, _ := strings.Cut(j[1], ":")
		for range 10 {
			if exec.Command("iptables", "-t", j[0], "-D", chain, "-j", target).Run() != nil {
				break
			}
		}
		_ = exec.Command("iptables", "-t", j[0], "-F", target).Run()
		_ = exec.Command("iptables", "-t", j[0], "-X", target).Run()
	}
}

func usesNAT(rs []relayLine) bool {
	return slices.ContainsFunc(rs, func(r relayLine) bool { return r.mode() == line.ModeIPTables })
}

// cmdLineNATRun is the service of the iptables mode. Every minute it
// rewrites the chains from state.json (which also repairs them after a
// firewall reload) and follows landing domains. On stop it removes them
// only when no line uses the mode any more: a restart then replaces them
// without a gap.
func cmdLineNATRun(args []string) error {
	if _, err := parse(flag.NewFlagSet("line nat-run", flag.ContinueOnError), args, ""); err != nil {
		return err
	}
	if err := natUsable(""); err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()
	cache := map[string]netip.Addr{}
	var applied []natRule
	first := true
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if st, err := loadLineState(); err != nil {
			log.Printf("读取 %s 失败: %v", lineStatePath(), err)
		} else {
			want := natRules(ctx, st.Relays, cache)
			if err := natApply(want); err != nil {
				log.Print(err)
			} else if first || !slices.Equal(want, applied) {
				log.Printf("iptables 转发: %d 条规则", len(want))
				applied, first = want, false
			}
		}
		select {
		case <-ctx.Done():
			if st, err := loadLineState(); err != nil || !usesNAT(st.Relays) {
				natClear()
				log.Print("已删除 iptables 转发规则")
			}
			return nil
		case <-tick.C:
		}
	}
}
