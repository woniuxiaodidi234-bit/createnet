package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH one-click deploy (docs/02 section 1): log in to a machine, upload
// the matching probe build, write its configuration and install it as a
// service. The credentials are used for this request only and are never
// stored or logged.

// hostKeyAlgos is OpenSSH's host key preference order.
var hostKeyAlgos = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA,
}

type deployIn struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	User       string `json:"user"`
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase"`
	ProbeID    int64  `json:"probe_id"`
	Hub        string `json:"hub"`
	HostKey    string `json:"host_key"` // expected SHA256 fingerprint, optional
}

const deployTimeout = 5 * time.Minute

// deployLog streams NDJSON lines: {"log":...} while working, then one
// {"done":true,"ok":...} line.
type deployLog struct {
	mu sync.Mutex
	w  http.ResponseWriter
}

func (d *deployLog) line(v any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, _ := json.Marshal(v)
	_, _ = d.w.Write(append(b, '\n'))
	if f, ok := d.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (d *deployLog) printf(format string, a ...any) {
	d.line(map[string]string{"log": fmt.Sprintf(format, a...)})
}

// lineWriter turns command output into log lines.
type lineWriter struct {
	mu  sync.Mutex
	buf []byte
	out func(string)
}

func (lw *lineWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	lw.buf = append(lw.buf, p...)
	for {
		i := bytes.IndexByte(lw.buf, '\n')
		if i < 0 {
			break
		}
		if s := strings.TrimRight(string(lw.buf[:i]), "\r"); s != "" {
			lw.out(s)
		}
		lw.buf = lw.buf[i+1:]
	}
	return len(p), nil
}

func (lw *lineWriter) flush() {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	if s := strings.TrimSpace(string(lw.buf)); s != "" {
		lw.out(s)
	}
	lw.buf = nil
}

func (h *Hub) handleDeploy(w http.ResponseWriter, r *http.Request) {
	var in deployIn
	if err := readJSON(r, &in, 1<<20); err != nil {
		writeErr(w, err)
		return
	}
	in.Host = normHost(in.Host)
	in.User = strings.TrimSpace(in.User)
	if in.Port == 0 {
		in.Port = 22
	}
	switch {
	case !validHost(in.Host):
		writeErr(w, badRequest("SSH 主机地址格式不正确"))
		return
	case in.Port < 1 || in.Port > 65535:
		writeErr(w, badRequest("SSH 端口应在 1–65535 之间"))
		return
	case in.User == "" || strings.ContainsAny(in.User, " \t\r\n"):
		writeErr(w, badRequest("请填写 SSH 用户名"))
		return
	case in.Password == "" && strings.TrimSpace(in.PrivateKey) == "":
		writeErr(w, badRequest("请填写密码或私钥"))
		return
	}
	p, err := h.st.Probe(in.ProbeID)
	if err != nil {
		writeErr(w, notFound("探针"))
		return
	}
	hub := in.Hub
	if hub == "" {
		hub = h.requestHub(r)
	}
	if hub, err = cleanHubURL(hub); err != nil {
		writeErr(w, err)
		return
	}
	if !h.deployMu.TryLock() {
		writeErr(w, &apiError{status: http.StatusConflict, msg: "已有一个部署正在进行，请等它结束"})
		return
	}
	defer h.deployMu.Unlock()

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	lg := &deployLog{w: w}
	ctx, cancel := context.WithTimeout(r.Context(), deployTimeout)
	defer cancel()
	hostKey, err := h.deploy(ctx, in, p.Token, p.ListenPort, hub, lg)
	res := map[string]any{"done": true, "ok": err == nil, "host_key": hostKey}
	if err != nil {
		res["error"] = err.Error()
		h.logf("SSH 部署 %s 失败: %v", in.Host, err)
	} else {
		h.logf("SSH 部署 %s 完成（探针 %s）", in.Host, p.Name)
	}
	lg.line(res)
}

func (h *Hub) deploy(ctx context.Context, in deployIn, token string, listenPort int, hub string, lg *deployLog) (string, error) {
	var auth []ssh.AuthMethod
	if k := strings.TrimSpace(in.PrivateKey); k != "" {
		var signer ssh.Signer
		var err error
		if in.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(k), []byte(in.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(k))
		}
		if err != nil {
			var pe *ssh.PassphraseMissingError
			if errors.As(err, &pe) {
				return "", errors.New("私钥有密码保护，请填写私钥密码")
			}
			return "", errors.New("私钥格式无法识别（支持 OpenSSH/PEM 格式）")
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if in.Password != "" {
		pw := in.Password
		auth = append(auth, ssh.Password(pw), ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				ans := make([]string, len(questions))
				for i := range ans {
					ans[i] = pw
				}
				return ans, nil
			}))
	}
	var hostKey string
	conf := &ssh.ClientConfig{
		User: in.User,
		Auth: auth,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			hostKey = ssh.FingerprintSHA256(key)
			if want := strings.TrimSpace(in.HostKey); want != "" && want != hostKey {
				return fmt.Errorf("主机密钥不匹配：期望 %s，实际 %s", want, hostKey)
			}
			return nil
		},
		// OpenSSH's preference order rather than the library's (which puts
		// RSA first): the fingerprint shown then matches what the user saw
		// on a manual first login and ssh_host_ed25519_key.pub.
		HostKeyAlgorithms: hostKeyAlgos,
		Timeout:           15 * time.Second,
	}
	addr := net.JoinHostPort(in.Host, strconv.Itoa(in.Port))
	lg.printf("连接 %s@%s ...", in.User, addr)
	d := net.Dialer{Timeout: 15 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("无法连接 %s: %v", addr, err)
	}
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	defer stop()
	sc, chans, reqs, err := ssh.NewClientConn(nc, addr, conf)
	if err != nil {
		nc.Close()
		if hostKey != "" && strings.Contains(err.Error(), "主机密钥不匹配") {
			return hostKey, errors.New(strings.TrimPrefix(err.Error(), "ssh: handshake failed: "))
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return hostKey, errors.New("登录失败：用户名、密码或私钥不正确")
		}
		return hostKey, fmt.Errorf("SSH 握手失败: %v", err)
	}
	client := ssh.NewClient(sc, chans, reqs)
	defer client.Close()
	lg.printf("已登录，主机密钥 %s", hostKey)

	out, err := sshOutput(client, "uname -s; uname -m; id -u; (printf '\\001\\000' | od -An -tu2) 2>/dev/null || true", nil)
	if err != nil {
		return hostKey, fmt.Errorf("检测系统失败: %v", err)
	}
	f := strings.Fields(out)
	if len(f) < 3 {
		return hostKey, fmt.Errorf("无法识别远端系统: %q", clip(out, 200))
	}
	goos, arch, err := remotePlatform(f[0], f[1], f[3:])
	if err != nil {
		return hostKey, err
	}
	root := f[2] == "0"
	file := ProbeFileName(goos, arch)
	lg.printf("远端系统 %s/%s，%s", goos, arch, map[bool]string{true: "root 用户", false: "普通用户（将使用 sudo）"}[root])
	if !root {
		// Check sudo before uploading several MB over a possibly slow link.
		if in.Password != "" {
			if _, err := sshOutput(client, "sudo -S -p '' true", strings.NewReader(in.Password+"\n")); err != nil {
				return hostKey, fmt.Errorf("sudo 验证失败：密码不正确，或者这个用户没有 sudo 权限（%v）", err)
			}
		} else if _, err := sshOutput(client, "sudo -n true", nil); err != nil {
			return hostKey, fmt.Errorf("这个用户不能免密使用 sudo（%v）。请填写登录密码（同时用于 sudo），或者改用 root 登录", err)
		}
	}

	bin, err := os.Open(filepath.Join(h.opts.DistDir, file))
	if err != nil {
		return hostKey, fmt.Errorf("汇总端的 dist 目录里没有 %s，请先放入探针安装包", file)
	}
	defer bin.Close()
	st, _ := bin.Stat()
	tmp := "/tmp/nettest-probe." + randHex(6)
	lg.printf("上传 %s（%.1f MB）...", file, float64(st.Size())/(1<<20))
	if _, err := sshOutput(client, "cat > "+tmp+" && chmod 755 "+tmp, bin); err != nil {
		return hostKey, fmt.Errorf("上传失败: %v", err)
	}

	dir := h.opts.DeployBinDir
	pin := ""
	if strings.HasPrefix(hub, "https://") {
		pin = h.pin
	}
	// Copy rather than move: the upload belongs to the login user, and a
	// moved file would keep that owner, so the user could later replace a
	// program that runs as root. The copy is a new file owned by root.
	install := fmt.Sprintf("mkdir -p %[1]s && rm -f %[1]s/nettest-probe.new && cp %[2]s %[1]s/nettest-probe.new && chmod 755 %[1]s/nettest-probe.new && "+
		"mv -f %[1]s/nettest-probe.new %[1]s/nettest-probe && rm -f %[2]s && %[1]s/nettest-probe install --hub %[3]s --token %[4]s --listen-port %[5]d",
		shq(dir), tmp, shq(hub), shq(token), listenPort)
	if pin != "" {
		install += " --pin " + shq(pin)
	}
	cmd := "sh -c " + shq(install)
	var stdin io.Reader
	if !root {
		if in.Password != "" {
			cmd = "sudo -S -p '' " + cmd
			stdin = strings.NewReader(in.Password + "\n")
		} else {
			cmd = "sudo -n " + cmd
		}
	}
	lg.printf("安装为系统服务 ...")
	lw := &lineWriter{out: func(s string) { lg.printf("%s", s) }}
	err = sshRun(client, cmd, stdin, lw)
	lw.flush()
	if err != nil {
		_, _ = sshOutput(client, "rm -f "+tmp, nil)
		if !root && in.Password == "" {
			return hostKey, fmt.Errorf("安装失败（%v）。普通用户需要免密 sudo，或者改用 root 登录、填写密码", err)
		}
		return hostKey, fmt.Errorf("安装失败: %v", err)
	}
	lg.printf("部署完成，探针会在几秒内连上汇总端")
	return hostKey, nil
}

