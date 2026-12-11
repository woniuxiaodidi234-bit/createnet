package line

import (
	"encoding/json"
	"strings"
	"testing"
)

// The nodes are the ones Multi-EasyGost's gost.sh writes for each kind.
func TestGostNodes(t *testing.T) {
	o := GostOptions{ListDir: "/root", CertFile: "/root/gost_cert/cert.pem", KeyFile: "/root/gost_cert/key.pem"}
	cases := []struct {
		raw          string
		serve, chain string
	}{
		{"nonencrypt/10000#1.2.3.4#20000", "tcp://:10000/1.2.3.4:20000 udp://:10000/1.2.3.4:20000", ""},
		{"nonencrypt/10000#2001:db8::1#20000", "tcp://:10000/[2001:db8::1]:20000 udp://:10000/[2001:db8::1]:20000", ""},
		{"encrypttls/32001#luodi.example.com#12001", "tcp://:32001 udp://:32001", "relay+tls://luodi.example.com:12001"},
		{"encrypttls/32001#luodi.example.com#12001?secure=true", "tcp://:32001 udp://:32001", "relay+tls://luodi.example.com:12001?secure=true"},
		{"encryptws/32001#1.2.3.4#12001", "tcp://:32001 udp://:32001", "relay+ws://1.2.3.4:12001"},
		{"encryptwss/32001#1.2.3.4#12001", "tcp://:32001 udp://:32001", "relay+wss://1.2.3.4:12001"},
		{"decrypttls/12001#127.0.0.1#22001", "relay+tls://:12001/127.0.0.1:22001?cert=/root/gost_cert/cert.pem&key=/root/gost_cert/key.pem", ""},
		{"decryptws/12001#127.0.0.1#22001", "relay+ws://:12001/127.0.0.1:22001", ""},
		{"decryptwss/12001#127.0.0.1#22001", "relay+wss://:12001/127.0.0.1:22001?cert=/root/gost_cert/cert.pem&key=/root/gost_cert/key.pem", ""},
		{"ss/pass1#aes-256-gcm#22001", "ss://aes-256-gcm:pass1@:22001 ssu://aes-256-gcm:pass1@:22001", ""},
		{"ss/pass1#aes-256-cfb#22001", "ss://aes-256-cfb:pass1@:22001 ssu://aes-256-cfb:pass1@:22001", ""},
		{"socks/pass1#user#1080", "socks5://user:pass1@:1080", ""},
		{"http/pass1#user#8080", "http://user:pass1@:8080", ""},
		{"peerno/10000#ips1#round", "tcp://:10000?ip=/root/ips1.txt&strategy=round udp://:10000?ip=/root/ips1.txt&strategy=round", ""},
		{"peertls/10000#ips1#random", "tcp://:10000 udp://:10000", "relay+tls://:?ip=/root/ips1.txt&strategy=random"},
		{"peerwss/10000#ips1#fifo", "tcp://:10000 udp://:10000", "relay+wss://:?ip=/root/ips1.txt&strategy=fifo"},
		{"cdnno/10000#104.16.1.1:80#cdn.example.com", "tcp://:10000/104.16.1.1:80?host=cdn.example.com udp://:10000/104.16.1.1:80?host=cdn.example.com", ""},
		{"cdnws/10000#104.16.1.1:80#cdn.example.com", "tcp://:10000 udp://:10000", "relay+ws://104.16.1.1:80?host=cdn.example.com"},
		{"cdnwss/10000#104.16.1.1:443#cdn.example.com", "tcp://:10000 udp://:10000", "relay+wss://104.16.1.1:443?host=cdn.example.com"},
	}
	for _, c := range cases {
		rs := ParseGostRaw(c.raw)
		if len(rs) != 1 || rs[0].Kind == "" {
			t.Fatalf("%s: parsed %+v", c.raw, rs)
		}
		r := rs[0]
		if r.Line() != c.raw {
			t.Errorf("%s: line %q", c.raw, r.Line())
		}
		if err := r.Check(); err != nil {
			t.Errorf("%s: check: %v", c.raw, err)
		}
		serve, chain := r.Nodes(o)
		if strings.Join(serve, " ") != c.serve || strings.Join(chain, " ") != c.chain {
			t.Errorf("%s:\n serve %v\n chain %v", c.raw, serve, chain)
		}
	}
	// Without a certificate, decryption uses GOST's own.
	r := ParseGostRaw("decrypttls/12001#127.0.0.1#22001")[0]
	if s, _ := r.Nodes(GostOptions{}); s[0] != "relay+tls://:12001/127.0.0.1:22001" {
		t.Errorf("no cert: %v", s)
	}
}

