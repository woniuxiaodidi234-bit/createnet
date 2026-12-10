package hub

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// fakeSSH is a minimal SSH server that runs commands with the local sh.
// It answers `id -u` with uid and emulates sudo for other users, so the
// tests need neither root nor a real sudo.
type fakeSSH struct {
	password string        // login password of user "admin" ("" = none)
	pubKey   ssh.PublicKey // login key of user "admin" (optional)
	uid      int
	sudoPass string // the password sudo asks for; "" = passwordless sudo
	// after, if set, runs after each command that exited 0, with the
	// command as received.
	after func(line string)
}

// startSSHServer runs a fake server where "admin" logs in with password
// and is root.
func startSSHServer(t *testing.T, password string) (string, string) {
	return (&fakeSSH{password: password}).start(t)
}

// start serves f on a loopback port and returns its address and host key
// fingerprint.
func (f *fakeSSH) start(t *testing.T) (string, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	conf := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == "admin" && f.password != "" && string(pass) == f.password {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == "admin" && f.pubKey != nil && bytes.Equal(key.Marshal(), f.pubKey.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
	}
	conf.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(nc, conf)
		}
	}()
	return ln.Addr().String(), ssh.FingerprintSHA256(signer.PublicKey())
}

func (f *fakeSSH) serve(nc net.Conn, conf *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, conf)
	if err != nil {
		nc.Close()
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			_ = nch.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range creqs {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				var p struct{ Cmd string }
				_ = ssh.Unmarshal(req.Payload, &p)
				_ = req.Reply(true, nil)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(f.exec(ch, p.Cmd))}))
				return
			}
		}()
	}
}

// exec runs one command and returns its exit status.
func (f *fakeSSH) exec(ch ssh.Channel, line string) int {
	code := f.run(ch, line)
	if code == 0 && f.after != nil {
		f.after(line)
	}
	return code
}

func (f *fakeSSH) run(ch ssh.Channel, line string) int {
	line = strings.Replace(line, "id -u", "echo "+strconv.Itoa(f.uid), 1)
	if rest, ok := strings.CutPrefix(line, "sudo -n "); ok {
		if f.sudoPass != "" {
			_, _ = ch.Stderr().Write([]byte("sudo: a password is required\n"))
			return 1
		}
		line = rest
	} else if rest, ok := strings.CutPrefix(line, "sudo -S -p '' "); ok {
		if f.sudoPass != "" && readLine(ch) != f.sudoPass {
			_, _ = ch.Stderr().Write([]byte("Sorry, try again.\n"))
			return 1
		}
		line = rest
	}
	cmd := exec.Command("sh", "-c", line)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// readLine reads up to a newline without consuming anything after it.
func readLine(r io.Reader) string {
	var b []byte
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		if n == 1 {
			if one[0] == '\n' {
				break
			}
			b = append(b, one[0])
		}
		if err != nil {
			break
		}
	}
	return string(b)
}

type deployLine struct {
	Log     string `json:"log"`
	Done    bool   `json:"done"`
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	HostKey string `json:"host_key"`
}

// deployFixture is a hub whose dist directory holds a shell script in
// place of the probe build of this machine; the script records its
// arguments.
type deployFixture struct {
	t      *testing.T
	th     *testHub
	probe  int64
	token  string
	record string
	binDir string
}

func newDeployFixture(t *testing.T) *deployFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	f := &deployFixture{t: t, record: filepath.Join(dir, "args.txt"), binDir: filepath.Join(dir, "bin")}
	h, err := New(Options{DataDir: dir, TLSMode: "off", Logger: testLogger(), Resolver: noDNS{}, DeployBinDir: f.binDir})
	if err != nil {
		t.Fatal(err)
	}
	f.th = serveHub(t, h)
	var p created
	f.th.mustAdmin("POST", "/api/probes", map[string]any{"name": "中转", "role": "relay", "listen_port": 20001}, &p)
	f.probe, f.token = p.ID, f.th.probeToken(p.ID)

	sysOut, _ := exec.Command("uname", "-s").Output()
	machOut, _ := exec.Command("uname", "-m").Output()
	goos, arch, err := remotePlatform(strings.TrimSpace(string(sysOut)), strings.TrimSpace(string(machOut)), []string{"1"})
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(h.opts.DistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$@\" > '" + f.record + "'\necho 探针已安装\n"
	if err := os.WriteFile(filepath.Join(h.opts.DistDir, ProbeFileName(goos, arch)), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// deploy posts a deploy request and returns the streamed lines.
func (f *deployFixture) deploy(in map[string]any) []deployLine {
	t := f.t
	t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest("POST", f.th.base+"/api/deploy", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+f.th.AdminToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("deploy status %d", resp.StatusCode)
	}
	var lines []deployLine
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var l deployLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("bad line %q", sc.Text())
		}
		lines = append(lines, l)
	}
	if len(lines) == 0 || !lines[len(lines)-1].Done {
		t.Fatalf("no final line: %+v", lines)
	}
	return lines
}

