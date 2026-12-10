package hub

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/store"
)

// ReleaseTargets are the probe platforms (docs/06 section 3).
var ReleaseTargets = []struct{ OS, Arch string }{
	{"linux", "amd64"}, {"linux", "arm64"}, {"linux", "arm"}, {"linux", "386"}, {"linux", "mipsle"},
	{"windows", "amd64"}, {"windows", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"}, {"android", "arm64"},
}

// ProbeFileName is the dist file name of a probe build.
func ProbeFileName(goos, arch string) string {
	n := "nettest-probe-" + goos + "-" + arch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

var distFileRe = regexp.MustCompile(`^nettest-probe-[a-z0-9]+-[a-z0-9]+(\.exe)?$`)

type distFile struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	File      string `json:"file"`
	Size      int64  `json:"size"`
	Available bool   `json:"available"`
}

// DefaultDistDir is the probe package directory used when --dist is not
// given: <data>/dist when it exists, otherwise a dist directory next to
// the executable (the layout of the hub release tarball), otherwise
// <data>/dist.
func DefaultDistDir(dataDir string) string {
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	return defaultDistDir(dataDir, exe)
}

func defaultDistDir(dataDir, exe string) string {
	own := filepath.Join(dataDir, "dist")
	if isDir(own) || exe == "" {
		return own
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if beside := filepath.Join(filepath.Dir(exe), "dist"); isDir(beside) {
		return beside
	}
	return own
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// distStatus lists which probe packages are present in the dist directory.
func (h *Hub) distStatus() map[string]any {
	files := h.distFiles()
	missing := 0
	for _, f := range files {
		if !f.Available {
			missing++
		}
	}
	return map[string]any{"dir": h.opts.DistDir, "files": files, "missing": missing}
}

func (h *Hub) distFiles() []distFile {
	files := make([]distFile, 0, len(ReleaseTargets))
	for _, t := range ReleaseTargets {
		f := distFile{OS: t.OS, Arch: t.Arch, File: ProbeFileName(t.OS, t.Arch)}
		if st, err := os.Stat(filepath.Join(h.opts.DistDir, f.File)); err == nil && st.Mode().IsRegular() {
			f.Size, f.Available = st.Size(), true
		}
		files = append(files, f)
	}
	return files
}

func (h *Hub) installRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /install.sh", h.serveInstallScript)
	mux.HandleFunc("GET /dl/{file}", h.serveDownload)
	mux.HandleFunc("GET /api/probes/{id}/install", h.admin(handle(h.apiInstall)))
	mux.HandleFunc("POST /api/deploy", h.admin(h.handleDeploy))
}

// serveDownload serves a probe package from the dist directory.
func (h *Hub) serveDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !distFileRe.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(h.opts.DistDir, name))
	if err != nil {
		http.Error(w, "安装包不存在，请先把探针程序放到汇总端的 dist 目录", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// requestHub is the hub address as this request reached it.
func (h *Hub) requestHub(r *http.Request) string {
	scheme, host := "http", r.Host
	if r.TLS != nil {
		scheme = "https"
	}
	if h.opts.TrustProxy {
		if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
			scheme = p
		}
		if fh := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); fh != "" {
			host = fh
		}
	}
	return scheme + "://" + host
}

// cleanHubURL validates a hub address and rebuilds it from its parts, so
// it is safe to place inside single-quoted shell and PowerShell strings.
func cleanHubURL(s string) (string, error) {
	bad := badRequest("汇总端地址格式应为 https://主机:端口，例如 https://1.2.3.4:9480")
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", bad
	}
	host, port := u.Hostname(), u.Port()
	if !validHost(host) {
		return "", bad
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", bad
		}
	}
	hp := host
	if strings.Contains(host, ":") {
		hp = "[" + host + "]"
	}
	if port != "" {
		hp += ":" + port
	}
	return u.Scheme + "://" + hp, nil
}