func TestGostRules(t *testing.T) {
	text := "nonencrypt/10000#1.2.3.4#20000\n\nsomething odd\nss/pw#aes-256-gcm#8388\n"
	rs := ParseGostRaw(text)
	if len(rs) != 3 || rs[1].Kind != "" || rs[1].Title() != "无法识别" {
		t.Fatalf("parsed %+v", rs)
	}
	// Lines it does not understand are kept, so numbers match the file.
	if got := GostRawText(rs); got != "nonencrypt/10000#1.2.3.4#20000\nsomething odd\nss/pw#aes-256-gcm#8388\n" {
		t.Errorf("text %q", got)
	}
	if rs[0].Port() != 10000 || !rs[0].UDP() || rs[2].Port() != 8388 || !rs[2].UDP() || rs[1].Port() != 0 {
		t.Errorf("ports %d %v %d %v", rs[0].Port(), rs[0].UDP(), rs[2].Port(), rs[2].UDP())
	}
	if r := ParseGostRaw("decrypttls/1#a.com#2")[0]; r.UDP() {
		t.Error("decryption listens on TCP only")
	}
	if r := ParseGostRaw("socks/p#u#1080")[0]; r.UDP() || r.Port() != 1080 {
		t.Error("socks5 port")
	}

	b, err := GostConfig(rs, GostOptions{ListDir: "/root"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Debug      bool
		Retries    int
		ServeNodes []string
		ChainNodes []string
		Routes     []struct{ ServeNodes, ChainNodes []string }
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.ServeNodes) != 2 || len(cfg.Routes) != 1 || cfg.Routes[0].ServeNodes[0] != "ss://aes-256-gcm:pw@:8388" {
		t.Errorf("config %s", b)
	}
	if _, err := GostConfig(ParseGostRaw("odd\n"), GostOptions{}); err == nil {
		t.Error("config without rules")
	}

	bad := []string{
		"nonencrypt/0#1.2.3.4#1",
		"nonencrypt/1#bad host#1",
		"encryptws/1#a.com#2?secure=true",
		"encrypttls/1#1.2.3.4#2?secure=true",
		"ss/pw#none#1",
		"ss/p w#aes-256-gcm#1",
		"socks/pw#us:er#1",
		"peerno/1#../x#round",
		"peerno/1#ips#sometimes",
		"cdnws/1#104.16.1.1#a.com",
		"cdnws/1#104.16.1.1:80#1.2.3.4",
	}
	for _, s := range bad {
		r := GostRule{}
		head, rest, _ := strings.Cut(s, "#")
		r.Kind, r.S, _ = strings.Cut(head, "/")
		r.D, r.P, _ = strings.Cut(rest, "#")
		if r.Check() == nil {
			t.Errorf("%s: accepted", s)
		}
	}
}

func TestGostAsset(t *testing.T) {
	for _, a := range []string{"amd64", "arm64", "arm", "386"} {
		file, url, err := GostAsset(a)
		if err != nil || !strings.HasSuffix(url, "/v"+GostVersion+"/"+file) {
			t.Errorf("%s: %s %s %v", a, file, url, err)
		}
	}
	if _, _, err := GostAsset("mips"); err == nil {
		t.Error("mips")
	}
}
