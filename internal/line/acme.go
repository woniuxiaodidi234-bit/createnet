package line

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
)

// LetsEncrypt is the ACME directory "line gost" uses by default.
const LetsEncrypt = acme.LetsEncryptURL

// CertRequest asks an ACME CA for a certificate of one domain, proving
// control with http-01 (a web server on HTTPAddr, normally ":80") or,
// when DNS is set, with dns-01.
type CertRequest struct {
	Directory  string // ACME directory, "" for Let's Encrypt
	Domain     string
	AccountKey crypto.Signer
	HTTPAddr   string
	DNS        DNSProvider
	// DNSWait waits until the TXT record is visible; nil polls the
	// system resolver for up to two minutes.
	DNSWait    func(ctx context.Context, fqdn, value string)
	HTTPClient *http.Client // nil for the default
	Log        func(string)
}

// DNSProvider creates a TXT record and returns a function removing it.
type DNSProvider interface {
	Present(ctx context.Context, fqdn, value string) (cleanup func(), err error)
}

// NewACMEKey makes an account or certificate key (ECDSA P-256).
func NewACMEKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// KeyPEM encodes a key as PKCS #8 PEM.
func KeyPEM(k crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParseKeyPEM reads a key written by KeyPEM.
func ParseKeyPEM(b []byte) (crypto.Signer, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("不是 PEM 格式的私钥")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("不支持的私钥类型")
	}
	return s, nil
}

// IssueCert runs the ACME order and returns the certificate chain and its
// new key, both PEM.
func IssueCert(ctx context.Context, r CertRequest) (certPEM, keyPEM []byte, err error) {
	logf := func(f string, a ...any) {
		if r.Log != nil {
			r.Log(fmt.Sprintf(f, a...))
		}
	}
	if net.ParseIP(r.Domain) != nil || GostCheckHost(r.Domain) != nil || !strings.Contains(r.Domain, ".") {
		return nil, nil, fmt.Errorf("%q 不是域名", r.Domain)
	}
	c := &acme.Client{Key: r.AccountKey, DirectoryURL: r.Directory, HTTPClient: r.HTTPClient, UserAgent: "nettest"}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, nil, fmt.Errorf("注册 ACME 账户失败: %w", err)
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(r.Domain))
	if err != nil {
		return nil, nil, fmt.Errorf("创建证书订单失败: %w", err)
	}
	for _, u := range order.AuthzURLs {
		z, err := c.GetAuthorization(ctx, u)
		if err != nil {
			return nil, nil, err
		}
		if z.Status == acme.StatusValid {
			continue
		}
		if err := r.prove(ctx, c, z, logf); err != nil {
			return nil, nil, err
		}
	}
	order, err = c.WaitOrder(ctx, order.URI)
	if err != nil {
		return nil, nil, fmt.Errorf("证书订单没有通过: %w", err)
	}
	key, err := NewACMEKey()
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{r.Domain}}, key)
	if err != nil {
		return nil, nil, err
	}
	der, _, err := c.CreateCertFromOrder(ctx, order, csr, true)
	if err != nil {
		return nil, nil, fmt.Errorf("签发证书失败: %w", err)
	}
	var buf bytes.Buffer
	for _, d := range der {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: d})
	}
	keyPEM, err = KeyPEM(key)
	return buf.Bytes(), keyPEM, err
}

// prove answers one authorization's challenge.
func (r CertRequest) prove(ctx context.Context, c *acme.Client, z *acme.Authorization, logf func(string, ...any)) error {
	typ := "http-01"
	if r.DNS != nil {
		typ = "dns-01"
	}
	i := slices.IndexFunc(z.Challenges, func(ch *acme.Challenge) bool { return ch.Type == typ })
	if i < 0 {
		return fmt.Errorf("证书机构没有提供 %s 验证方式", typ)
	}
	ch := z.Challenges[i]
	if r.DNS != nil {
		value, err := c.DNS01ChallengeRecord(ch.Token)
		if err != nil {
			return err
		}
		fqdn := "_acme-challenge." + z.Identifier.Value
		logf("添加 DNS 记录 %s TXT %s", fqdn, value)
		cleanup, err := r.DNS.Present(ctx, fqdn, value)
		if err != nil {
			return err
		}
		defer cleanup()
		wait := r.DNSWait
		if wait == nil {
			wait = waitTXT
		}
		logf("等待 DNS 记录生效 ...")
		wait(ctx, fqdn, value)
	} else {
		body, err := c.HTTP01ChallengeResponse(ch.Token)
		if err != nil {
			return err
		}
		path := c.HTTP01ChallengePath(ch.Token)
		ln, err := net.Listen("tcp", r.HTTPAddr)
		if err != nil {
			return fmt.Errorf("HTTP 验证要用 %s 端口，但它被占用了（先停掉占用 80 端口的程序，或者改用 Cloudflare DNS 申请）: %w", r.HTTPAddr, err)
		}
		srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.URL.Path != path {
				http.NotFound(w, q)
				return
			}
			_, _ = io.WriteString(w, body)
		})}
		go func() { _ = srv.Serve(ln) }()
		defer srv.Close()
		logf("在 %s 端口等待证书机构访问 ...", r.HTTPAddr)
	}
	if _, err := c.Accept(ctx, ch); err != nil {
		return fmt.Errorf("提交验证失败: %w", err)
	}
	if _, err := c.WaitAuthorization(ctx, z.URI); err != nil {
		if typ == "http-01" {
			return fmt.Errorf("域名验证没有通过（域名 %s 解析到这台机器了吗？80 端口在防火墙和云厂商安全组里放行了吗？）: %w", r.Domain, err)
		}
		return fmt.Errorf("域名验证没有通过（DNS 记录还没生效？）: %w", err)
	}
	return nil
}

