package line

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Extra protocols a landing can offer besides VLESS + REALITY and
// Hysteria2 (docs/07 section 1.1): those of the old v2ray and GOST
// scripts, and TUIC. Each one has a port of its own.
const (
	ProtoTUIC       = "tuic"
	ProtoSS         = "ss"
	ProtoVMessWS    = "vmess-ws"
	ProtoVLESSWSTLS = "vless-ws-tls"
	ProtoTrojan     = "trojan"
	ProtoSocks      = "socks"
)

// ExtraInfo describes an extra protocol.
type ExtraInfo struct {
	Proto string
	Title string // shown in prompts and output
	Short string // node name suffix in clients
	Desc  string
	TCP   bool // listens on TCP
	UDP   bool // listens on UDP
	TLS   bool // uses the landing's self-signed certificate
	WS    bool // WebSocket transport: has a path
	// Direct only: relays do not pass it on (plain text; and a Socks5
	// client would send UDP to the address the server names, past the
	// relay).
	Direct bool
}

// ExtraInfos lists the extra protocols in prompt order.
var ExtraInfos = []ExtraInfo{
	{Proto: ProtoTUIC, Title: "TUIC v5（UDP）", Short: "TUIC", UDP: true, TLS: true,
		Desc: "和 Hysteria2 一样基于 QUIC，适合游戏，可以作为 Hysteria2 的备选"},
	{Proto: ProtoSS, Title: "Shadowsocks 2022（TCP+UDP）", Short: "SS", TCP: true, UDP: true,
		Desc: "最轻最快、客户端最多；没有伪装，容易被识别是代理"},
	{Proto: ProtoVMessWS, Title: "VMess + WebSocket（TCP）", Short: "VMess", TCP: true, WS: true,
		Desc: "老 v2ray 脚本的默认协议；不加 TLS，容易被识别；也是中转 ws 隧道的入口"},
	{Proto: ProtoVLESSWSTLS, Title: "VLESS + WebSocket + TLS（TCP）", Short: "VLESS-WS", TCP: true, TLS: true, WS: true,
		Desc: "TLS 用自签名证书；也是中转 wss 隧道的入口"},
	{Proto: ProtoTrojan, Title: "Trojan（TLS，TCP）", Short: "Trojan", TCP: true, TLS: true,
		Desc: "TLS 用自签名证书；也是中转 tls 隧道的入口"},
	{Proto: ProtoSocks, Title: "Socks5（TCP，用户名密码）", Short: "Socks5", TCP: true, Direct: true,
		Desc: "明文不加密，只建议测试或在内网用；只能直连落地，中转不转发它"},
}

// ExtraInfoOf returns the description of an extra protocol.
func ExtraInfoOf(proto string) (ExtraInfo, bool) {
	i := slices.IndexFunc(ExtraInfos, func(x ExtraInfo) bool { return x.Proto == proto })
	if i < 0 {
		return ExtraInfo{}, false
	}
	return ExtraInfos[i], true
}

// Extra is one extra protocol of a landing: what listens where.
type Extra struct {
	Proto string `json:"t"`
	Port  int    `json:"p"`
	Path  string `json:"a,omitempty"` // WebSocket path
}

// SocksUser is the user name of the Socks5 inbound.
const SocksUser = "nettest"

// SSMethod is the Shadowsocks cipher.
const SSMethod = "2022-blake3-aes-128-gcm"

// SSKey derives the Shadowsocks 2022 key (16 bytes, base64) from the
// landing's password, so one password serves every protocol.
func SSKey(password string) string {
	sum := sha256.Sum256([]byte("nettest-ss2022:" + password))
	return base64.StdEncoding.EncodeToString(sum[:16])
}

var wsPathRe = regexp.MustCompile(`^/[A-Za-z0-9._~-]{1,64}$`)

// NewWSPath makes a random WebSocket path.
func NewWSPath() string { return "/" + randHex(6) }

