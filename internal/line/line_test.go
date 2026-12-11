package line

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"regexp"
	"strings"
	"testing"
	"time"
)

func testLanding(t *testing.T) Landing {
	t.Helper()
	l := Landing{Name: "测试 落地", Addr: "198.51.100.7", Port: 443, SNI: DefaultSNI, Dest: DefaultSNI + ":443", HY2SNI: DefaultSNI}
	if err := l.NewKeys(); err != nil {
		t.Fatal(err)
	}
	certPEM, _, err := NewCertificate(l.SNI)
	if err != nil {
		t.Fatal(err)
	}
	if l.CertSHA256, err = CertSHA256(certPEM); err != nil {
		t.Fatal(err)
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("new landing invalid: %v", err)
	}
	return l
}

func TestNewKeys(t *testing.T) {
	l := testLanding(t)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(l.UUID) {
		t.Errorf("uuid %q is not a version 4 UUID", l.UUID)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(l.ShortID) || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(l.Password) {
		t.Errorf("short id %q / password %q", l.ShortID, l.Password)
	}
	priv, _ := base64.RawURLEncoding.DecodeString(l.PrivateKey)
	if len(priv) != 32 || priv[0]&7 != 0 || priv[31]&0xc0 != 0x40 {
		t.Errorf("private key not clamped: %x", priv)
	}
	m := Landing{}
	if err := m.NewKeys(); err != nil {
		t.Fatal(err)
	}
	if m.UUID == l.UUID || m.PrivateKey == l.PrivateKey || m.Password == l.Password {
		t.Error("keys repeat")
	}
}

// The pair printed by "sing-box generate reality-keypair" (1.14.8).
func TestRealityPublicKey(t *testing.T) {
	pub, err := RealityPublicKey("8NEWSCGwKPepqt2N4xhU7Q5RjtIOx2oFASZdinqZV0w")
	if err != nil || pub != "JMkVCbfEZxoeO1Dzq9Itjs9HXszp8iiUMxWx9uprLQs" {
		t.Fatalf("public key %q, %v", pub, err)
	}
	for _, bad := range []string{"", "abc", base64.RawURLEncoding.EncodeToString(make([]byte, 31))} {
		if _, err := RealityPublicKey(bad); err == nil {
			t.Errorf("RealityPublicKey(%q) accepted", bad)
		}
	}
}

func TestLandingValidate(t *testing.T) {
	good := testLanding(t)
	for name, change := range map[string]func(*Landing){
		"key mismatch":  func(l *Landing) { l.PublicKey = "JMkVCbfEZxoeO1Dzq9Itjs9HXszp8iiUMxWx9uprLQs" },
		"no dest port":  func(l *Landing) { l.Dest = "www.microsoft.com" },
		"bad dest host": func(l *Landing) { l.Dest = "bad host:443" },
		"no password":   func(l *Landing) { l.Password = "" },
		"bad port":      func(l *Landing) { l.Port = 70000 },
	} {
		l := good
		change(&l)
		if err := l.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tcp := good
	tcp.TCPOnly, tcp.Password, tcp.CertSHA256 = true, "", ""
	if err := tcp.Validate(); err != nil {
		t.Errorf("TCP-only landing: %v", err)
	}
	if e := tcp.Endpoint(); e.HasHY2() || e.HY2SNI != "" || e.CertSHA256 != "" {
		t.Errorf("TCP-only endpoint has Hysteria2: %+v", e)
	}
}

func TestCode(t *testing.T) {
	l := testLanding(t)
	l.HY2SNI = "www.bing.com"
	e := l.Endpoint()
	code := e.Code()
	if !strings.HasPrefix(code, "nl1:") || strings.ContainsAny(code, " '\"$`\\|&;<>()") {
		t.Fatalf("code %q is not one shell word", code)
	}
	got, err := ParseCode(code)
	if err != nil || !got.Equal(e) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	// Wrapped by a terminal.
	if got, err := ParseCode("  " + code[:50] + "\n" + code[50:] + " \n"); err != nil || !got.Equal(e) {
		t.Fatalf("wrapped code: %v", err)
	}
	// Same server names are not repeated in the code.
	l.HY2SNI = l.SNI
	if e := l.Endpoint(); e.HY2SNI != "" || e.HY2ServerName() != l.SNI {
		t.Errorf("hy2 sni %q", e.HY2SNI)
	}

	tamper := func(change func(m map[string]any)) string {
		b, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code, "nl1:"))
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		change(m)
		b, _ = json.Marshal(m)
		return "nl1:" + base64.RawURLEncoding.EncodeToString(b)
	}
	for name, bad := range map[string]string{
		"prefix":    strings.TrimPrefix(code, "nl1:"),
		"truncated": code[:len(code)-20],
		"garbage":   "nl1:!!!",
		"sni":       tamper(func(m map[string]any) { m["n"] = "www.example.com\n- x" }),
		"host":      tamper(func(m map[string]any) { m["h"] = "1.2.3.4\"" }),
		"name":      tamper(func(m map[string]any) { m["m"] = "a,b" }),
		"uuid":      tamper(func(m map[string]any) { m["u"] = "not-a-uuid" }),
		"password":  tamper(func(m map[string]any) { m["w"] = "short" }),
		"pin":       tamper(func(m map[string]any) { m["f"] = "abc" }),
		"no pass":   tamper(func(m map[string]any) { delete(m, "w") }),
		"port":      tamper(func(m map[string]any) { m["p"] = 0 }),
	} {
		if _, err := ParseCode(bad); err == nil {
			t.Errorf("%s: bad code accepted", name)
		}
	}
	// Fields added by a later version are ignored.
	if _, err := ParseCode(tamper(func(m map[string]any) { m["zz"] = "new" })); err != nil {
		t.Errorf("unknown field: %v", err)
	}
}

