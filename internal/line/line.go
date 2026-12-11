// Package line builds the proxy line of docs/07. The landing runs sing-box
// with VLESS + Vision + REALITY on a TCP port and Hysteria2 on the UDP port
// of the same number, plus the extra protocols the user picks (extra.go),
// each on a port of its own; a relay forwards those ports; a client gets
// share links and a mihomo (Clash Verge Rev) configuration.
package line

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Defaults of a new landing (docs/07 section 3).
const (
	DefaultPort = 443
	DefaultSNI  = "www.microsoft.com"
)

// Landing is a landing's settings and keys, kept in its state file.
type Landing struct {
	Name       string  `json:"name"`
	Addr       string  `json:"addr"` // address that relays and clients connect to
	Port       int     `json:"port"` // TCP: REALITY, UDP: Hysteria2
	SNI        string  `json:"sni"`  // REALITY server name: the borrowed site
	Dest       string  `json:"dest"` // REALITY handshake target, host:port
	HY2SNI     string  `json:"hy2_sni,omitempty"`
	TCPOnly    bool    `json:"tcp_only,omitempty"`
	UUID       string  `json:"uuid"`
	PrivateKey string  `json:"private_key"`
	PublicKey  string  `json:"public_key"`
	ShortID    string  `json:"short_id"`
	Password   string  `json:"hy2_password,omitempty"`
	CertSHA256 string  `json:"cert_sha256,omitempty"` // of the self-signed certificate (Hysteria2 and TLS extras)
	Extras     []Extra `json:"extras,omitempty"`      // extra protocols, each on its own port
}

// Endpoint is what a client needs to use a landing, directly or through a
// relay (then Host and Port are the relay's). A line code carries one
// from the landing to the relays; the short JSON names keep it short.
type Endpoint struct {
	Name       string  `json:"m"`
	Host       string  `json:"h"`
	Port       int     `json:"p"`
	UUID       string  `json:"u"`
	PublicKey  string  `json:"k"`
	ShortID    string  `json:"s"`
	SNI        string  `json:"n"`
	Password   string  `json:"w,omitempty"` // Hysteria2; empty when the line is TCP only
	HY2SNI     string  `json:"c,omitempty"` // empty: the same as SNI
	CertSHA256 string  `json:"f,omitempty"`
	Extras     []Extra `json:"x,omitempty"` // extra protocols (extra.go)
	XPass      string  `json:"y,omitempty"` // their password; set when there are extras
}

// Endpoint returns the landing's endpoint for direct connections.
func (l Landing) Endpoint() Endpoint {
	e := Endpoint{
		Name: l.Name, Host: l.Addr, Port: l.Port, UUID: l.UUID,
		PublicKey: l.PublicKey, ShortID: l.ShortID, SNI: l.SNI,
	}
	if !l.TCPOnly {
		e.Password = l.Password
	}
	if len(l.Extras) > 0 {
		e.Extras, e.XPass = slices.Clone(l.Extras), l.Password
	}
	if e.needsCert() {
		e.CertSHA256 = l.CertSHA256
		if l.HY2SNI != l.SNI {
			e.HY2SNI = l.HY2SNI
		}
	}
	return e
}

// HasHY2 reports whether the line offers Hysteria2.
func (e Endpoint) HasHY2() bool { return e.Password != "" }

// HY2ServerName is the server name of the Hysteria2 certificate.
func (e Endpoint) HY2ServerName() string {
	if e.HY2SNI != "" {
		return e.HY2SNI
	}
	return e.SNI
}

// Via returns the endpoint as reached through a relay.
// Extra protocols keep their ports: see WithExtraPort.
func (e Endpoint) Via(name, host string, port int) Endpoint {
	e.Name, e.Host, e.Port = name, host, port
	e.Extras = slices.Clone(e.Extras)
	return e
}

var (
	uuidRe     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	shortIDRe  = regexp.MustCompile(`^([0-9a-f]{2}){0,8}$`)
	passwordRe = regexp.MustCompile(`^[A-Za-z0-9._~-]{8,128}$`)
	sha256Re   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Validate checks every field, so that the values can go into links,
// YAML and JSON without surprises.
func (e Endpoint) Validate() error {
	if err := ValidateName(e.Name); err != nil {
		return err
	}
	if !ValidHost(e.Host) {
		return fmt.Errorf("地址 %q 无效", e.Host)
	}
	if e.Port < 1 || e.Port > 65535 {
		return fmt.Errorf("端口 %d 无效", e.Port)
	}
	if !uuidRe.MatchString(e.UUID) {
		return errors.New("UUID 无效")
	}
	if !validKey(e.PublicKey) {
		return errors.New("REALITY 公钥无效")
	}
	if !shortIDRe.MatchString(e.ShortID) {
		return errors.New("REALITY short id 无效")
	}
	if !ValidHostname(e.SNI) {
		return fmt.Errorf("REALITY 伪装域名 %q 无效", e.SNI)
	}
	if err := e.validateExtras(); err != nil {
		return err
	}
	if e.Password != "" && !passwordRe.MatchString(e.Password) {
		return errors.New("Hysteria2 密码无效")
	}
	if !e.needsCert() {
		if e.HY2SNI != "" || e.CertSHA256 != "" {
			return errors.New("缺少 Hysteria2 密码")
		}
		return nil
	}
	if e.HY2SNI != "" && !ValidHostname(e.HY2SNI) {
		return fmt.Errorf("证书域名 %q 无效", e.HY2SNI)
	}
	if !sha256Re.MatchString(e.CertSHA256) {
		return errors.New("证书指纹无效")
	}
	return nil
}

// Equal reports whether two endpoints are the same line.
func (e Endpoint) Equal(o Endpoint) bool { return e.Code() == o.Code() }

// codePrefix starts a line code; the digit is the format version.
const codePrefix = "nl1:"

// Code encodes the endpoint as a line code: one shell-safe word.
func (e Endpoint) Code() string {
	b, err := json.Marshal(e)
	if err != nil {
		panic(err) // plain strings and ints
	}
	return codePrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseCode decodes and validates a line code. Whitespace inside is
// ignored: terminals may wrap a long code.
func ParseCode(s string) (Endpoint, error) {
	var e Endpoint
	s = strings.Join(strings.Fields(s), "")
	if !strings.HasPrefix(s, codePrefix) {
		return e, errors.New("线路码应以 " + codePrefix + " 开头（在落地机上运行 nettest-probe line links 可以再看一次）")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s[len(codePrefix):], "="))
	if err != nil {
		return e, errors.New("线路码不完整，请重新复制")
	}
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&e); err != nil {
		return e, errors.New("线路码不完整，请重新复制")
	}
	if err := e.Validate(); err != nil {
		return e, fmt.Errorf("线路码无效: %w", err)
	}
	return e, nil
}

