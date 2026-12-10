// Package forward relays TCP and UDP ports to another host: the relay
// side of a line built with the line script (docs/07). It copies bytes
// and does not look at them; the client and the landing encrypt the
// traffic end to end.
package forward

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Rule forwards one local port to Target (host:port).
type Rule struct {
	Port   int    `json:"port"`
	Target string `json:"target"`
	TCP    bool   `json:"tcp"`
	UDP    bool   `json:"udp"`
}

// Config is the forward.json file.
type Config struct {
	Rules []Rule `json:"rules"`
	// UDPTimeout ends a UDP session after this many seconds without
	// packets in either direction (default 120, like conntrack).
	UDPTimeout int `json:"udp_timeout,omitempty"`
}

// Validate checks a rule and normalizes its target.
func (r *Rule) Validate() error {
	if r.Port < 1 || r.Port > 65535 {
		return fmt.Errorf("本地端口 %d 不在 1-65535 之间", r.Port)
	}
	if !r.TCP && !r.UDP {
		return errors.New("TCP 和 UDP 至少要转发一种")
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(r.Target))
	if err != nil || host == "" {
		return fmt.Errorf("目标 %q 的格式应为 主机:端口（IPv6 写成 [地址]:端口）", r.Target)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("目标 %q 的端口不对", r.Target)
	}
	if _, err := netip.ParseAddr(host); err != nil && !validHostname(host) {
		return fmt.Errorf("目标 %q 不是 IP 地址，也不是合法的域名", r.Target)
	}
	r.Target = net.JoinHostPort(host, port)
	return nil
}

func validHostname(h string) bool {
	if len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(h, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// Protocols names what a rule forwards, for messages.
func (r Rule) Protocols() string {
	switch {
	case r.TCP && r.UDP:
		return "TCP+UDP"
	case r.TCP:
		return "TCP"
	}
	return "UDP"
}

// Set adds a rule or replaces the one on the same port; it reports
// whether one was replaced.
func (c *Config) Set(r Rule) bool {
	for i := range c.Rules {
		if c.Rules[i].Port == r.Port {
			c.Rules[i] = r
			return true
		}
	}
	c.Rules = append(c.Rules, r)
	slices.SortFunc(c.Rules, func(a, b Rule) int { return a.Port - b.Port })
	return false
}

// Remove deletes the rule on port and reports whether there was one.
func (c *Config) Remove(port int) bool {
	n := len(c.Rules)
	c.Rules = slices.DeleteFunc(c.Rules, func(r Rule) bool { return r.Port == port })
	return len(c.Rules) != n
}

// Validate checks every rule.
func (c *Config) Validate() error {
	seen := map[int]bool{}
	for i := range c.Rules {
		if err := c.Rules[i].Validate(); err != nil {
			return err
		}
		if seen[c.Rules[i].Port] {
			return fmt.Errorf("本地端口 %d 有两条规则", c.Rules[i].Port)
		}
		seen[c.Rules[i].Port] = true
	}
	if c.UDPTimeout < 0 {
		return errors.New("udp_timeout 不能是负数")
	}
	return nil
}

// LoadConfig reads a config file; a missing file is an error the caller
// can test with errors.Is(err, fs.ErrNotExist).
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("配置文件 %s 格式不对: %w", path, err)
	}
	return c, c.Validate()
}