// ParseExtras parses a list like "tuic=21003,ss,trojan" (port optional:
// 0 means "pick one"). "none" or "" is the empty list, "all" every one.
func ParseExtras(s string) ([]Extra, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "none" {
		return nil, nil
	}
	if s == "all" {
		var out []Extra
		for _, x := range ExtraInfos {
			out = append(out, Extra{Proto: x.Proto})
		}
		return out, nil
	}
	var out []Extra
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		name, port, hasPort := strings.Cut(f, "=")
		if _, ok := ExtraInfoOf(name); !ok {
			var names []string
			for _, x := range ExtraInfos {
				names = append(names, x.Proto)
			}
			return nil, fmt.Errorf("没有协议 %q，可以用: %s", name, strings.Join(names, " "))
		}
		e := Extra{Proto: name}
		if hasPort {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("%s 的端口 %q 无效", name, port)
			}
			e.Port = n
		}
		if slices.ContainsFunc(out, func(o Extra) bool { return o.Proto == e.Proto }) {
			return nil, fmt.Errorf("协议 %s 写了两次", name)
		}
		out = append(out, e)
	}
	return out, nil
}

// Listener is one port a line listens on.
type Listener struct {
	Proto    string // "reality", "hysteria2" or an extra protocol
	Port     int
	TCP, UDP bool
}

// Listeners lists every port of the endpoint and the networks on it;
// the main port carries REALITY (TCP) and, with Hysteria2, UDP.
func (e Endpoint) Listeners() []Listener {
	ls := []Listener{{Proto: "reality", Port: e.Port, TCP: true, UDP: e.HasHY2()}}
	for _, x := range e.Extras {
		info, _ := ExtraInfoOf(x.Proto)
		ls = append(ls, Listener{Proto: x.Proto, Port: x.Port, TCP: info.TCP, UDP: info.UDP})
	}
	return ls
}

// HasExtra reports whether the endpoint offers an extra protocol.
func (e Endpoint) HasExtra(proto string) bool {
	return slices.ContainsFunc(e.Extras, func(x Extra) bool { return x.Proto == proto })
}

// Extra returns the endpoint's extra protocol.
func (e Endpoint) Extra(proto string) (Extra, bool) {
	i := slices.IndexFunc(e.Extras, func(x Extra) bool { return x.Proto == proto })
	if i < 0 {
		return Extra{}, false
	}
	return e.Extras[i], true
}

// WithExtraPort returns the endpoint with an extra protocol on another
// port (as a relay forwards it).
func (e Endpoint) WithExtraPort(proto string, port int) Endpoint {
	e.Extras = slices.Clone(e.Extras)
	for i := range e.Extras {
		if e.Extras[i].Proto == proto {
			e.Extras[i].Port = port
		}
	}
	return e
}

// needsCert reports whether something uses the self-signed certificate.
func (e Endpoint) needsCert() bool {
	if e.HasHY2() {
		return true
	}
	for _, x := range e.Extras {
		if info, _ := ExtraInfoOf(x.Proto); info.TLS {
			return true
		}
	}
	return false
}

// validateExtras checks the extra protocols and that no two listeners
// share a port on the same network.
func (e Endpoint) validateExtras() error {
	for _, x := range e.Extras {
		info, ok := ExtraInfoOf(x.Proto)
		if !ok {
			return fmt.Errorf("不认识的协议 %q（程序版本太旧？）", x.Proto)
		}
		if x.Port < 1 || x.Port > 65535 {
			return fmt.Errorf("%s 的端口 %d 无效", info.Title, x.Port)
		}
		if info.WS != (x.Path != "") || (x.Path != "" && !wsPathRe.MatchString(x.Path)) {
			return fmt.Errorf("%s 的路径 %q 无效", info.Title, x.Path)
		}
	}
	type key struct {
		udp  bool
		port int
	}
	used := map[key]string{}
	for _, l := range e.Listeners() {
		for _, udp := range []bool{false, true} {
			if (udp && !l.UDP) || (!udp && !l.TCP) {
				continue
			}
			k := key{udp, l.Port}
			if other, ok := used[k]; ok && other != l.Proto {
				net := "TCP"
				if udp {
					net = "UDP"
				}
				return fmt.Errorf("%s 和 %s 都用了 %s %d 端口", protoTitle(other), protoTitle(l.Proto), net, l.Port)
			}
			used[k] = l.Proto
		}
	}
	if len(e.Extras) > 0 && !passwordRe.MatchString(e.XPass) {
		return errors.New("其他协议的密码无效")
	}
	if len(e.Extras) == 0 && e.XPass != "" {
		return errors.New("没有其他协议却有它们的密码")
	}
	return nil
}

// protoTitle names a listener's protocol for messages.
func protoTitle(p string) string {
	switch p {
	case "reality":
		return "VLESS+REALITY"
	case "hysteria2":
		return "Hysteria2"
	}
	if info, ok := ExtraInfoOf(p); ok {
		return info.Title
	}
	return p
}

