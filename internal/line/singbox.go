package line

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SingBoxVersion is the sing-box release the landing runs. The release
// files are pinned by SHA-256 (docs/07 section 6): update both together.
const SingBoxVersion = "1.14.8"

// singBoxAsset is a static build of SingBoxVersion: the plain amd64 and
// arm64 builds link libc and cronet dynamically, the musl ones do not.
type singBoxAsset struct {
	File   string
	SHA256 string
}

var singBoxAssets = map[string]singBoxAsset{
	"amd64": {"sing-box-1.14.8-linux-amd64-musl.tar.gz", "b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee"},
	"arm64": {"sing-box-1.14.8-linux-arm64-musl.tar.gz", "c46e33b267e1614f616880dd2d6c602a1f5d6f88654a3ef25ae4ee69ad9ec19e"},
	"arm":   {"sing-box-1.14.8-linux-armv7.tar.gz", "47b055eb522ba4d6321c42d5a0c089850e39591daf42a4f08b50ccd75ffe2342"},
	"386":   {"sing-box-1.14.8-linux-386.tar.gz", "a57fa50ba685cfd47b887e2eb3a6ee73378f5ccae0ac2df1de74a70d34d96c2e"},
}

// SingBoxAsset returns the release file for a Go architecture.
func SingBoxAsset(arch string) (file, url string, err error) {
	a, ok := singBoxAssets[arch]
	if !ok {
		return "", "", fmt.Errorf("sing-box 没有适合这台机器（%s）的版本，落地机需要 amd64、arm64、armv7 或 386", arch)
	}
	return a.File, "https://github.com/SagerNet/sing-box/releases/download/v" + SingBoxVersion + "/" + a.File, nil
}

// SingBoxInstalled returns the version of the sing-box program at path,
// or "" when there is none or it does not run.
func SingBoxInstalled(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return ""
	}
	// "sing-box version 1.14.8\n\nEnvironment: ..."
	first, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimPrefix(strings.TrimSpace(first), "sing-box version ")
}

// maxTarball bounds a download (the release files are about 15 MB).
const maxTarball = 100 << 20

// DownloadSingBox fetches the release file for arch into dir and returns
// its path. The file is checked against the pinned SHA-256.
func DownloadSingBox(ctx context.Context, arch, dir string) (string, error) {
	file, url, err := SingBoxAsset(arch)
	if err != nil {
		return "", err
	}
	path, err := downloadFile(ctx, url, filepath.Join(dir, file))
	if err != nil {
		return "", fmt.Errorf("下载 sing-box 失败: %w（可以先在别处下载 %s，传到这台机器上，再用 --sing-box 文件路径 安装）", err, url)
	}
	return path, nil
}

// downloadFile saves url to path (at most maxTarball bytes).
func downloadFile(ctx context.Context, url, path string) (string, error) {
	client := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s 返回 %s", url, resp.Status)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxTarball+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxTarball {
		err = errors.New("文件太大")
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// checkSum reports an error unless the file at path has SHA-256 want;
// it leaves f at the start.
func checkSum(f *os.File, file, want string) error {
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxTarball)); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s 的 SHA-256 不对（应为 %s 的 %s，实际 %s），文件可能被篡改或下载不完整", filepath.Base(f.Name()), file, want, got)
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}

// InstallSingBox checks a release tarball against the pinned SHA-256 of
// arch and installs the sing-box program in it to dst.
func InstallSingBox(tarball, arch, dst string) error {
	a, ok := singBoxAssets[arch]
	if !ok {
		_, _, err := SingBoxAsset(arch)
		return err
	}
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := checkSum(f, a.File, a.SHA256); err != nil {
		return err
	}
	return extractProgram(f, "sing-box", dst)
}

// extractProgram copies the file named name (in any directory) out of a
// .tar.gz stream to dst, replacing dst atomically.
func extractProgram(r io.Reader, name, dst string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("压缩包损坏: %w", err)
	}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("压缩包里没有 %s", name)
		}
		if err != nil {
			return fmt.Errorf("压缩包损坏: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != name {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		tmp := dst + ".new"
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(tr, maxTarball))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(tmp, 0o755) // the umask may have removed bits
		}
		if err == nil {
			err = os.Rename(tmp, dst)
		}
		if err != nil {
			os.Remove(tmp)
		}
		return err
	}
}