// remotePlatform maps uname output to a release target.
func remotePlatform(sys, machine string, endian []string) (string, string, error) {
	goos := strings.ToLower(sys)
	if goos != "linux" && goos != "darwin" {
		return "", "", fmt.Errorf("SSH 部署只支持 Linux 和 macOS（远端是 %s），Windows 请用 PowerShell 安装命令", sys)
	}
	switch m := strings.ToLower(machine); {
	case m == "x86_64" || m == "amd64":
		return goos, "amd64", nil
	case m == "aarch64" || m == "arm64":
		return goos, "arm64", nil
	case strings.HasPrefix(m, "armv7") || m == "armv8l" || m == "armhf":
		return goos, "arm", nil
	case m == "i386" || m == "i486" || m == "i586" || m == "i686" || m == "x86":
		return goos, "386", nil
	case strings.HasPrefix(m, "mips"):
		switch {
		case len(endian) == 0:
			return "", "", errors.New("无法判断 MIPS 的字节序（远端缺少 od 命令）")
		case endian[0] == "1":
			return goos, "mipsle", nil
		}
		return "", "", errors.New("不支持大端 MIPS")
	default:
		return "", "", fmt.Errorf("不支持的处理器架构 %s", machine)
	}
}

// shq quotes a value for /bin/sh.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// syncBuffer collects stdout and stderr, which the session copies from
// two goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) Len() int       { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Len() }
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func sshOutput(c *ssh.Client, cmd string, stdin io.Reader) (string, error) {
	var out syncBuffer
	err := sshRun(c, cmd, stdin, &out)
	if err != nil && out.Len() > 0 {
		return out.String(), fmt.Errorf("%v: %s", err, clip(strings.TrimSpace(out.String()), 300))
	}
	return out.String(), err
}

func sshRun(c *ssh.Client, cmd string, stdin io.Reader, out io.Writer) error {
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	s.Stdin = stdin
	s.Stdout = out
	s.Stderr = out
	return s.Run(cmd)
}