func TestValidHostname(t *testing.T) {
	for _, h := range []string{"www.microsoft.com", "a-b.example", "localhost", "example.com."} {
		if !ValidHostname(h) {
			t.Errorf("%q rejected", h)
		}
	}
	for _, h := range []string{"", "1.2.3.4", "-a.com", "a_b.com", "a..b", "a b", "例子.com", strings.Repeat("a", 64) + ".com"} {
		if ValidHostname(h) {
			t.Errorf("%q accepted", h)
		}
	}
	if !ValidHost("2001:db8::1") || ValidHost("fe80::1%eth0") || !ValidHost("1.2.3.4") {
		t.Error("ValidHost IP handling")
	}
}

func TestValidateName(t *testing.T) {
	for _, n := range []string{"jp-home", "日本 家宽", "a.b_c (1)"} {
		if err := ValidateName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "a,b", "a\nb", "a\x00", strings.Repeat("长", 41), "\xff"} {
		if ValidateName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestCertificate(t *testing.T) {
	certPEM, keyPEM, err := NewCertificate("www.bing.com")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode(certPEM)
	cert, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != "www.bing.com" || cert.VerifyHostname("www.bing.com") != nil {
		t.Errorf("certificate names: %v %v", cert.Subject, cert.DNSNames)
	}
	if life := cert.NotAfter.Sub(time.Now()); life < 9*365*24*time.Hour {
		t.Errorf("certificate valid for only %v", life)
	}
	kb, _ := pem.Decode(keyPEM)
	key, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !key.(*ecdsa.PrivateKey).PublicKey.Equal(cert.PublicKey) {
		t.Error("key does not match certificate")
	}
	sum := sha256.Sum256(b.Bytes)
	// A key block before the certificate is skipped.
	got, err := CertSHA256(append(append([]byte{}, keyPEM...), certPEM...))
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Errorf("CertSHA256 = %q, %v", got, err)
	}
	if _, err := CertSHA256(keyPEM); err == nil {
		t.Error("CertSHA256 accepted a file without a certificate")
	}
}

func TestPassword(t *testing.T) {
	// Same mapping as Xray's "xray uuid -i example" (UUIDv5, nil namespace).
	if got := PasswordUUID("example"); got != "feb54431-301b-52bb-a6dd-e1e93e81bb9e" {
		t.Fatalf("PasswordUUID(example) = %s", got)
	}
	if got := PasswordUUID("my-Pass.word_1"); got != "7d5c7e2e-bfb8-5598-a201-aa5a820ef79a" || !ValidUUID(got) {
		t.Fatalf("PasswordUUID = %s", got)
	}
	for _, p := range []string{"abcdefgh", "my-Pass.word_1", "a~b.c_d-e"} {
		if err := ValidatePassword(p); err != nil {
			t.Errorf("ValidatePassword(%q): %v", p, err)
		}
	}
	for _, p := range []string{"", "short", "has space1", "中文密码中文密码", "a@b:c/d#e", strings.Repeat("a", 129)} {
		if ValidatePassword(p) == nil {
			t.Errorf("ValidatePassword(%q) accepted", p)
		}
	}
	if ValidUUID("FEB54431-301B-52BB-A6DD-E1E93E81BB9E") || ValidUUID("x") {
		t.Error("ValidUUID accepted a bad UUID")
	}
}
