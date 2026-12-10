package line

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestVLESSLink(t *testing.T) {
	e := testLanding(t).Endpoint()
	u, err := url.Parse(e.VLESSLink())
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "vless" || u.User.Username() != e.UUID || u.Host != "198.51.100.7:443" || u.Fragment != "测试 落地 REALITY" {
		t.Errorf("link %s", u)
	}
	want := map[string]string{"encryption": "none", "flow": "xtls-rprx-vision", "security": "reality", "sni": DefaultSNI,
		"fp": "chrome", "pbk": e.PublicKey, "sid": e.ShortID, "type": "tcp", "headerType": "none"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if strings.Contains(e.VLESSLink(), " ") {
		t.Error("unescaped space in link")
	}
	e = e.Via("经 中转", "2001:db8::5", 20443)
	if u, _ := url.Parse(e.VLESSLink()); u.Host != "[2001:db8::5]:20443" || u.Fragment != "经 中转 REALITY" {
		t.Errorf("relay link %s", u)
	}
}

func TestHY2Link(t *testing.T) {
	l := testLanding(t)
	e := l.Endpoint()
	u, err := url.Parse(e.HY2Link())
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	pin := q.Get("pinSHA256")
	if u.Scheme != "hysteria2" || u.User.Username() != e.Password || u.Host != "198.51.100.7:443" ||
		q.Get("sni") != DefaultSNI || q.Get("insecure") != "1" || u.Fragment != "测试 落地 Hysteria2" {
		t.Errorf("link %s", u)
	}
	if len(pin) != 64 || pin != e.CertSHA256 || strings.ToLower(pin) != pin {
		t.Errorf("pinSHA256 %q for %s", pin, e.CertSHA256)
	}
	l.TCPOnly = true
	if link := l.Endpoint().HY2Link(); link != "" {
		t.Errorf("TCP-only line has a hysteria2 link: %s", link)
	}
}

func TestClashConfig(t *testing.T) {
	l := testLanding(t)
	a := l.Endpoint().Via("香港 中转", "198.51.100.9", 20443)
	b := a // same name twice: must be renamed
	l.TCPOnly = true
	c := l.Endpoint().Via("tcp-only", "2001:db8::5", 443)
	y := ClashConfig([]Endpoint{a, b, c}, time.Unix(1_800_000_000, 0))
	for _, want := range []string{
		"mixed-port: 7897\n", "ipv6: true\n", "  enable: true\n  stack: mixed\n", "enhanced-mode: fake-ip\n",
		`  - name: "香港 中转 Hysteria2"` + "\n    type: hysteria2\n    server: \"198.51.100.9\"\n    port: 20443\n    password: \"" + a.Password + "\"\n",
		`    fingerprint: "` + a.CertSHA256 + `"`,
		`  - name: "香港 中转-2 REALITY"`,
		`  - name: "tcp-only REALITY"`,
		"    flow: xtls-rprx-vision\n    servername: \"www.microsoft.com\"\n    client-fingerprint: chrome\n    reality-opts:\n      public-key: \"" + a.PublicKey + "\"\n      short-id: \"" + a.ShortID + "\"\n      support-x25519mlkem768: true\n",
		// One group, every line and protocol in line order: the user picks.
		"  - name: 节点选择\n    type: select\n    proxies:\n      - \"香港 中转 Hysteria2\"\n      - \"香港 中转 REALITY\"\n" +
			"      - \"香港 中转-2 Hysteria2\"\n      - \"香港 中转-2 REALITY\"\n      - \"tcp-only REALITY\"\n      - \"DIRECT\"\n",
		// 全局 mode starts on the picked node, not on DIRECT.
		"  - name: GLOBAL\n    type: select\n    proxies:\n      - \"节点选择\"\n      - \"香港 中转 Hysteria2\"\n",
		`  - "GEOIP,CN,DIRECT,no-resolve"` + "\n" + `  # 其余全部走「节点选择」里选中的节点` + "\n" + `  - "MATCH,节点选择"` + "\n",
		"2027-01-15 08:00 UTC",
	} {
		if !strings.Contains(y, want) {
			t.Errorf("config lacks %q", want)
		}
	}
	if strings.Contains(y, `"tcp-only Hysteria2"`) {
		t.Error("TCP-only line got a Hysteria2 proxy")
	}
	if strings.Count(y, "type: hysteria2") != 2 || strings.Count(y, "type: vless") != 3 {
		t.Error("proxy count")
	}
	if strings.Contains(y, "PROCESS-NAME") || strings.Count(y, "type: select") != 2 {
		t.Error("the config routes by itself instead of leaving the choice to the user")
	}
	if strings.Contains(y, "\t") {
		t.Error("tab in YAML")
	}
	if y4 := ClashConfig([]Endpoint{a}, time.Now()); !strings.Contains(y4, "ipv6: false\n") {
		t.Error("IPv4-only config enables IPv6")
	}
}