// Save writes the config atomically.
func (c Config) Save(path string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Server runs the rules of a config. The zero value is not usable; use
// NewServer.
type Server struct {
	log *log.Logger

	// Limits, overridable in tests.
	MaxTCP      int           // concurrent TCP connections per rule
	MaxUDP      int           // UDP sessions (client addresses) per rule
	UDPIdle     time.Duration // UDP session idle timeout
	DialTimeout time.Duration
	Refresh     time.Duration // how often a target name is resolved again
}

// NewServer returns a server with the default limits.
func NewServer(lg *log.Logger) *Server {
	return &Server{log: lg, MaxTCP: 4096, MaxUDP: 512, UDPIdle: 120 * time.Second, DialTimeout: 10 * time.Second, Refresh: time.Minute}
}

// Run listens on every rule and forwards until ctx ends. It fails at once
// if a port cannot be opened.
func (s *Server) Run(ctx context.Context, cfg Config) error {
	cfg.Rules = slices.Clone(cfg.Rules) // Validate normalizes them
	if err := cfg.Validate(); err != nil {
		return err
	}
	if len(cfg.Rules) == 0 {
		return errors.New("没有转发规则")
	}
	if cfg.UDPTimeout > 0 {
		s.UDPIdle = time.Duration(cfg.UDPTimeout) * time.Second
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var closers []io.Closer
	closeAll := func() {
		for _, c := range closers {
			c.Close()
		}
	}
	var wg sync.WaitGroup
	for _, r := range cfg.Rules {
		t := newTarget(r.Target)
		var tl net.Listener
		var ul *net.UDPConn
		if r.TCP {
			l, err := net.Listen("tcp", ":"+strconv.Itoa(r.Port))
			if err != nil {
				closeAll()
				return fmt.Errorf("无法监听 TCP %d 端口: %w", r.Port, err)
			}
			tl = l
			closers = append(closers, l)
		}
		if r.UDP {
			l, err := net.ListenUDP("udp", &net.UDPAddr{Port: r.Port})
			if err != nil {
				closeAll()
				return fmt.Errorf("无法监听 UDP %d 端口: %w", r.Port, err)
			}
			// All clients' packets queue here: room for bursts of a
			// live stream (the kernel caps it at net.core.rmem_max).
			_ = l.SetReadBuffer(udpListenBuffer)
			_ = l.SetWriteBuffer(udpListenBuffer)
			ul = l
			closers = append(closers, l)
		}
		wg.Add(1)
		go func() { defer wg.Done(); t.run(ctx, s) }()
		if tl != nil {
			wg.Add(1)
			go func() { defer wg.Done(); s.serveTCP(ctx, tl, t, r) }()
		}
		if ul != nil {
			u := &udpRelay{s: s, pc: ul, t: t, rule: r, sessions: map[netip.AddrPort]*udpSession{}}
			wg.Add(1)
			go func() { defer wg.Done(); u.run(ctx) }()
		}
		s.log.Printf("转发 %d → %s（%s）", r.Port, r.Target, r.Protocols())
	}
	<-ctx.Done()
	closeAll()
	wg.Wait()
	return nil
}

// target resolves a rule's host and keeps the last good address, so a
// slow or failing DNS server does not hold up packets.
type target struct {
	hostport string
	host     string
	port     uint16
	addr     atomic.Pointer[netip.AddrPort]
	warn     limiter
}

func newTarget(hostport string) *target {
	host, port, _ := net.SplitHostPort(hostport) // validated
	p, _ := strconv.Atoi(port)
	t := &target{hostport: hostport, host: host, port: uint16(p)}
	if ip, err := netip.ParseAddr(host); err == nil {
		ap := netip.AddrPortFrom(ip.Unmap(), t.port)
		t.addr.Store(&ap)
	}
	return t
}

// run resolves a host name now and every s.Refresh (retrying sooner
// while it has never succeeded).
func (t *target) run(ctx context.Context, s *Server) {
	if t.addr.Load() != nil && net.ParseIP(t.host) != nil {
		return // an IP address
	}
	for {
		wait := s.Refresh
		if err := t.resolve(ctx); err != nil {
			if t.warn.allow() {
				s.log.Printf("解析 %s 失败: %v", t.host, err)
			}
			if t.addr.Load() == nil {
				wait = 5 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// resolve prefers IPv4: a relay often has no IPv6 route even when the
// target has an AAAA record.
func (t *target) resolve(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var last error
	for _, network := range []string{"ip4", "ip6"} {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, network, t.host)
		if err != nil {
			last = err
			continue
		}
		if len(ips) > 0 {
			ap := netip.AddrPortFrom(ips[0].Unmap(), t.port)
			t.addr.Store(&ap)
			return nil
		}
	}
	return last
}

func (t *target) get() (netip.AddrPort, bool) {
	if p := t.addr.Load(); p != nil {
		return *p, true
	}
	return netip.AddrPort{}, false
}

// limiter lets a repeated warning through at most every 30 seconds.
type limiter struct{ last atomic.Int64 }

func (l *limiter) allow() bool {
	now := time.Now().UnixNano()
	prev := l.last.Load()
	if now-prev < int64(30*time.Second) {
		return false
	}
	return l.last.CompareAndSwap(prev, now)
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener, t *target, r Rule) {
	var full, fail limiter
	sem := make(chan struct{}, s.MaxTCP)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond) // e.g. out of file descriptors
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			c.Close()
			if full.allow() {
				s.log.Printf("端口 %d 的 TCP 连接数已达上限 %d，新连接被拒绝", r.Port, s.MaxTCP)
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			s.handleTCP(ctx, c, t, r, &fail)
		}()
	}
}

func (s *Server) handleTCP(ctx context.Context, c net.Conn, t *target, r Rule, fail *limiter) {
	defer c.Close()
	addr, ok := t.get()
	if !ok {
		return
	}
	d := net.Dialer{Timeout: s.DialTimeout, KeepAlive: 30 * time.Second}
	up, err := d.DialContext(ctx, "tcp", addr.String())
	if err != nil {
		if fail.allow() && ctx.Err() == nil {
			s.log.Printf("端口 %d 连接目标 %s 失败: %v", r.Port, t.hostport, err)
		}
		return
	}
	defer up.Close()
	stop := context.AfterFunc(ctx, func() { c.Close(); up.Close() })
	defer stop()
	pipe(c, up)
}

// pipe copies both ways. A clean end of one direction is passed on as a
// half-close; an error tears down both. On Linux io.Copy between TCP
// connections uses splice, so the data never enters user space.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil {
			a.Close()
			b.Close()
		} else if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(b, a)
	go cp(a, b)
	<-done
	<-done
}

// udpRelay forwards one UDP port. Each client address gets its own
// socket to the target, so replies find their way back and the target
// sees a stable source port for the whole session (games and QUIC rely
// on that).
type udpRelay struct {
	s    *Server
	pc   *net.UDPConn
	t    *target
	rule Rule

	mu       sync.Mutex
	sessions map[netip.AddrPort]*udpSession
	wg       sync.WaitGroup
	full     limiter
}

type udpSession struct {
	client netip.AddrPort
	up     *net.UDPConn
	last   atomic.Int64 // unix nanoseconds of the last packet either way
}

const maxDatagram = 65535

// Socket buffer sizes asked for (docs/07 section 6); the kernel caps them
// at net.core.rmem_max and wmem_max, which "line" raises to 16 MB.
const (
	udpListenBuffer  = 4 << 20
	udpSessionBuffer = 1 << 20
)

func (u *udpRelay) run(ctx context.Context) {
	defer func() {
		u.mu.Lock()
		for _, s := range u.sessions {
			s.up.Close()
		}
		u.mu.Unlock()
		u.wg.Wait()
	}()
	buf := make([]byte, maxDatagram)
	for {
		n, from, err := u.pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		// A session can expire between the lookup and the write: try
		// once more with a new one.
		for try := 0; try < 2; try++ {
			s := u.session(from)
			if s == nil {
				break
			}
			s.last.Store(time.Now().UnixNano())
			if _, err := s.up.Write(buf[:n]); !errors.Is(err, net.ErrClosed) {
				break
			}
		}
	}
}

// session returns the session of a client address, starting one if
// needed; nil when the target is not resolved yet or there are too many.
func (u *udpRelay) session(from netip.AddrPort) *udpSession {
	u.mu.Lock()
	defer u.mu.Unlock()
	if s := u.sessions[from]; s != nil {
		return s
	}
	if len(u.sessions) >= u.s.MaxUDP {
		if u.full.allow() {
			u.s.log.Printf("端口 %d 的 UDP 会话数已达上限 %d，新的客户端被忽略", u.rule.Port, u.s.MaxUDP)
		}
		return nil
	}
	addr, ok := u.t.get()
	if !ok {
		return nil
	}
	up, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil
	}
	_ = up.SetReadBuffer(udpSessionBuffer)
	_ = up.SetWriteBuffer(udpSessionBuffer)
	s := &udpSession{client: from, up: up}
	s.last.Store(time.Now().UnixNano())
	u.sessions[from] = s
	u.wg.Add(1)
	go u.reply(s)
	return s
}

// reply sends the target's packets back to the client until the session
// has been idle for UDPIdle.
func (u *udpRelay) reply(s *udpSession) {
	defer u.wg.Done()
	defer func() {
		u.mu.Lock()
		if u.sessions[s.client] == s {
			delete(u.sessions, s.client)
		}
		u.mu.Unlock()
		s.up.Close()
	}()
	buf := make([]byte, maxDatagram)
	for {
		deadline := time.Unix(0, s.last.Load()).Add(u.s.UDPIdle)
		if !time.Now().Before(deadline) {
			return
		}
		s.up.SetReadDeadline(deadline)
		n, err := s.up.Read(buf)
		if err != nil {
			var ne net.Error
			switch {
			case errors.As(err, &ne) && ne.Timeout():
				// check the idle time again
			case errors.Is(err, net.ErrClosed):
				return
			case errors.Is(err, syscall.ECONNREFUSED):
				// an ICMP error from the target; later packets may work
			default:
				time.Sleep(10 * time.Millisecond)
			}
			continue
		}
		s.last.Store(time.Now().UnixNano())
		u.pc.WriteToUDPAddrPort(buf[:n], s.client)
	}
}
