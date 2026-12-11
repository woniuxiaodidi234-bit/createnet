package line

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Proxy names in clients.
func (e Endpoint) hy2Name() string     { return e.Name + " Hysteria2" }
func (e Endpoint) realityName() string { return e.Name + " REALITY" }

func (e Endpoint) hostPort() string { return net.JoinHostPort(e.Host, strconv.Itoa(e.Port)) }

// VLESSLink is the vless:// share link (VLESS + Vision + REALITY), in the
// format v2rayN, Shadowrocket and most clients import.
func (e Endpoint) VLESSLink() string {
	q := url.Values{}
	q.Set("encryption", "none")
	q.Set("flow", "xtls-rprx-vision")
	q.Set("security", "reality")
	q.Set("sni", e.SNI)
	q.Set("fp", "chrome")
	q.Set("pbk", e.PublicKey)
	q.Set("sid", e.ShortID)
	q.Set("type", "tcp")
	q.Set("headerType", "none")
	u := url.URL{Scheme: "vless", User: url.User(e.UUID), Host: e.hostPort(), RawQuery: q.Encode(), Fragment: e.realityName()}
	return u.String()
}

// HY2Link is the hysteria2:// share link. The certificate is self-signed,
// so the link turns off CA checks (insecure=1) and pins it instead;
// clients that ignore pinSHA256 then connect unchecked. The pin is plain
// lowercase hex, the form of the Hysteria URI docs; clients that also
// take "AB:CD:..." strip the colons anyway.
func (e Endpoint) HY2Link() string {
	if !e.HasHY2() {
		return ""
	}
	q := url.Values{}
	q.Set("sni", e.HY2ServerName())
	q.Set("insecure", "1")
	q.Set("pinSHA256", e.CertSHA256)
	u := url.URL{Scheme: "hysteria2", User: url.User(e.Password), Host: e.hostPort(), Path: "/", RawQuery: q.Encode(), Fragment: e.hy2Name()}
	return u.String()
}

// Links lists every share link of the endpoint: Hysteria2, REALITY, then
// the extra protocols.
func (e Endpoint) Links() []string {
	var out []string
	if l := e.HY2Link(); l != "" {
		out = append(out, l)
	}
	out = append(out, e.VLESSLink())
	for _, x := range e.Extras {
		out = append(out, e.ExtraLink(x))
	}
	return out
}