// Validate checks a landing's settings and keys.
func (l Landing) Validate() error {
	if err := l.Endpoint().Validate(); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(l.Dest)
	if err != nil || !ValidHost(host) || port == "" || port == "0" {
		return fmt.Errorf("REALITY 握手目标 %q 应为 主机:端口", l.Dest)
	}
	pub, err := RealityPublicKey(l.PrivateKey)
	if err != nil || pub != l.PublicKey {
		return errors.New("REALITY 私钥和公钥不匹配")
	}
	if (!l.TCPOnly || len(l.Extras) > 0) && l.Password == "" {
		return errors.New("缺少密码")
	}
	return nil
}

// ValidateName checks a node name: what clients show for the line.
func ValidateName(n string) error {
	if n == "" {
		return errors.New("名称不能为空")
	}
	if !utf8.ValidString(n) || utf8.RuneCountInString(n) > 40 {
		return errors.New("名称最长 40 个字")
	}
	for _, r := range n {
		if unicode.IsControl(r) || r == ',' {
			return fmt.Errorf("名称 %q 不能包含逗号或控制字符", n)
		}
	}
	return nil
}

// ValidHost accepts an IP address (without zone) or a host name.
func ValidHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	return ValidHostname(h)
}

// ValidHostname accepts a DNS name of letters, digits and hyphens.
func ValidHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	labels := strings.Split(strings.TrimSuffix(h, "."), ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	// An all-numeric last label would be read as an IPv4 address.
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}

func validKey(k string) bool {
	b, err := base64.RawURLEncoding.DecodeString(k)
	return err == nil && len(b) == 32
}

// NewKeys gives the landing a new UUID, REALITY key pair, short id and
// Hysteria2 password.
func (l *Landing) NewKeys() error {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = u[6]&0x0f | 0x40 // version 4
	u[8] = u[8]&0x3f | 0x80 // RFC 4122 variant
	l.UUID = fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])

	var k [32]byte
	_, _ = rand.Read(k[:])
	k[0] &= 248 // clamp, as sing-box generate reality-keypair does
	k[31] = k[31]&127 | 64
	l.PrivateKey = base64.RawURLEncoding.EncodeToString(k[:])
	pub, err := RealityPublicKey(l.PrivateKey)
	if err != nil {
		return err
	}
	l.PublicKey = pub
	l.ShortID = randHex(4)
	l.Password = randHex(16)
	return nil
}

// RealityPublicKey derives the X25519 public key of a REALITY private key.
func RealityPublicKey(priv string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(priv)
	if err != nil || len(b) != 32 {
		return "", errors.New("REALITY 私钥无效")
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// ValidatePassword checks a password the user chose. It is limited to
// characters that need no escaping in share links and YAML.
func ValidatePassword(p string) error {
	if !passwordRe.MatchString(p) {
		return errors.New("密码要 8–128 位，只能用英文字母、数字和 . _ ~ -")
	}
	return nil
}

// ValidUUID reports whether u is a lowercase UUID as VLESS uses it.
func ValidUUID(u string) bool { return uuidRe.MatchString(u) }

// PasswordUUID maps a password to the VLESS user ID the way Xray maps a
// non-UUID id: a version 5 UUID with the all-zero namespace. One password
// then serves both protocols.
func PasswordUUID(p string) string {
	h := sha1.New()
	h.Write(make([]byte, 16)) // namespace: the nil UUID
	h.Write([]byte(p))
	u := h.Sum(nil)[:16]
	u[6] = u[6]&0x0f | 0x50 // version 5
	u[8] = u[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewCertificate makes the self-signed Hysteria2 certificate for name
// (ECDSA P-256, valid for ten years) and returns it and its key as PEM.
// Clients pin it by its SHA-256 instead of trusting a CA.
func NewCertificate(name string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}

// CertSHA256 returns the hex SHA-256 of the first certificate in PEM data:
// the value of mihomo's fingerprint and of pinSHA256 in hysteria2 links.
func CertSHA256(certPEM []byte) (string, error) {
	for {
		var b *pem.Block
		b, certPEM = pem.Decode(certPEM)
		if b == nil {
			return "", errors.New("证书文件里没有证书")
		}
		if b.Type == "CERTIFICATE" {
			if _, err := x509.ParseCertificate(b.Bytes); err != nil {
				return "", err
			}
			sum := sha256.Sum256(b.Bytes)
			return hex.EncodeToString(sum[:]), nil
		}
	}
}