// ExtraName is the client node name of an extra protocol.
func (e Endpoint) ExtraName(proto string) string {
	info, _ := ExtraInfoOf(proto)
	return e.Name + " " + info.Short
}

func (e Endpoint) extraHostPort(x Extra) string {
	return net.JoinHostPort(e.Host, strconv.Itoa(x.Port))
}

// ExtraLink is the share link of an extra protocol, in the formats
// v2rayN, Shadowrocket and NekoBox import. The self-signed certificate
// needs "allow insecure" in links; the Clash config pins it instead.
func (e Endpoint) ExtraLink(x Extra) string {
	name := e.ExtraName(x.Proto)
	cert := e.HY2ServerName()
	switch x.Proto {
	case ProtoTUIC:
		q := url.Values{}
		q.Set("congestion_control", "bbr")
		q.Set("alpn", "h3")
		q.Set("sni", cert)
		q.Set("allow_insecure", "1")
		q.Set("udp_relay_mode", "native")
		u := url.URL{Scheme: "tuic", User: url.UserPassword(e.UUID, e.XPass), Host: e.extraHostPort(x), RawQuery: q.Encode(), Fragment: name}
		return u.String()
	case ProtoSS:
		// SIP022: AEAD-2022 user info is percent-encoded, not base64.
		u := url.URL{Scheme: "ss", User: url.UserPassword(SSMethod, SSKey(e.XPass)), Host: e.extraHostPort(x), Fragment: name}
		return u.String()
	case ProtoVMessWS:
		v := map[string]string{
			"v": "2", "ps": name, "add": e.Host, "port": strconv.Itoa(x.Port), "id": e.UUID, "aid": "0",
			"scy": "auto", "net": "ws", "type": "none", "host": "", "path": x.Path, "tls": "",
		}
		b, _ := json.Marshal(v)
		return "vmess://" + base64.StdEncoding.EncodeToString(b)
	case ProtoVLESSWSTLS:
		q := url.Values{}
		q.Set("encryption", "none")
		q.Set("security", "tls")
		q.Set("sni", cert)
		q.Set("fp", "chrome")
		q.Set("allowInsecure", "1")
		q.Set("type", "ws")
		q.Set("path", x.Path)
		q.Set("host", cert)
		u := url.URL{Scheme: "vless", User: url.User(e.UUID), Host: e.extraHostPort(x), RawQuery: q.Encode(), Fragment: name}
		return u.String()
	case ProtoTrojan:
		q := url.Values{}
		q.Set("security", "tls")
		q.Set("sni", cert)
		q.Set("allowInsecure", "1")
		q.Set("type", "tcp")
		u := url.URL{Scheme: "trojan", User: url.User(e.XPass), Host: e.extraHostPort(x), RawQuery: q.Encode(), Fragment: name}
		return u.String()
	case ProtoSocks:
		user := base64.StdEncoding.EncodeToString([]byte(SocksUser + ":" + e.XPass))
		u := url.URL{Scheme: "socks", User: url.User(user), Host: e.extraHostPort(x), Fragment: name}
		return u.String()
	}
	return ""
}

