package line

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSingBoxAsset(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64", "arm", "386"} {
		file, url, err := SingBoxAsset(arch)
		if err != nil || !strings.HasPrefix(file, "sing-box-"+SingBoxVersion+"-linux-") ||
			url != "https://github.com/SagerNet/sing-box/releases/download/v"+SingBoxVersion+"/"+file {
			t.Errorf("%s: %q %q %v", arch, file, url, err)
		}
		if a := singBoxAssets[arch]; len(a.SHA256) != 64 {
			t.Errorf("%s: sha256 %q", arch, a.SHA256)
		}
	}
	if _, _, err := SingBoxAsset("mipsle"); err == nil {
		t.Error("mipsle accepted")
	}
}

func makeTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		typ := byte(tar.TypeReg)
		if strings.HasSuffix(name, "/") {
			typ = tar.TypeDir
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: typ}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInstallSingBox(t *testing.T) {
	dir := t.TempDir()
	data := makeTarball(t, map[string]string{
		"sing-box-x/":         "",
		"sing-box-x/LICENSE":  "license",
		"sing-box-x/sing-box": "#!/bin/sh\necho sing-box version 9.9.9\n",
	})
	tarball := filepath.Join(dir, "test.tar.gz")
	if err := os.WriteFile(tarball, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	singBoxAssets["test"] = singBoxAsset{File: "test.tar.gz", SHA256: hex.EncodeToString(sum[:])}
	singBoxAssets["wrong"] = singBoxAsset{File: "test.tar.gz", SHA256: strings.Repeat("0", 64)}
	t.Cleanup(func() { delete(singBoxAssets, "test"); delete(singBoxAssets, "wrong") })

	dst := filepath.Join(dir, "lib", "sing-box")
	if err := InstallSingBox(tarball, "wrong", dst); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("wrong hash: %v", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("installed despite the wrong hash")
	}
	if err := InstallSingBox(tarball, "test", dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("installed file: %v %v", st, err)
	}
	if v := SingBoxInstalled(dst); v != "9.9.9" {
		t.Errorf("SingBoxInstalled = %q", v)
	}
	if v := SingBoxInstalled(filepath.Join(dir, "missing")); v != "" {
		t.Errorf("missing program reports %q", v)
	}

	// A tarball without the program.
	empty := makeTarball(t, map[string]string{"x/README": "x"})
	if err := extractProgram(bytes.NewReader(empty), "sing-box", dst); err == nil {
		t.Error("tarball without sing-box accepted")
	}
	if err := extractProgram(bytes.NewReader([]byte("not gzip")), "sing-box", dst); err == nil {
		t.Error("garbage accepted")
	}
}

func TestSingBoxConfig(t *testing.T) {
	l := testLanding(t)
	l.HY2SNI = "www.bing.com"
	b, err := l.SingBoxConfig("::", "/etc/nettest/line/hy2.crt", "/etc/nettest/line/hy2.key")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log      map[string]any `json:"log"`
		Inbounds []struct {
			Type       string `json:"type"`
			Listen     string `json:"listen"`
			ListenPort int    `json:"listen_port"`
			Users      []struct {
				UUID, Flow, Password string
			} `json:"users"`
			TLS struct {
				ServerName      string   `json:"server_name"`
				ALPN            []string `json:"alpn"`
				CertificatePath string   `json:"certificate_path"`
				KeyPath         string   `json:"key_path"`
				Reality         *struct {
					Enabled   bool `json:"enabled"`
					Handshake struct {
						Server     string `json:"server"`
						ServerPort int    `json:"server_port"`
					} `json:"handshake"`
					PrivateKey string   `json:"private_key"`
					ShortID    []string `json:"short_id"`
				} `json:"reality"`
			} `json:"tls"`
			Masquerade map[string]any `json:"masquerade"`
		} `json:"inbounds"`
		Outbounds []struct {
			Type           string            `json:"type"`
			DomainResolver map[string]string `json:"domain_resolver"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Log["level"] != "warn" || len(cfg.Inbounds) != 2 || len(cfg.Outbounds) != 1 {
		t.Fatalf("config: %s", b)
	}
	v, h := cfg.Inbounds[0], cfg.Inbounds[1]
	if v.Type != "vless" || v.Listen != "::" || v.ListenPort != 443 || v.Users[0].UUID != l.UUID || v.Users[0].Flow != "xtls-rprx-vision" {
		t.Errorf("vless inbound: %+v", v)
	}
	r := v.TLS.Reality
	if r == nil || !r.Enabled || r.Handshake.Server != DefaultSNI || r.Handshake.ServerPort != 443 ||
		r.PrivateKey != l.PrivateKey || len(r.ShortID) != 1 || r.ShortID[0] != l.ShortID || v.TLS.ServerName != DefaultSNI {
		t.Errorf("reality: %+v", r)
	}
	if h.Type != "hysteria2" || h.ListenPort != 443 || h.Users[0].Password != l.Password || h.TLS.ServerName != "www.bing.com" ||
		h.TLS.CertificatePath != "/etc/nettest/line/hy2.crt" || h.TLS.KeyPath != "/etc/nettest/line/hy2.key" ||
		len(h.TLS.ALPN) != 1 || h.TLS.ALPN[0] != "h3" || h.TLS.Reality != nil {
		t.Errorf("hysteria2 inbound: %+v", h)
	}
	if h.Masquerade["type"] != "proxy" || h.Masquerade["url"] != "https://www.bing.com/" {
		t.Errorf("masquerade: %v", h.Masquerade)
	}
	if o := cfg.Outbounds[0]; o.Type != "direct" || o.DomainResolver["strategy"] != "prefer_ipv4" {
		t.Errorf("outbound: %+v", o)
	}

	l.TCPOnly = true
	b, err = l.SingBoxConfig("0.0.0.0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Inbounds = nil
	if err := json.Unmarshal(b, &cfg); err != nil || len(cfg.Inbounds) != 1 || cfg.Inbounds[0].Listen != "0.0.0.0" {
		t.Errorf("TCP-only config: %s", b)
	}
	l.PublicKey = "JMkVCbfEZxoeO1Dzq9Itjs9HXszp8iiUMxWx9uprLQs"
	if _, err := l.SingBoxConfig("::", "", ""); err == nil {
		t.Error("config made from mismatched keys")
	}
}