// certHash is the base64 SHA-256 of the whole certificate, which Windows
// PowerShell can check (it has no public-key pinning).
func (h *Hub) certHash() string {
	if h.opts.TLSMode != "self" || h.cert == nil || len(h.cert.Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(h.cert.Certificate[0])
	return base64.StdEncoding.EncodeToString(sum[:])
}

type download struct {
	distFile
	URL string `json:"url"`
}

type installInfo struct {
	ProbeID     int64      `json:"probe_id"`
	Hub         string     `json:"hub"`
	Token       string     `json:"token"`
	Pin         string     `json:"pin"`
	Unix        string     `json:"unix"`
	Windows     string     `json:"windows"`
	Manual      string     `json:"manual"`
	Termux      string     `json:"termux"`
	Config      string     `json:"config"`
	Downloads   []download `json:"downloads"`
	DistMissing int        `json:"dist_missing"`
	Warnings    []string   `json:"warnings"`
}

func (h *Hub) apiInstall(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	p, err := h.st.Probe(id)
	if err != nil {
		return nil, err
	}
	hub := r.URL.Query().Get("hub")
	if hub == "" {
		hub = h.requestHub(r)
	}
	if hub, err = cleanHubURL(hub); err != nil {
		return nil, err
	}
	return h.installInfo(p, hub), nil
}

// installInfo builds the install commands of a probe (docs/05 section 5).
func (h *Hub) installInfo(p store.Probe, hub string) installInfo {
	https := strings.HasPrefix(hub, "https://")
	pin, hash := "", ""
	if https {
		pin, hash = h.pin, h.certHash()
	}
	info := installInfo{ProbeID: p.ID, Hub: hub, Token: p.Token, Pin: pin, Warnings: []string{}}
	switch {
	case h.opts.TLSMode != "off" && !https:
		info.Warnings = append(info.Warnings, "汇总端启用了 TLS，地址应该以 https:// 开头")
	case h.opts.TLSMode == "off" && https:
		info.Warnings = append(info.Warnings, "汇总端自身没有启用 TLS，请确认这个 https 地址由反向代理提供，并且使用正式证书")
	}

	args := fmt.Sprintf("--hub '%s' --token '%s'", hub, p.Token)
	if pin != "" {
		args += fmt.Sprintf(" --pin '%s'", pin)
	}
	if p.ListenPort > 0 {
		args += fmt.Sprintf(" --listen-port %d", p.ListenPort)
	}
	scriptURL := fmt.Sprintf("%s/install.sh?t=%s", hub, p.Token)
	if pin != "" {
		info.Unix = fmt.Sprintf("curl -fsSL -k --pinnedpubkey '%s' '%s' | sudo sh", pin, scriptURL)
	} else {
		info.Unix = fmt.Sprintf("curl -fsSL '%s' | sudo sh", scriptURL)
	}

	var ps strings.Builder
	ps.WriteString("$ErrorActionPreference='Stop';[Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]::Tls12;")
	if hash != "" {
		fmt.Fprintf(&ps, "[Net.ServicePointManager]::ServerCertificateValidationCallback={param($s,$c)[Convert]::ToBase64String([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())) -eq '%s'};", hash)
	}
	ps.WriteString("$a=if($env:PROCESSOR_ARCHITECTURE -eq 'ARM64'){'arm64'}else{'amd64'};$f=\"$env:TEMP\\nettest-probe.exe\";")
	fmt.Fprintf(&ps, "(New-Object Net.WebClient).DownloadFile(\"%s/dl/nettest-probe-windows-$a.exe\",$f);& $f install %s", hub, args)
	info.Windows = ps.String()

	info.Manual = fmt.Sprintf("sudo ./nettest-probe-<系统>-<架构> install %s", args)
	info.Termux = fmt.Sprintf("./nettest-probe-android-arm64 run %s", args)
	cfg := fmt.Sprintf("{\n  \"hub\": %q,\n  \"token\": %q,\n  \"pin\": %q,\n  \"listen_port\": %d\n}\n", hub, p.Token, pin, p.ListenPort)
	info.Config = cfg

	for _, f := range h.distFiles() {
		info.Downloads = append(info.Downloads, download{distFile: f, URL: hub + "/dl/" + f.File})
		if !f.Available {
			info.DistMissing++
		}
	}
	if info.DistMissing == len(info.Downloads) {
		info.Warnings = append(info.Warnings, "汇总端的 dist 目录里还没有探针安装包，一行命令和下载链接暂时不可用；请用发布包里的 nettest-hub 压缩包，或运行 scripts/build-release.sh")
	}
	return info
}

// serveInstallScript returns the Linux/macOS install script for a probe
// token (docs/04 section 3.1).
func (h *Hub) serveInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	tok := r.URL.Query().Get("t")
	p, err := h.st.ProbeByToken(tok)
	hub, herr := cleanHubURL(h.requestHub(r))
	if tok == "" || err != nil || herr != nil {
		msg := "令牌无效（可能已经重新生成），请在汇总端界面里重新复制安装命令"
		if herr != nil {
			msg = "无法识别汇总端地址，请改用界面里的手动安装方式"
		}
		fmt.Fprintf(w, "#!/bin/sh\necho '安装失败: %s' >&2\nexit 1\n", msg)
		return
	}
	pin := ""
	if strings.HasPrefix(hub, "https://") {
		pin = h.pin
	}
	fmt.Fprintf(w, installScript, hub, p.Token, pin, p.ListenPort)
}