// clashExtra writes the mihomo proxy of an extra protocol.
func (e Endpoint) clashExtra(w func(string, ...any), x Extra) {
	cert := e.HY2ServerName()
	w("  - name: %s", q(e.ExtraName(x.Proto)))
	switch x.Proto {
	case ProtoTUIC:
		w("    type: tuic")
	case ProtoSS:
		w("    type: ss")
	case ProtoVMessWS:
		w("    type: vmess")
	case ProtoVLESSWSTLS:
		w("    type: vless")
	case ProtoTrojan:
		w("    type: trojan")
	case ProtoSocks:
		w("    type: socks5")
	}
	w("    server: %s", q(e.Host))
	w("    port: %d", x.Port)
	switch x.Proto {
	case ProtoTUIC:
		w("    uuid: %s", q(e.UUID))
		w("    password: %s", q(e.XPass))
		w("    alpn:")
		w("      - h3")
		w("    congestion-controller: bbr")
		w("    udp-relay-mode: native")
	case ProtoSS:
		w("    cipher: %s", SSMethod)
		w("    password: %s", q(SSKey(e.XPass)))
		w("    udp: true")
	case ProtoVMessWS:
		w("    uuid: %s", q(e.UUID))
		w("    alterId: 0")
		w("    cipher: auto")
		w("    udp: true")
		w("    network: ws")
		w("    ws-opts:")
		w("      path: %s", q(x.Path))
	case ProtoVLESSWSTLS:
		w("    uuid: %s", q(e.UUID))
		w("    udp: true")
		w("    tls: true")
		w("    client-fingerprint: chrome")
		w("    network: ws")
		w("    ws-opts:")
		w("      path: %s", q(x.Path))
		w("      headers:")
		w("        Host: %s", q(cert))
	case ProtoTrojan:
		w("    password: %s", q(e.XPass))
		w("    udp: true")
		w("    client-fingerprint: chrome")
	case ProtoSocks:
		w("    username: %s", SocksUser)
		w("    password: %s", q(e.XPass))
		w("    udp: false # Socks5 的 UDP 每次换一个随机端口，过不了防火墙")
	}
	if info, _ := ExtraInfoOf(x.Proto); info.TLS {
		if x.Proto == ProtoTUIC {
			w("    sni: %s", q(cert))
		} else {
			w("    servername: %s", q(cert))
		}
		w("    fingerprint: %s # 自签名证书的 SHA-256，代替 CA 校验", q(e.CertSHA256))
	}
}

// singBoxExtra is the sing-box inbound of an extra protocol.
func (l Landing) singBoxExtra(x Extra, listen, certPath, keyPath string) map[string]any {
	in := map[string]any{"tag": x.Proto, "listen": listen, "listen_port": x.Port}
	tls := map[string]any{"enabled": true, "server_name": l.certName(),
		"certificate_path": certPath, "key_path": keyPath}
	switch x.Proto {
	case ProtoTUIC:
		in["type"] = "tuic"
		in["users"] = []map[string]string{{"name": "nettest", "uuid": l.UUID, "password": l.Password}}
		in["congestion_control"] = "bbr"
		tls["alpn"] = []string{"h3"}
		in["tls"] = tls
	case ProtoSS:
		in["type"] = "shadowsocks"
		in["method"] = SSMethod
		in["password"] = SSKey(l.Password)
	case ProtoVMessWS:
		in["type"] = "vmess"
		in["users"] = []map[string]any{{"name": "nettest", "uuid": l.UUID, "alterId": 0}}
		in["transport"] = map[string]string{"type": "ws", "path": x.Path}
	case ProtoVLESSWSTLS:
		in["type"] = "vless"
		in["users"] = []map[string]string{{"name": "nettest", "uuid": l.UUID}}
		in["transport"] = map[string]string{"type": "ws", "path": x.Path}
		in["tls"] = tls
	case ProtoTrojan:
		in["type"] = "trojan"
		in["users"] = []map[string]string{{"name": "nettest", "password": l.Password}}
		in["tls"] = tls
	case ProtoSocks:
		in["type"] = "socks"
		in["users"] = []map[string]string{{"username": SocksUser, "password": l.Password}}
	}
	return in
}

// certName is the name on the landing's self-signed certificate.
func (l Landing) certName() string {
	if l.HY2SNI != "" {
		return l.HY2SNI
	}
	return l.SNI
}

// NeedsCert reports whether the landing uses its self-signed certificate.
func (l Landing) NeedsCert() bool {
	if !l.TCPOnly {
		return true
	}
	for _, x := range l.Extras {
		if info, _ := ExtraInfoOf(x.Proto); info.TLS {
			return true
		}
	}
	return false
}

// Relayed returns the endpoint as a relay passes it on: only the extra
// protocols in ports, each on its port there; with tcpOnly also without
// Hysteria2 and the protocols that need UDP. Secrets nothing uses any
// more are left out.
func (e Endpoint) Relayed(ports map[string]int, tcpOnly bool) Endpoint {
	var xs []Extra
	for _, x := range e.Extras {
		info, _ := ExtraInfoOf(x.Proto)
		p, ok := ports[x.Proto]
		if !ok || info.Direct || (tcpOnly && !info.TCP) {
			continue
		}
		x.Port = p
		xs = append(xs, x)
	}
	e.Extras = xs
	if tcpOnly {
		e.Password = ""
	}
	if len(xs) == 0 {
		e.XPass = ""
	}
	if !e.needsCert() {
		e.CertSHA256, e.HY2SNI = "", ""
	}
	return e
}