// waitTXT polls the system resolver until the record shows, for at most
// two minutes, then waits a little more for the other name servers.
func waitTXT(ctx context.Context, fqdn, value string) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if txt, err := net.DefaultResolver.LookupTXT(ctx, fqdn); err == nil && slices.Contains(txt, value) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
	}
}

// Cloudflare is the Cloudflare DNS API. With Email it uses the Global
// API Key; without, Key is an API token (permission Zone.DNS edit).
type Cloudflare struct {
	Email, Key string
	API        string // "" for https://api.cloudflare.com/client/v4
	Client     *http.Client
}

type cfResult struct {
	Success bool `json:"success"`
	Errors  []struct {
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
}

func (cf Cloudflare) call(ctx context.Context, method, path string, body any, out any) error {
	api := cf.API
	if api == "" {
		api = "https://api.cloudflare.com/client/v4"
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, api+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if cf.Email != "" {
		req.Header.Set("X-Auth-Email", cf.Email)
		req.Header.Set("X-Auth-Key", cf.Key)
	} else {
		req.Header.Set("Authorization", "Bearer "+cf.Key)
	}
	hc := cf.Client
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Cloudflare 失败: %w", err)
	}
	defer resp.Body.Close()
	var res cfResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res); err != nil {
		return fmt.Errorf("Cloudflare 返回 %s", resp.Status)
	}
	if !res.Success {
		var msgs []string
		for _, e := range res.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("Cloudflare 拒绝了请求（%s）: %s", resp.Status, strings.Join(msgs, "; "))
	}
	if out != nil {
		return json.Unmarshal(res.Result, out)
	}
	return nil
}

// zone finds the zone of name: the longest suffix Cloudflare has.
func (cf Cloudflare) zone(ctx context.Context, name string) (string, error) {
	labels := strings.Split(strings.TrimSuffix(name, "."), ".")
	for i := 0; i+2 <= len(labels); i++ {
		var zones []struct {
			ID string `json:"id"`
		}
		if err := cf.call(ctx, http.MethodGet, "/zones?name="+strings.Join(labels[i:], "."), nil, &zones); err != nil {
			return "", err
		}
		if len(zones) > 0 {
			return zones[0].ID, nil
		}
	}
	return "", fmt.Errorf("Cloudflare 账户里没有 %s 所在的域名", name)
}

// Present creates the TXT record.
func (cf Cloudflare) Present(ctx context.Context, fqdn, value string) (func(), error) {
	zid, err := cf.zone(ctx, fqdn)
	if err != nil {
		return nil, err
	}
	var rec struct {
		ID string `json:"id"`
	}
	err = cf.call(ctx, http.MethodPost, "/zones/"+zid+"/dns_records",
		map[string]any{"type": "TXT", "name": fqdn, "content": value, "ttl": 120}, &rec)
	if err != nil {
		return nil, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = cf.call(ctx, http.MethodDelete, "/zones/"+zid+"/dns_records/"+rec.ID, nil, nil)
	}, nil
}

// CertInfo describes a PEM certificate pair: its names and expiry.
func CertInfo(certPEM, keyPEM []byte) (names []string, notAfter time.Time, err error) {
	blk, _ := pem.Decode(certPEM)
	if blk == nil {
		return nil, time.Time{}, errors.New("cert.pem 不是 PEM 格式的证书")
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("cert.pem 无法解析: %w", err)
	}
	if keyPEM != nil {
		if err := matchKey(c, keyPEM); err != nil {
			return nil, time.Time{}, err
		}
	}
	names = c.DNSNames
	if len(names) == 0 && c.Subject.CommonName != "" {
		names = []string{c.Subject.CommonName}
	}
	return names, c.NotAfter, nil
}

func matchKey(c *x509.Certificate, keyPEM []byte) error {
	blk, _ := pem.Decode(keyPEM)
	if blk == nil {
		return errors.New("key.pem 不是 PEM 格式的私钥")
	}
	var k any
	var err error
	switch blk.Type {
	case "EC PRIVATE KEY":
		k, err = x509.ParseECPrivateKey(blk.Bytes)
	case "RSA PRIVATE KEY":
		k, err = x509.ParsePKCS1PrivateKey(blk.Bytes)
	default:
		k, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
	}
	if err != nil {
		return fmt.Errorf("key.pem 无法解析: %w", err)
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return errors.New("key.pem 的私钥类型不支持")
	}
	type eq interface{ Equal(crypto.PublicKey) bool }
	if p, ok := s.Public().(eq); !ok || !p.Equal(c.PublicKey) {
		return errors.New("cert.pem 和 key.pem 不是一对")
	}
	return nil
}
