package line

import (
	"encoding/json"
	"testing"
)

func TestModeUsable(t *testing.T) {
	full := testExtras(t).Endpoint()
	for _, m := range Modes {
		if err := ModeUsable(m.Mode, full); err != nil {
			t.Errorf("%s with every protocol: %v", m.Mode, err)
		}
	}
	plain := testLanding(t)
	plain.TCPOnly = true
	ep := plain.Endpoint()
	for mode, ok := range map[string]bool{ModeForward: true, ModeIPTables: true, ModeWS: false, ModeWSS: false, ModeTLS: false, ModeQUIC: false, "gost": false} {
		if err := ModeUsable(mode, ep); (err == nil) != ok {
			t.Errorf("%s on a REALITY-only landing: %v", mode, err)
		}
	}
	if IsTunnel(ModeForward) || IsTunnel(ModeIPTables) || !IsTunnel(ModeQUIC) {
		t.Error("IsTunnel")
	}
}

func TestRelayTunnelConfig(t *testing.T) {
	ep := testExtras(t).Endpoint()
	b, err := RelayTunnelConfig("::", []Tunnel{
		{Mode: ModeWSS, Landing: ep, Ports: []TunnelPort{{Listen: 30001, Target: 443, TCP: true, UDP: true}, {Listen: 30002, Target: 8443, UDP: true}}},
		{Mode: ModeQUIC, Landing: ep, Ports: []TunnelPort{{Listen: 30003, Target: 8447, TCP: true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Inbounds  []map[string]any `json:"inbounds"`
		Outbounds []map[string]any `json:"outbounds"`
		Route     struct {
			Rules []struct {
				Inbound  []string
				Outbound string
			}
		}
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Inbounds) != 3 || len(cfg.Outbounds) != 3 || len(cfg.Route.Rules) != 2 {
		t.Fatalf("config: %s", b)
	}
	in := cfg.Inbounds[0]
	if in["type"] != "direct" || in["override_address"] != "127.0.0.1" || in["override_port"] != 443.0 || in["network"] != nil {
		t.Errorf("inbound: %v", in)
	}
	if cfg.Inbounds[1]["network"] != "udp" || cfg.Inbounds[2]["network"] != "tcp" {
		t.Errorf("networks: %v %v", cfg.Inbounds[1], cfg.Inbounds[2])
	}
	x, _ := ep.Extra(ProtoVLESSWSTLS)
	if o := cfg.Outbounds[0]; o["type"] != "vless" || o["server"] != ep.Host || o["server_port"] != float64(x.Port) || o["uuid"] != ep.UUID {
		t.Errorf("wss outbound: %v", o)
	}
	if o := cfg.Outbounds[1]; o["type"] != "hysteria2" || o["server_port"] != float64(ep.Port) || o["password"] != ep.Password {
		t.Errorf("quic outbound: %v", o)
	}
	if r := cfg.Route.Rules[1]; r.Outbound != "tunnel-1" || len(r.Inbound) != 1 || r.Inbound[0] != "in-30003" {
		t.Errorf("rule: %+v", r)
	}
	// A tunnel the landing cannot take is refused.
	plain := testLanding(t).Endpoint()
	if _, err := RelayTunnelConfig("::", []Tunnel{{Mode: ModeTLS, Landing: plain}}); err == nil {
		t.Error("tls tunnel without Trojan on the landing accepted")
	}
	if _, err := RelayTunnelConfig("::", []Tunnel{{Mode: ModeForward, Landing: plain}}); err == nil {
		t.Error("forwarding accepted as a tunnel")
	}
}