// SingBoxConfig is the landing's sing-box configuration: VLESS + Vision +
// REALITY on TCP and, unless TCPOnly, Hysteria2 on UDP, both on Port, and
// the extra protocols on their ports.
// listen is "::" (both IP versions) or "0.0.0.0" where IPv6 is off.
func (l Landing) SingBoxConfig(listen, certPath, keyPath string) ([]byte, error) {
	if err := l.Validate(); err != nil {
		return nil, err
	}
	destHost, destPort, _ := net.SplitHostPort(l.Dest)
	port, _ := strconv.Atoi(destPort)
	type user struct {
		Name     string `json:"name"`
		UUID     string `json:"uuid,omitempty"`
		Flow     string `json:"flow,omitempty"`
		Password string `json:"password,omitempty"`
	}
	type server struct {
		Server     string `json:"server"`
		ServerPort int    `json:"server_port"`
	}
	type reality struct {
		Enabled    bool     `json:"enabled"`
		Handshake  server   `json:"handshake"`
		PrivateKey string   `json:"private_key"`
		ShortID    []string `json:"short_id"`
	}
	type tlsOpts struct {
		Enabled         bool     `json:"enabled"`
		ServerName      string   `json:"server_name"`
		ALPN            []string `json:"alpn,omitempty"`
		CertificatePath string   `json:"certificate_path,omitempty"`
		KeyPath         string   `json:"key_path,omitempty"`
		Reality         *reality `json:"reality,omitempty"`
	}
	type masquerade struct {
		Type        string `json:"type"`
		URL         string `json:"url"`
		RewriteHost bool   `json:"rewrite_host"`
	}
	type inbound struct {
		Type       string      `json:"type"`
		Tag        string      `json:"tag"`
		Listen     string      `json:"listen"`
		ListenPort int         `json:"listen_port"`
		Users      []user      `json:"users"`
		TLS        tlsOpts     `json:"tls"`
		Masquerade *masquerade `json:"masquerade,omitempty"`
	}
	type resolver struct {
		Server   string `json:"server"`
		Strategy string `json:"strategy"`
	}
	type outbound struct {
		Type           string    `json:"type"`
		Tag            string    `json:"tag"`
		DomainResolver *resolver `json:"domain_resolver,omitempty"`
	}
	type dnsServer struct {
		Type string `json:"type"`
		Tag  string `json:"tag"`
	}
	cfg := struct {
		Log struct {
			Level     string `json:"level"`
			Timestamp bool   `json:"timestamp"`
		} `json:"log"`
		DNS struct {
			Servers []dnsServer `json:"servers"`
		} `json:"dns"`
		Inbounds  []any      `json:"inbounds"`
		Outbounds []outbound `json:"outbounds"`
	}{}
	cfg.Log.Level, cfg.Log.Timestamp = "warn", true // warn: no per-connection logs
	cfg.DNS.Servers = []dnsServer{{Type: "local", Tag: "local"}}
	cfg.Inbounds = append(cfg.Inbounds, inbound{
		Type: "vless", Tag: "reality", Listen: listen, ListenPort: l.Port,
		Users: []user{{Name: "nettest", UUID: l.UUID, Flow: "xtls-rprx-vision"}},
		TLS: tlsOpts{Enabled: true, ServerName: l.SNI, Reality: &reality{
			Enabled:    true,
			Handshake:  server{Server: destHost, ServerPort: port},
			PrivateKey: l.PrivateKey,
			ShortID:    []string{l.ShortID},
		}},
	})
	if !l.TCPOnly {
		name := l.HY2SNI
		if name == "" {
			name = l.SNI
		}
		cfg.Inbounds = append(cfg.Inbounds, inbound{
			Type: "hysteria2", Tag: "hysteria2", Listen: listen, ListenPort: l.Port,
			Users: []user{{Name: "nettest", Password: l.Password}},
			TLS: tlsOpts{Enabled: true, ServerName: name, ALPN: []string{"h3"},
				CertificatePath: certPath, KeyPath: keyPath},
			// Unauthenticated HTTP/3 requests (probes) see the real site.
			Masquerade: &masquerade{Type: "proxy", URL: "https://" + name + "/", RewriteHost: true},
		})
	}
	for _, x := range l.Extras {
		cfg.Inbounds = append(cfg.Inbounds, l.singBoxExtra(x, listen, certPath, keyPath))
	}
	// The landing exists for its IPv4 address: prefer it for domains.
	cfg.Outbounds = []outbound{{Type: "direct", Tag: "direct",
		DomainResolver: &resolver{Server: "local", Strategy: "prefer_ipv4"}}}
	return json.MarshalIndent(cfg, "", "  ")
}
