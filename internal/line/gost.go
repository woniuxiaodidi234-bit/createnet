package line

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GostVersion is the GOST v2 release that "line gost" installs (docs/07
// section 12). The release files are pinned by SHA-256: update together.
const GostVersion = "2.12.0"

var gostAssets = map[string]singBoxAsset{
	"amd64": {"gost_2.12.0_linux_amd64.tar.gz", "1b6d47e6b850479b23fda484b3a8193c7bc0d5dc38fa5a02b4b4c57a77534d92"},
	"arm64": {"gost_2.12.0_linux_arm64.tar.gz", "3c1bf20c223f424f9a706cc4a3042f6e79084ebe3becca4899e1dc9fb86fd661"},
	"arm":   {"gost_2.12.0_linux_armv7.tar.gz", "7364701a884b67ffffdba28ab07dc438f5b063b4b379797ae799b01d566ad0df"},
	"386":   {"gost_2.12.0_linux_386.tar.gz", "ddb2ce7f2ece2440d1b245eb44f7f6a01e2b732c40240d364ca33c9b8f56bcbe"},
}

// GostAsset returns the release file of GostVersion for a Go architecture.
func GostAsset(arch string) (file, url string, err error) {
	a, ok := gostAssets[arch]
	if !ok {
		return "", "", fmt.Errorf("GOST 没有适合这台机器（%s）的版本，需要 amd64、arm64、armv7 或 386", arch)
	}
	return a.File, "https://github.com/ginuerzh/gost/releases/download/v" + GostVersion + "/" + a.File, nil
}

// DownloadGost fetches the release file for arch into dir.
func DownloadGost(ctx context.Context, arch, dir string) (string, error) {
	file, url, err := GostAsset(arch)
	if err != nil {
		return "", err
	}
	path, err := downloadFile(ctx, url, filepath.Join(dir, file))
	if err != nil {
		return "", fmt.Errorf("下载 GOST 失败: %w（可以先在别处下载 %s，传到这台机器上，安装时输入文件路径）", err, url)
	}
	return path, nil
}

// InstallGost checks a release tarball against the pinned SHA-256 of arch
// and installs the gost program in it to dst.
func InstallGost(tarball, arch, dst string) error {
	a, ok := gostAssets[arch]
	if !ok {
		_, _, err := GostAsset(arch)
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
	return extractProgram(f, "gost", dst)
}

// GostInstalled returns the version of the gost program at path, or ""
// when there is none or it does not run.
func GostInstalled(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-V").CombinedOutput()
	if err != nil {
		return ""
	}
	// "gost 2.12.0 (go1.22.8 linux/amd64)"
	f := strings.Fields(string(out))
	if len(f) < 2 || f[0] != "gost" {
		return ""
	}
	return f[1]
}

// GOST rule kinds: the names Multi-EasyGost writes in /etc/gost/rawconf,
// so that both tools read each other's rules.
const (
	GostPlain      = "nonencrypt" // tcp+udp forward
	GostEncTLS     = "encrypttls" // relay+tls to the decrypting machine
	GostEncWS      = "encryptws"
	GostEncWSS     = "encryptwss"
	GostDecTLS     = "decrypttls" // relay+tls server, forwards to D:P
	GostDecWS      = "decryptws"
	GostDecWSS     = "decryptwss"
	GostSS         = "ss" // shadowsocks: S password, D method, P port
	GostSocks      = "socks"
	GostHTTP       = "http"
	GostPeerPlain  = "peerno" // load balancing: D list name, P strategy
	GostPeerTLS    = "peertls"
	GostPeerWS     = "peerws"
	GostPeerWSS    = "peerwss"
	GostCDNPlain   = "cdnno" // CDN: D ip:port, P host
	GostCDNWS      = "cdnws"
	GostCDNWSS     = "cdnwss"
	gostSecureFlag = "?secure=true"
)

// GostSSMethods are the shadowsocks ciphers the menu offers.
var GostSSMethods = []string{"aes-256-gcm", "aes-256-cfb", "chacha20-ietf-poly1305", "chacha20", "rc4-md5", "AEAD_CHACHA20_POLY1305"}

// GostStrategies are the load balancing strategies.
var GostStrategies = []string{"round", "random", "fifo"}

// GostRule is one line of /etc/gost/rawconf: "Kind/S#D#P". What S, D and
// P hold depends on Kind (see the constants). A line this program does
// not understand is kept (Kind ""), so numbers match the file.
type GostRule struct {
	Kind, S, D, P string
	Raw           string // the line as read
}

// ParseGostRaw reads rawconf lines; empty lines are skipped.
func ParseGostRaw(text string) []GostRule {
	var rs []GostRule
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		r := GostRule{Raw: l}
		head, rest, ok1 := strings.Cut(l, "#")
		kind, s, ok2 := strings.Cut(head, "/")
		d, p, ok3 := strings.Cut(rest, "#")
		if ok1 && ok2 && ok3 && gostTitles[kind] != "" {
			r.Kind, r.S, r.D, r.P = kind, s, d, p
		}
		rs = append(rs, r)
	}
	return rs
}

// GostRawText is the rawconf file of rs.
func GostRawText(rs []GostRule) string {
	var b strings.Builder
	for _, r := range rs {
		b.WriteString(r.Line() + "\n")
	}
	return b.String()
}

// Line is the rawconf line of r.
func (r GostRule) Line() string {
	if r.Kind == "" {
		return r.Raw
	}
	return r.Kind + "/" + r.S + "#" + r.D + "#" + r.P
}

var gostTitles = map[string]string{
	GostPlain: "不加密中转", GostEncTLS: "tls隧道", GostEncWS: "ws隧道", GostEncWSS: "wss隧道",
	GostDecTLS: "tls解密", GostDecWS: "ws解密", GostDecWSS: "wss解密",
	GostSS: "ss", GostSocks: "socks5", GostHTTP: "http",
	GostPeerPlain: "不加密均衡负载", GostPeerTLS: "tls隧道均衡负载", GostPeerWS: "ws隧道均衡负载", GostPeerWSS: "wss隧道均衡负载",
	GostCDNPlain: "不加密转发CDN", GostCDNWS: "ws隧道转发CDN", GostCDNWSS: "wss隧道转发CDN",
}

// Title names the rule's method as Multi-EasyGost shows it.
func (r GostRule) Title() string {
	if t := gostTitles[r.Kind]; t != "" {
		return t
	}
	return "无法识别"
}

func (r GostRule) proxy() bool {
	return r.Kind == GostSS || r.Kind == GostSocks || r.Kind == GostHTTP
}

// Port is the local port the rule listens on (0 when unknown).
func (r GostRule) Port() int {
	s := r.S
	if r.proxy() {
		s = r.P
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// UDP reports whether the rule also listens on UDP. Decrypting rules
// carry UDP inside the tunnel; ss adds an ssu node on the same port
// (Multi-EasyGost's ss is TCP only). socks5 answers UDP ASSOCIATE on
// ports of its own choosing, so its port is TCP here.
func (r GostRule) UDP() bool {
	switch {
	case r.Kind == "", r.Kind == GostSocks, r.Kind == GostHTTP, strings.HasPrefix(r.Kind, "decrypt"):
		return false
	}
	return true
}

// Secure reports whether an encrypting rule checks the certificate of
// the decrypting machine (its custom certificate).
func (r GostRule) Secure() bool { return strings.HasSuffix(r.P, gostSecureFlag) }

// Target describes where the rule sends traffic, for the config list.
func (r GostRule) Target() string {
	switch {
	case r.Kind == "":
		return r.Raw
	case r.Kind == GostSS:
		return fmt.Sprintf("加密 %s，密码 %s", r.D, r.S)
	case r.proxy():
		return fmt.Sprintf("用户 %s，密码 %s", r.D, r.S)
	case strings.HasPrefix(r.Kind, "peer"):
		return fmt.Sprintf("落地列表 /root/%s.txt，策略 %s", r.D, r.P)
	case strings.HasPrefix(r.Kind, "cdn"):
		return fmt.Sprintf("%s，Host %s", r.D, r.P)
	case r.Secure():
		return r.D + ":" + strings.TrimSuffix(r.P, gostSecureFlag) + "（校验证书）"
	}
	return r.D + ":" + r.P
}

// GostOptions are the machine's paths that the config refers to.
type GostOptions struct {
	ListDir  string // directory of the load balancing lists (/root)
	CertFile string // certificate for tls/wss decryption, "" for none
	KeyFile  string
}

func hostPort(host, port string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return host + ":" + port
}

// Nodes are the rule's GOST ServeNodes and ChainNodes.
func (r GostRule) Nodes(o GostOptions) (serve, chain []string) {
	both := func(s string) []string { return []string{"tcp://" + s, "udp://" + s} }
	list := func() string {
		return "ip=" + filepath.Join(o.ListDir, r.D+".txt") + "&strategy=" + r.P
	}
	switch r.Kind {
	case GostPlain:
		return both(":" + r.S + "/" + hostPort(r.D, r.P)), nil
	case GostCDNPlain:
		return both(":" + r.S + "/" + r.D + "?host=" + r.P), nil
	case GostPeerPlain:
		return both(":" + r.S + "?" + list()), nil
	case GostEncTLS, GostEncWS, GostEncWSS:
		port, query, _ := strings.Cut(r.P, "?")
		if query != "" {
			query = "?" + query
		}
		return both(":" + r.S), []string{"relay+" + strings.TrimPrefix(r.Kind, "encrypt") + "://" + hostPort(r.D, port) + query}
	case GostPeerTLS, GostPeerWS, GostPeerWSS:
		return both(":" + r.S), []string{"relay+" + strings.TrimPrefix(r.Kind, "peer") + "://:?" + list()}
	case GostCDNWS, GostCDNWSS:
		return both(":" + r.S), []string{"relay+" + strings.TrimPrefix(r.Kind, "cdn") + "://" + r.D + "?host=" + r.P}
	case GostDecTLS, GostDecWS, GostDecWSS:
		tr := strings.TrimPrefix(r.Kind, "decrypt")
		n := "relay+" + tr + "://:" + r.S + "/" + hostPort(r.D, r.P)
		if tr != "ws" && o.CertFile != "" {
			n += "?cert=" + o.CertFile + "&key=" + o.KeyFile
		}
		return []string{n}, nil
	case GostSS:
		return []string{"ss://" + r.D + ":" + r.S + "@:" + r.P, "ssu://" + r.D + ":" + r.S + "@:" + r.P}, nil
	case GostSocks:
		return []string{"socks5://" + r.D + ":" + r.S + "@:" + r.P}, nil
	case GostHTTP:
		return []string{"http://" + r.D + ":" + r.S + "@:" + r.P}, nil
	}
	return nil, nil
}

type gostRoute struct {
	Retries    int      `json:"Retries"`
	ServeNodes []string `json:"ServeNodes"`
	ChainNodes []string `json:"ChainNodes,omitempty"`
}

type gostFile struct {
	Debug bool `json:"Debug"`
	gostRoute
	Routes []gostRoute `json:"Routes,omitempty"`
}

// GostConfig is /etc/gost/config.json for the rules, laid out as
// Multi-EasyGost does: the first rule at the top, the others in Routes.
// Rules it cannot read are left out.
func GostConfig(rs []GostRule, o GostOptions) ([]byte, error) {
	var routes []gostRoute
	for _, r := range rs {
		serve, chain := r.Nodes(o)
		if len(serve) > 0 {
			routes = append(routes, gostRoute{ServeNodes: serve, ChainNodes: chain})
		}
	}
	if len(routes) == 0 {
		return nil, errors.New("没有可用的 gost 配置")
	}
	f := gostFile{gostRoute: routes[0], Routes: routes[1:]}
	b, err := json.MarshalIndent(f, "", "    ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

var (
	gostPassRe = regexp.MustCompile(`^[A-Za-z0-9._~!*+=-]{1,64}$`)
	gostUserRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	gostListRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	gostHostRe = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
)

// GostCheckHost accepts an IP address or a domain name.
func GostCheckHost(s string) error {
	if net.ParseIP(s) != nil || gostHostRe.MatchString(s) && !strings.HasPrefix(s, "-") && !strings.Contains(s, "..") {
		return nil
	}
	return errors.New("请输入 IP 地址或域名")
}

// GostCheckPort accepts a port number.
func GostCheckPort(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != s {
		return errors.New("请输入 1–65535 之间的数字")
	}
	return nil
}

// GostCheckPassword accepts passwords that fit in a GOST node URL.
func GostCheckPassword(s string) error {
	if !gostPassRe.MatchString(s) {
		return errors.New("密码只能用字母、数字和 . _ ~ ! * + = -，最长 64 个字符")
	}
	return nil
}

// GostCheckUser accepts proxy user names.
func GostCheckUser(s string) error {
	if !gostUserRe.MatchString(s) {
		return errors.New("用户名只能用字母、数字和 . _ -，最长 32 个字符")
	}
	return nil
}

// GostCheckListName accepts a load balancing list name.
func GostCheckListName(s string) error {
	if !gostListRe.MatchString(s) {
		return errors.New("文件名只能用字母、数字和 _ -（不用输入 .txt）")
	}
	return nil
}

// Check reports what is wrong with a rule made in the menu.
func (r GostRule) Check() error {
	if gostTitles[r.Kind] == "" {
		return fmt.Errorf("未知的方法 %q", r.Kind)
	}
	switch {
	case r.Kind == GostSS:
		if !slices.Contains(GostSSMethods, r.D) {
			return fmt.Errorf("未知的 ss 加密方式 %q", r.D)
		}
		if err := GostCheckPassword(r.S); err != nil {
			return err
		}
		return GostCheckPort(r.P)
	case r.proxy():
		if err := GostCheckUser(r.D); err != nil {
			return err
		}
		if err := GostCheckPassword(r.S); err != nil {
			return err
		}
		return GostCheckPort(r.P)
	}
	if err := GostCheckPort(r.S); err != nil {
		return err
	}
	switch {
	case strings.HasPrefix(r.Kind, "peer"):
		if err := GostCheckListName(r.D); err != nil {
			return err
		}
		if !slices.Contains(GostStrategies, r.P) {
			return fmt.Errorf("未知的均衡负载策略 %q", r.P)
		}
	case strings.HasPrefix(r.Kind, "cdn"):
		host, port, err := net.SplitHostPort(r.D)
		if err != nil || GostCheckHost(host) != nil || GostCheckPort(port) != nil {
			return fmt.Errorf("自选 IP %q 应为 IP:端口", r.D)
		}
		if !gostHostRe.MatchString(r.P) || net.ParseIP(r.P) != nil {
			return fmt.Errorf("Host %q 应为域名", r.P)
		}
	default:
		if err := GostCheckHost(r.D); err != nil {
			return err
		}
		port := r.P
		if r.Secure() {
			if r.Kind != GostEncTLS && r.Kind != GostEncWSS {
				return errors.New("只有 tls、wss 隧道能校验证书")
			}
			if net.ParseIP(r.D) != nil {
				return errors.New("落地机开了自定义证书时，必须填写域名")
			}
			port = strings.TrimSuffix(port, gostSecureFlag)
		}
		return GostCheckPort(port)
	}
	return nil
}

// GostListText is a load balancing list file: one host:port per line.
func GostListText(peers []string) string {
	return strings.Join(peers, "\n") + "\n"
}
