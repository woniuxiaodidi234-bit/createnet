package line

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// How a relay passes traffic to the landing (docs/07 section 3.2).
const (
	ModeForward  = "forward"  // nettest-probe's own TCP+UDP forwarding (default)
	ModeIPTables = "iptables" // kernel DNAT, as the old natcfg.sh did
	ModeWS       = "ws"       // GOST-style tunnel: VMess over WebSocket
	ModeWSS      = "wss"      // VLESS over WebSocket + TLS
	ModeTLS      = "tls"      // Trojan (TLS)
	ModeQUIC     = "quic"     // Hysteria2 (QUIC, UDP)
)

// ModeInfo describes a relay mode.
type ModeInfo struct {
	Mode  string
	Title string
	Desc  string
	Entry string // landing protocol the tunnel enters by; "" for forwarding
}

// Modes lists the relay modes in prompt order.
var Modes = []ModeInfo{
	{Mode: ModeForward, Title: "直接转发（程序自带，TCP+UDP）",
		Desc: "推荐：延迟最低，不需要额外程序；客户端到落地本来就是加密的"},
	{Mode: ModeIPTables, Title: "iptables 内核转发（和老 natcfg 脚本一样）",
		Desc: "最省 CPU；需要 iptables，OpenVZ/LXC 机器上可能不能用"},
	{Mode: ModeWS, Title: "ws 隧道（GOST 式，VMess + WebSocket）", Entry: ProtoVMessWS,
		Desc: "中转到落地再套一层 WebSocket；落地要开 VMess + WebSocket"},
	{Mode: ModeWSS, Title: "wss 隧道（GOST 式，VLESS + WebSocket + TLS）", Entry: ProtoVLESSWSTLS,
		Desc: "中转到落地再套一层 TLS 的 WebSocket；落地要开 VLESS + WebSocket + TLS"},
	{Mode: ModeTLS, Title: "tls 隧道（GOST 式，Trojan）", Entry: ProtoTrojan,
		Desc: "中转到落地再套一层 TLS；落地要开 Trojan"},
	{Mode: ModeQUIC, Title: "quic 隧道（GOST 式，Hysteria2）", Entry: "hysteria2",
		Desc: "中转到落地走 QUIC（UDP），抗丢包；落地要开 Hysteria2"},
}

// ModeInfoOf returns the description of a relay mode.
func ModeInfoOf(mode string) (ModeInfo, bool) {
	for _, m := range Modes {
		if m.Mode == mode {
			return m, true
		}
	}
	return ModeInfo{}, false
}

// IsTunnel reports whether the mode runs sing-box on the relay.
func IsTunnel(mode string) bool {
	m, ok := ModeInfoOf(mode)
	return ok && m.Entry != ""
}

// ModeUsable tells whether the landing offers what the mode needs.
func ModeUsable(mode string, landing Endpoint) error {
	m, ok := ModeInfoOf(mode)
	if !ok {
		return fmt.Errorf("没有转发方式 %q", mode)
	}
	switch {
	case m.Entry == "":
		return nil
	case m.Entry == "hysteria2":
		if !landing.HasHY2() {
			return errors.New(m.Title + " 要求落地开着 Hysteria2")
		}
	case !landing.HasExtra(m.Entry):
		info, _ := ExtraInfoOf(m.Entry)
		return fmt.Errorf("%s 要求落地开着 %s（在落地上运行 landing --extra 加上）", m.Title, info.Title)
	}
	return nil
}

// TunnelPort is one relay port carried through a tunnel to a port on
// the landing itself.
type TunnelPort struct {
	Listen, Target int
	TCP, UDP       bool
}

// Tunnel is a relay line in a tunnel mode.
type Tunnel struct {
	Mode    string
	Landing Endpoint // as the landing published it
	Ports   []TunnelPort
}

// RelayTunnelConfig is the relay's sing-box configuration for its tunnel
// lines. Each relay port is a direct inbound whose traffic is sent to
// 127.0.0.1:<landing port> through the tunnel, so it arrives at the
// landing's own inbound there: the client's protocol runs end to end
// inside the tunnel. The landing's certificate is self-signed and the
// tunnel does not check it (insecure): the protocol inside authenticates
// the landing anyway (REALITY key, pinned certificate).
func RelayTunnelConfig(listen string, tunnels []Tunnel) ([]byte, error) {
	type rule struct {
		Inbound  []string `json:"inbound"`
		Outbound string   `json:"outbound"`
	}
	var inbounds, outbounds []any
	var rules []rule
	for i, t := range tunnels {
		if err := ModeUsable(t.Mode, t.Landing); err != nil {
			return nil, err
		}
		if !IsTunnel(t.Mode) {
			return nil, fmt.Errorf("%s 不是隧道", t.Mode)
		}
		tag := "tunnel-" + strconv.Itoa(i)
		r := rule{Outbound: tag}
		for _, p := range t.Ports {
			in := map[string]any{
				"type": "direct", "tag": "in-" + strconv.Itoa(p.Listen), "listen": listen, "listen_port": p.Listen,
				"override_address": "127.0.0.1", "override_port": p.Target,
			}
			switch {
			case p.TCP && !p.UDP:
				in["network"] = "tcp"
			case p.UDP && !p.TCP:
				in["network"] = "udp"
			}
			inbounds = append(inbounds, in)
			r.Inbound = append(r.Inbound, in["tag"].(string))
		}
		rules = append(rules, r)
		outbounds = append(outbounds, tunnelOutbound(tag, t))
	}
	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})
	cfg := map[string]any{
		"log":       map[string]any{"level": "warn", "timestamp": true},
		"dns":       map[string]any{"servers": []any{map[string]string{"type": "local", "tag": "local"}}},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": map[string]any{"rules": rules, "final": "direct",
			"default_domain_resolver": map[string]string{"server": "local", "strategy": "prefer_ipv4"}},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func tunnelOutbound(tag string, t Tunnel) map[string]any {
	e := t.Landing
	cert := e.HY2ServerName()
	tls := map[string]any{"enabled": true, "server_name": cert, "insecure": true}
	out := map[string]any{"tag": tag, "server": e.Host}
	switch t.Mode {
	case ModeWS:
		x, _ := e.Extra(ProtoVMessWS)
		out["type"], out["server_port"] = "vmess", x.Port
		out["uuid"], out["security"], out["alter_id"] = e.UUID, "auto", 0
		out["packet_encoding"] = "xudp"
		out["transport"] = map[string]string{"type": "ws", "path": x.Path}
	case ModeWSS:
		x, _ := e.Extra(ProtoVLESSWSTLS)
		out["type"], out["server_port"] = "vless", x.Port
		out["uuid"], out["packet_encoding"] = e.UUID, "xudp"
		out["tls"] = tls
		out["transport"] = map[string]any{"type": "ws", "path": x.Path, "headers": map[string]string{"Host": cert}}
	case ModeTLS:
		x, _ := e.Extra(ProtoTrojan)
		out["type"], out["server_port"] = "trojan", x.Port
		out["password"] = e.XPass
		out["tls"] = tls
	case ModeQUIC:
		out["type"], out["server_port"] = "hysteria2", e.Port
		out["password"] = e.Password
		tls["alpn"] = []string{"h3"}
		out["tls"] = tls
	}
	return out
}