// request is a deploy request to the fake server at addr.
func (f *deployFixture) request(addr string, kv ...any) map[string]any {
	host, port, _ := net.SplitHostPort(addr)
	portN, _ := strconv.Atoi(port)
	in := map[string]any{"host": host, "port": portN, "user": "admin", "probe_id": f.probe, "hub": "https://hub.example:9480"}
	for i := 0; i+1 < len(kv); i += 2 {
		in[kv[i].(string)] = kv[i+1]
	}
	return in
}

func logText(lines []deployLine) string {
	var logs []string
	for _, l := range lines {
		logs = append(logs, l.Log)
	}
	return strings.Join(logs, "\n")
}

func TestDeploy(t *testing.T) {
	f := newDeployFixture(t)
	th, p, tok, record, deploy := f.th, created{ID: f.probe}, f.token, f.record, f.deploy
	addr, fp := startSSHServer(t, "s3cret")
	base := f.request(addr, "password", "s3cret")

	lines := deploy(base)
	last := lines[len(lines)-1]
	if !last.OK || last.HostKey != fp {
		t.Fatalf("deploy failed: %+v", lines)
	}
	logs := logText(lines)
	if !strings.Contains(logs, "探针已安装") {
		t.Errorf("command output not streamed: %v", logs)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	want := "install --hub https://hub.example:9480 --token " + tok + " --listen-port 20001"
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("installed with %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(f.binDir, "nettest-probe")); err != nil {
		t.Errorf("binary not in place: %v", err)
	}
	if strings.Contains(logs, "s3cret") {
		t.Error("password leaked into the log")
	}

	bad := map[string]any{}
	for k, v := range base {
		bad[k] = v
	}
	bad["password"] = "wrong"
	if last := deploy(bad)[0]; last.OK {
		t.Error("wrong password accepted")
	}
	lines = deploy(bad)
	if l := lines[len(lines)-1]; l.OK || !strings.Contains(l.Error, "登录失败") {
		t.Errorf("wrong password: %+v", l)
	}
	bad["password"] = "s3cret"
	bad["host_key"] = "SHA256:not-this-one"
	lines = deploy(bad)
	if l := lines[len(lines)-1]; l.OK || !strings.Contains(l.Error, "主机密钥不匹配") || l.HostKey != fp {
		t.Errorf("host key mismatch: %+v", l)
	}
	if code := th.admin("POST", "/api/deploy", map[string]any{"host": "x y", "user": "a", "password": "b", "probe_id": p.ID}, nil); code != http.StatusBadRequest {
		t.Errorf("bad host: %d", code)
	}
}

func TestRemotePlatform(t *testing.T) {
	cases := []struct{ sys, mach, end, os, arch string }{
		{"Linux", "x86_64", "1", "linux", "amd64"},
		{"Linux", "aarch64", "1", "linux", "arm64"},
		{"Linux", "armv7l", "1", "linux", "arm"},
		{"Linux", "mips", "1", "linux", "mipsle"},
		{"Darwin", "arm64", "1", "darwin", "arm64"},
		{"Linux", "i686", "1", "linux", "386"},
	}
	for _, c := range cases {
		o, a, err := remotePlatform(c.sys, c.mach, []string{c.end})
		if err != nil || o != c.os || a != c.arch {
			t.Errorf("%s %s: %s %s %v", c.sys, c.mach, o, a, err)
		}
	}
	for _, c := range [][3]string{{"Linux", "mips", "256"}, {"FreeBSD", "amd64", "1"}, {"Linux", "armv6l", "1"}, {"Linux", "riscv64", "1"}} {
		if _, _, err := remotePlatform(c[0], c[1], []string{c[2]}); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
}

// TestDeploySudo covers logins as an ordinary user (sudo with the login
// password, passwordless sudo, no sudo) and key logins.
func TestDeploySudo(t *testing.T) {
	f := newDeployFixture(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte("kp"))
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(block))
	result := func(lines []deployLine) deployLine { return lines[len(lines)-1] }

	// sudo asks for the login password: it is passed on through sudo -S.
	addr, _ := (&fakeSSH{password: "pw", pubKey: signer.PublicKey(), uid: 1000, sudoPass: "pw"}).start(t)
	lines := f.deploy(f.request(addr, "password", "pw"))
	if r := result(lines); !r.OK {
		t.Fatalf("sudo with password: %+v", lines)
	}
	if logs := logText(lines); !strings.Contains(logs, "普通用户") || strings.Contains(logs, "pw\n") {
		t.Errorf("log: %s", logs)
	}
	if got, _ := os.ReadFile(f.record); !strings.Contains(string(got), "install --hub") {
		t.Errorf("install not run: %q", got)
	}

	// A key login without a password cannot use that sudo: it fails
	// before the upload.
	lines = f.deploy(f.request(addr, "private_key", keyPEM, "passphrase", "kp"))
	if r := result(lines); r.OK || !strings.Contains(r.Error, "不能免密使用 sudo") || strings.Contains(logText(lines), "上传") {
		t.Errorf("key login, sudo needs a password: %+v", lines)
	}
	// The key plus the password for sudo works.
	if r := result(f.deploy(f.request(addr, "private_key", keyPEM, "passphrase", "kp", "password", "pw"))); !r.OK {
		t.Errorf("key login with sudo password: %+v", r)
	}
	if r := result(f.deploy(f.request(addr, "private_key", keyPEM))); r.OK || !strings.Contains(r.Error, "私钥有密码保护") {
		t.Errorf("missing passphrase: %+v", r)
	}
	if r := result(f.deploy(f.request(addr, "private_key", "not a key"))); r.OK || !strings.Contains(r.Error, "私钥格式") {
		t.Errorf("bad key: %+v", r)
	}

	// Passwordless sudo with a key login.
	addr, _ = (&fakeSSH{pubKey: signer.PublicKey(), uid: 1000}).start(t)
	if r := result(f.deploy(f.request(addr, "private_key", keyPEM, "passphrase", "kp"))); !r.OK {
		t.Errorf("passwordless sudo: %+v", r)
	}

	// The login password is not the sudo password (or no sudo rights).
	addr, _ = (&fakeSSH{password: "pw", uid: 1000, sudoPass: "other"}).start(t)
	lines = f.deploy(f.request(addr, "password", "pw"))
	if r := result(lines); r.OK || !strings.Contains(r.Error, "sudo 验证失败") || strings.Contains(logText(lines), "上传") {
		t.Errorf("sudo refused: %+v", lines)
	}
}

// TestDeployOwnership: the installed program must be a new file written
// by root, not the file the login user uploaded. A moved upload keeps the
// login user as its owner, and that user could then replace a program
// that runs as root. The fake server runs everything as one user, so the
// test tells the two apart by inode.
func TestDeployOwnership(t *testing.T) {
	f := newDeployFixture(t)
	var mu sync.Mutex
	var uploadPath string
	var upload os.FileInfo
	srv := &fakeSSH{password: "pw", uid: 1000, sudoPass: "pw", after: func(line string) {
		rest, ok := strings.CutPrefix(line, "cat > ")
		if !ok {
			return
		}
		path, _, _ := strings.Cut(rest, " ")
		st, err := os.Stat(path)
		if err != nil {
			t.Errorf("upload %s: %v", path, err)
			return
		}
		mu.Lock()
		uploadPath, upload = path, st
		mu.Unlock()
	}}
	addr, _ := srv.start(t)
	lines := f.deploy(f.request(addr, "password", "pw"))
	if r := lines[len(lines)-1]; !r.OK {
		t.Fatalf("deploy: %+v", lines)
	}
	mu.Lock()
	defer mu.Unlock()
	if upload == nil {
		t.Fatal("no upload seen")
	}
	st, err := os.Stat(filepath.Join(f.binDir, "nettest-probe"))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(st, upload) {
		t.Error("the uploaded file was moved into place: it keeps the login user as owner")
	}
	if st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v, want 0755", st.Mode().Perm())
	}
	if _, err := os.Stat(uploadPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("upload %s left behind: %v", uploadPath, err)
	}
	if _, err := os.Stat(filepath.Join(f.binDir, "nettest-probe.new")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary copy left behind: %v", err)
	}
}