// q quotes a YAML scalar. JSON strings are valid YAML double-quoted
// scalars, which keeps names with spaces or CJK characters intact.
func q(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// ClashConfig is a complete mihomo configuration for Clash Verge Rev and
// other mihomo clients (Windows, macOS, Linux). It decides nothing for
// the user (docs/07 section 5): every line and protocol is a node of one
// group, 节点选择, where the user picks; the client's own mode switch
// picks between 规则 (LAN and mainland China direct, the rest through
// the node) and 全局 (everything through the node).
func ClashConfig(eps []Endpoint, now time.Time) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	// Proxy names must be unique.
	eps = append([]Endpoint(nil), eps...)
	seen := map[string]int{}
	names := make([]string, len(eps))
	v6 := false
	for i := range eps {
		if n := seen[eps[i].Name]; n > 0 {
			seen[eps[i].Name]++
			eps[i].Name = fmt.Sprintf("%s-%d", eps[i].Name, n+1)
		} else {
			seen[eps[i].Name] = 1
		}
		names[i] = eps[i].Name
		if a, err := netip.ParseAddr(eps[i].Host); err == nil && a.Is6() {
			v6 = true
		}
	}
	w("# nettest 线路客户端配置（Clash Verge Rev / mihomo，Windows 和 macOS 通用）")
	w("# 线路: %s；生成于 %s", strings.Join(names, "、"), now.UTC().Format("2006-01-02 15:04 UTC"))
	w("#")
	w("# 用法：Clash Verge Rev →「订阅」→「新建」→ 类型选 Local → 选择这个文件，然后启用它；")
	w("# 再到「设置」里打开「虚拟网卡模式」（TUN），游戏这类不认系统代理的程序才会进代理。")
	w("#")
	w("# 怎么走由你决定：")
	w("#   线路和协议：「代理」页的「节点选择」，每条线路的 Hysteria2（UDP）和 REALITY（TCP）各是一个节点，选哪个走哪个。")
	w("#   模式：首页的「规则」= 绕过局域网和中国大陆（国内直连，其余走选中的节点）；")
	w("#         「全局」= 全部走选中的节点（国内也走代理）；「直连」= 不走代理。")
	w("# 这个文件里有线路密码，不要发给别人。")
	w("")
	w("mixed-port: 7897")
	w("allow-lan: false")
	w("mode: rule")
	w("log-level: warning")
	w("ipv6: %t", v6)
	w("unified-delay: true")
	w("tcp-concurrent: true")
	w("profile:")
	w("  store-selected: true")
	w("  store-fake-ip: true")
	w("")
	w("tun:")
	w("  enable: true")
	w("  stack: mixed")
	w("  auto-route: true")
	w("  auto-detect-interface: true")
	w("  dns-hijack:")
	w("    - any:53")
	w("    - tcp://any:53")
	w("")
	w("dns:")
	w("  enable: true")
	w("  ipv6: false")
	w("  enhanced-mode: fake-ip")
	w("  fake-ip-range: 198.18.0.1/16")
	w("  fake-ip-filter:")
	for _, f := range []string{"*.lan", "*.local", "+.msftconnecttest.com", "+.msftncsi.com",
		"time.*.com", "ntp.*.com", "+.pool.ntp.org", "+.stun.*.*", "+.stun.*.*.*", "localhost.ptlogin2.qq.com"} {
		w("    - %s", q(f))
	}
	w("  default-nameserver:")
	w("    - 223.5.5.5")
	w("    - 119.29.29.29")
	w("  nameserver:")
	w("    - https://223.5.5.5/dns-query")
	w("    - https://doh.pub/dns-query")
	w("")
	w("proxies:")
	var nodes []string // in line order: Hysteria2, REALITY, then the extras
	for _, e := range eps {
		if e.HasHY2() {
			nodes = append(nodes, e.hy2Name())
			w("  - name: %s", q(e.hy2Name()))
			w("    type: hysteria2")
			w("    server: %s", q(e.Host))
			w("    port: %d", e.Port)
			w("    password: %s", q(e.Password))
			w("    sni: %s", q(e.HY2ServerName()))
			w("    fingerprint: %s # 自签名证书的 SHA-256，代替 CA 校验", q(e.CertSHA256))
			w("    alpn:")
			w("      - h3")
		}
		nodes = append(nodes, e.realityName())
		w("  - name: %s", q(e.realityName()))
		w("    type: vless")
		w("    server: %s", q(e.Host))
		w("    port: %d", e.Port)
		w("    uuid: %s", q(e.UUID))
		w("    network: tcp")
		w("    tls: true")
		w("    udp: true")
		w("    packet-encoding: xudp")
		w("    flow: xtls-rprx-vision")
		w("    servername: %s", q(e.SNI))
		w("    client-fingerprint: chrome")
		w("    reality-opts:")
		w("      public-key: %s", q(e.PublicKey))
		w("      short-id: %s", q(e.ShortID))
		// Chrome offers X25519MLKEM768; without it the hello no longer
		// looks like Chrome. sing-box 1.14 servers accept it.
		w("      support-x25519mlkem768: true")
		for _, x := range e.Extras {
			nodes = append(nodes, e.ExtraName(x.Proto))
			e.clashExtra(w, x)
		}
	}
	w("")
	w("proxy-groups:")
	group := func(name string, proxies []string) {
		w("  - name: %s", name)
		w("    type: select")
		w("    proxies:")
		for _, p := range proxies {
			w("      - %s", q(p))
		}
	}
	group("节点选择", append(nodes, "DIRECT"))
	// 全局 mode uses the group named GLOBAL. mihomo's own GLOBAL starts
	// on DIRECT, so switching to 全局 would quietly stop proxying: this
	// one starts on the node picked in 节点选择 and still lists every node.
	group("GLOBAL", append(append([]string{"节点选择"}, nodes...), "DIRECT"))
	w("")
	w("# 「规则」模式按下面的顺序匹配；「全局」模式不看规则。")
	w("rules:")
	w("  # 局域网直连")
	for _, c := range []string{"IP-CIDR,10.0.0.0/8", "IP-CIDR,172.16.0.0/12", "IP-CIDR,192.168.0.0/16",
		"IP-CIDR,100.64.0.0/10", "IP-CIDR,169.254.0.0/16", "IP-CIDR,127.0.0.0/8",
		"IP-CIDR6,fc00::/7", "IP-CIDR6,fe80::/10", "IP-CIDR6,::1/128"} {
		w("  - %s", q(c+",DIRECT,no-resolve"))
	}
	w("  - %s", q("DOMAIN-SUFFIX,local,DIRECT"))
	w("  # 中国大陆直连（GeoSite/GeoIP 数据 Clash Verge Rev 自带）；国内也想走代理就切到「全局」，")
	w("  # 或者删掉这两行")
	w("  - %s", q("GEOSITE,cn,DIRECT"))
	w("  - %s", q("GEOIP,CN,DIRECT,no-resolve"))
	w("  # 其余全部走「节点选择」里选中的节点")
	w("  - %s", q("MATCH,节点选择"))
	return b.String()
}
