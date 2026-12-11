package line

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// testExtras gives the test landing every extra protocol.
func testExtras(t *testing.T) Landing {
	t.Helper()
	l := testLanding(t)
	l.Extras = []Extra{
		{Proto: ProtoTUIC, Port: 8443},
		{Proto: ProtoSS, Port: 8444},
		{Proto: ProtoVMessWS, Port: 8445, Path: "/abcdef123456"},
		{Proto: ProtoVLESSWSTLS, Port: 8446, Path: "/0123456789ab"},
		{Proto: ProtoTrojan, Port: 8447},
		{Proto: ProtoSocks, Port: 8448},
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("landing with extras: %v", err)
	}
	return l
}

func TestParseExtras(t *testing.T) {
	got, err := ParseExtras(" TUIC=21003, ss trojan ")
	if err != nil || len(got) != 3 || got[0] != (Extra{Proto: ProtoTUIC, Port: 21003}) || got[1].Port != 0 || got[2].Proto != ProtoTrojan {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseExtras("none"); err != nil || got != nil {
		t.Fatalf("none: %v %v", got, err)
	}
	for _, bad := range []string{"wireguard", "ss=0", "ss=70000", "ss=x", "ss,ss"} {
		if _, err := ParseExtras(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestExtrasValidate(t *testing.T) {
	l := testExtras(t)
	ep := l.Endpoint()
	if len(ep.Extras) != 6 || ep.XPass != l.Password || ep.CertSHA256 == "" {
		t.Fatalf("endpoint: %+v", ep)
	}
	// The code carries the extras.
	back, err := ParseCode(ep.Code())
	if err != nil || !back.Equal(ep) || len(back.Extras) != 6 {
		t.Fatalf("code round trip: %v", err)
	}
	// Old codes (no extras) still parse.
	plain := testLanding(t).Endpoint()
	if back, err := ParseCode(plain.Code()); err != nil || len(back.Extras) != 0 {
		t.Fatalf("plain code: %v", err)
	}

	bad := func(name string, f func(*Landing)) {
		m := testExtras(t)
		m.Extras = append([]Extra(nil), m.Extras...)
		f(&m)
		if m.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	bad("TCP clash with REALITY", func(m *Landing) { m.Extras[1].Port = m.Port })   // ss TCP on 443
	bad("UDP clash with Hysteria2", func(m *Landing) { m.Extras[0].Port = m.Port }) // tuic UDP on 443
	bad("two extras on one port", func(m *Landing) { m.Extras[4].Port = 8446 })     // trojan and vless-ws both TCP
	bad("unknown protocol", func(m *Landing) { m.Extras[0].Proto = "wireguard" })   //
	bad("ws without path", func(m *Landing) { m.Extras[2].Path = "" })              //
	bad("path on a non-ws protocol", func(m *Landing) { m.Extras[1].Path = "/x" })  //
	bad("bad path", func(m *Landing) { m.Extras[2].Path = "/a b" })                 //
	bad("no password", func(m *Landing) { m.Password = "" })                        //

	// TUIC (UDP) may share the REALITY port when Hysteria2 is off.
	m := testExtras(t)
	m.TCPOnly = true
	m.Extras[0].Port = m.Port
	if err := m.Validate(); err != nil {
		t.Errorf("TUIC on the REALITY port without Hysteria2: %v", err)
	}
	// TCP only plus a TLS extra still pins the certificate.
	if e := m.Endpoint(); e.Password != "" || e.CertSHA256 == "" || e.XPass == "" {
		t.Errorf("TCP-only endpoint with extras: %+v", e)
	}
	// TCP only and no TLS extra: no certificate.
	m.Extras = []Extra{{Proto: ProtoSS, Port: 8444}}
	if e := m.Endpoint(); e.CertSHA256 != "" || e.Validate() != nil {
		t.Errorf("no certificate expected: %+v", e)
	}
}

func TestExtraVia(t *testing.T) {
	ep := testExtras(t).Endpoint()
	r := ep.Via("经 香港", "203.0.113.9", 30001).WithExtraPort(ProtoSS, 30002)
	if x, _ := r.Extra(ProtoSS); x.Port != 30002 || r.Host != "203.0.113.9" {
		t.Fatalf("relay endpoint: %+v", r)
	}
	if x, _ := ep.Extra(ProtoSS); x.Port != 8444 {
		t.Fatal("WithExtraPort changed the original endpoint")
	}
	ls := r.Listeners()
	if len(ls) != 7 || ls[0] != (Listener{Proto: "reality", Port: 30001, TCP: true, UDP: true}) || ls[2] != (Listener{Proto: ProtoSS, Port: 30002, TCP: true, UDP: true}) {
		t.Fatalf("listeners: %+v", ls)
	}
}

func TestExtraLinks(t *testing.T) {
	l := testExtras(t)
	ep := l.Endpoint()
	links := ep.Links()
	if len(links) != 8 || !strings.HasPrefix(links[0], "hysteria2://") || !strings.HasPrefix(links[1], "vless://") {
		t.Fatalf("links: %v", links)
	}
	byScheme := map[string]*url.URL{}
	for _, s := range links[2:] {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		byScheme[u.Scheme] = u
	}
	if u := byScheme["tuic"]; u.User.Username() != l.UUID || u.Port() != "8443" || u.Query().Get("allow_insecure") != "1" {
		t.Errorf("tuic: %s", u)
	} else if p, _ := u.User.Password(); p != l.Password {
		t.Errorf("tuic password %q", p)
	}
	if u := byScheme["ss"]; u.User.Username() != SSMethod {
		t.Errorf("ss: %s", u)
	} else if p, _ := u.User.Password(); p != SSKey(l.Password) {
		t.Errorf("ss key %q", p)
	}
	if k, err := base64.StdEncoding.DecodeString(SSKey(l.Password)); err != nil || len(k) != 16 {
		t.Errorf("ss key is not 16 bytes: %v", err)
	}
	vm := strings.TrimPrefix(links[4], "vmess://")
	var v map[string]string
	if b, err := base64.StdEncoding.DecodeString(vm); err != nil || json.Unmarshal(b, &v) != nil ||
		v["id"] != l.UUID || v["net"] != "ws" || v["path"] != "/abcdef123456" || v["port"] != "8445" || v["add"] != l.Addr {
		t.Errorf("vmess: %v", v)
	}
	if u := byScheme["vless"]; u.Query().Get("type") != "ws" || u.Query().Get("security") != "tls" || u.Query().Get("path") != "/0123456789ab" {
		t.Errorf("vless ws: %s", u)
	}
	if u := byScheme["trojan"]; u.User.Username() != l.Password || u.Query().Get("sni") != l.certName() {
		t.Errorf("trojan: %s", u)
	}
	if u := byScheme["socks"]; u.Port() != "8448" {
		t.Errorf("socks: %s", u)
	} else if b, _ := base64.StdEncoding.DecodeString(u.User.Username()); string(b) != SocksUser+":"+l.Password {
		t.Errorf("socks user %q", b)
	}
}

func TestExtraClashAndSingBox(t *testing.T) {
	l := testExtras(t)
	y := ClashConfig([]Endpoint{l.Endpoint()}, time.Now())
	for _, want := range []string{
		"    type: tuic\n", "    type: ss\n    server:", "    cipher: " + SSMethod, "    type: vmess\n", "    type: trojan\n", "    type: socks5\n",
		`      - "测试 落地 TUIC"`, `      - "测试 落地 Socks5"`, `    fingerprint: "` + l.CertSHA256 + `"`,
	} {
		if !strings.Contains(y, want) {
			t.Errorf("clash config lacks %q", want)
		}
	}
	if strings.Count(y, "  - name: ") != 8+2 { // 8 proxies, 2 groups
		t.Errorf("proxy count: %d", strings.Count(y, "  - name: "))
	}

	b, err := l.SingBoxConfig("::", "/c.crt", "/c.key")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil || len(cfg.Inbounds) != 8 {
		t.Fatalf("inbounds: %s", b)
	}
	types := ""
	for _, in := range cfg.Inbounds {
		types += in["type"].(string) + " "
	}
	if types != "vless hysteria2 tuic shadowsocks vmess vless trojan socks " {
		t.Errorf("inbound types: %s", types)
	}
}

func TestRelayed(t *testing.T) {
	e := testExtras(t).Endpoint()
	r := e.Via("经 hk", "198.51.100.7", 30000).Relayed(map[string]int{ProtoTUIC: 30001, ProtoTrojan: 30002}, false)
	if len(r.Extras) != 2 || r.Extras[0].Port != 30001 || r.Extras[1].Port != 30002 || r.XPass == "" || r.Password == "" {
		t.Fatalf("%+v", r)
	}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(e.Extras) != 6 || e.Extras[0].Port == 30001 {
		t.Fatal("Relayed changed the original")
	}
	// TCP only: no Hysteria2 and no TUIC; Trojan keeps the certificate.
	r = e.Relayed(map[string]int{ProtoTUIC: 30001, ProtoTrojan: 30002}, true)
	if len(r.Extras) != 1 || r.Extras[0].Proto != ProtoTrojan || r.Password != "" || r.CertSHA256 == "" || r.Validate() != nil {
		t.Fatalf("tcp only: %+v %v", r, r.Validate())
	}
	// Nothing that needs a certificate or the password is left.
	r = e.Relayed(nil, true)
	if len(r.Extras) != 0 || r.XPass != "" || r.CertSHA256 != "" || r.HY2SNI != "" || r.Validate() != nil {
		t.Fatalf("bare: %+v %v", r, r.Validate())
	}
}

func TestParseExtrasAll(t *testing.T) {
	got, err := ParseExtras("ALL")
	if err != nil || len(got) != len(ExtraInfos) || got[0].Port != 0 {
		t.Fatal(got, err)
	}
}