// installScript downloads the probe for this machine and installs it as
// a service. The values are validated (hub) or hex/base64 (token, pin),
// so single quotes are safe.
const installScript = `#!/bin/sh
# nettest 探针安装脚本（由汇总端生成）
set -eu
HUB='%s'
TOKEN='%s'
PIN='%s'
LISTEN_PORT=%d

die() { printf '安装失败: %%s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "需要 root 权限，请用 sudo sh 运行"
os=$(uname -s | tr 'A-Z' 'a-z')
case "$os" in
  linux|darwin) ;;
  *) die "不支持的系统: $os（Windows 请用 PowerShell 安装命令）" ;;
esac
m=$(uname -m)
case "$m" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7*|armv8l|armhf) arch=arm ;;
  armv5*|armv6*) die "只支持 ARMv7 及以上的处理器（当前 $m）" ;;
  i386|i486|i586|i686|x86) arch=386 ;;
  mips|mipsel|mipsle)
    if [ "$(printf '\001\000' | od -An -tu2 | tr -d ' ')" = 1 ]; then arch=mipsle; else die "不支持大端 MIPS"; fi ;;
  *) die "不支持的处理器架构: $m" ;;
esac

file="nettest-probe-$os-$arch"
dest=/usr/local/bin/nettest-probe
mkdir -p /usr/local/bin
tmp="$dest.new.$$"
trap 'rm -f "$tmp"' EXIT
echo "下载 $file ..."
if command -v curl >/dev/null 2>&1; then
  if [ -n "$PIN" ]; then
    curl -fsSL -k --pinnedpubkey "$PIN" -o "$tmp" "$HUB/dl/$file" || die "下载失败"
  else
    curl -fsSL -o "$tmp" "$HUB/dl/$file" || die "下载失败"
  fi
elif [ -z "$PIN" ] && command -v wget >/dev/null 2>&1; then
  wget -qO "$tmp" "$HUB/dl/$file" || die "下载失败"
else
  die "需要先安装 curl"
fi
chmod 755 "$tmp"
"$tmp" version >/dev/null 2>&1 || die "下载的程序无法在这台机器上运行（架构不匹配？）"
mv -f "$tmp" "$dest"
if [ -n "$PIN" ]; then
  "$dest" install --hub "$HUB" --token "$TOKEN" --pin "$PIN" --listen-port "$LISTEN_PORT"
else
  "$dest" install --hub "$HUB" --token "$TOKEN" --listen-port "$LISTEN_PORT"
fi
`
