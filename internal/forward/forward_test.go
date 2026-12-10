package forward

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRuleValidate(t *testing.T) {
	ok := []struct{ in, want string }{
		{"1.2.3.4:443", "1.2.3.4:443"},
		{" landing.example.com:8443 ", "landing.example.com:8443"},
		{"[2001:db8::1]:443", "[2001:db8::1]:443"},
	}
	for _, c := range ok {
		r := Rule{Port: 443, Target: c.in, TCP: true}
		if err := r.Validate(); err != nil || r.Target != c.want {
			t.Errorf("%q: %v %q", c.in, err, r.Target)
		}
	}
	bad := []Rule{
		{Port: 0, Target: "1.2.3.4:443", TCP: true},
		{Port: 70000, Target: "1.2.3.4:443", TCP: true},
		{Port: 443, Target: "1.2.3.4", TCP: true},
		{Port: 443, Target: "1.2.3.4:0", TCP: true},
		{Port: 443, Target: ":443", TCP: true},
		{Port: 443, Target: "a b:443", TCP: true},
		{Port: 443, Target: "-x.com:443", TCP: true},
		{Port: 443, Target: "1.2.3.4:443"}, // neither TCP nor UDP
	}
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}

func TestConfig(t *testing.T) {
	var c Config
	c.Set(Rule{Port: 9000, Target: "1.1.1.1:1", TCP: true})
	c.Set(Rule{Port: 443, Target: "1.1.1.1:443", TCP: true, UDP: true})
	if replaced := c.Set(Rule{Port: 9000, Target: "2.2.2.2:2", UDP: true}); !replaced {
		t.Error("same port not replaced")
	}
	if len(c.Rules) != 2 || c.Rules[0].Port != 443 || c.Rules[1].Target != "2.2.2.2:2" {
		t.Fatalf("rules %+v", c.Rules)
	}
	path := filepath.Join(t.TempDir(), "sub", "forward.json")
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil || len(got.Rules) != 2 || got.Rules[1] != c.Rules[1] {
		t.Fatalf("load: %v %+v", err, got)
	}
	if !c.Remove(443) || c.Remove(443) || len(c.Rules) != 1 {
		t.Errorf("remove: %+v", c.Rules)
	}
	dup := Config{Rules: []Rule{{Port: 1, Target: "a.b:1", TCP: true}, {Port: 1, Target: "a.b:2", TCP: true}}}
	if dup.Validate() == nil {
		t.Error("duplicate ports accepted")
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Error("bad JSON accepted")
	}
}

// freePort returns a port that is free for both TCP and UDP.
func freePort(t *testing.T) int {
	t.Helper()
	for i := 0; i < 50; i++ {
		l, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		u, err := net.ListenPacket("udp", ":"+strconv.Itoa(port))
		l.Close()
		if err == nil {
			u.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// start runs a server with rules and stops it at the end of the test.
func start(t *testing.T, s *Server, rules ...Rule) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, Config{Rules: rules}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	// Wait until every port accepts.
	for _, r := range rules {
		addr := "127.0.0.1:" + strconv.Itoa(r.Port)
		deadline := time.Now().Add(3 * time.Second)
		for r.TCP {
			c, err := net.Dial("tcp", addr)
			if err == nil {
				c.Close()
				break
			}
			select {
			case err := <-done:
				t.Fatalf("run: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("port %d not listening", r.Port)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !rules[0].TCP {
		time.Sleep(100 * time.Millisecond) // UDP: nothing to probe
	}
}

func testServer() *Server {
	return NewServer(log.New(io.Discard, "", 0))
}

func TestTCP(t *testing.T) {
	// The target reads until the client half-closes, then answers and
	// closes: both directions of the half-close must get through.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b, _ := io.ReadAll(c)
				c.Write([]byte("got " + strconv.Itoa(len(b)) + ":" + strings.ToUpper(string(b))))
			}()
		}
	}()
	port := freePort(t)
	start(t, testServer(), Rule{Port: port, Target: ln.Addr().String(), TCP: true})

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			msg := strings.Repeat("ab", 1000*(i+1))
			if _, err := c.Write([]byte(msg)); err != nil {
				t.Error(err)
				return
			}
			c.(*net.TCPConn).CloseWrite()
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			got, err := io.ReadAll(c)
			want := "got " + strconv.Itoa(len(msg)) + ":" + strings.ToUpper(msg)
			if err != nil || string(got) != want {
				t.Errorf("conn %d: %v, %d bytes", i, err, len(got))
			}
		}(i)
	}
	wg.Wait()
}

func TestTCPTargetDown(t *testing.T) {
	dead := freePort(t)
	port := freePort(t)
	start(t, testServer(), Rule{Port: port, Target: "127.0.0.1:" + strconv.Itoa(dead), TCP: true})
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("want the connection closed, got %d %v", n, err)
	}
}

func TestTCPLimit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	s := testServer()
	s.MaxTCP = 1
	port := freePort(t)
	// start's own probe connection may still hold the slot for a moment.
	start(t, s, Rule{Port: port, Target: ln.Addr().String(), TCP: true})
	time.Sleep(200 * time.Millisecond)
	first, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	first.Write([]byte("x"))
	first.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(first, make([]byte, 1)); err != nil {
		t.Fatalf("first connection: %v", err)
	}
	second, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	second.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("second connection over the limit not closed: %v", err)
	}
}

// udpEcho answers every packet with "<source address> <payload>" so the
// test sees which source port the target saw.
func udpEcho(t *testing.T) *net.UDPConn {
	t.Helper()
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := pc.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			pc.WriteToUDPAddrPort(append([]byte(from.String()+" "), buf[:n]...), from)
		}
	}()
	return pc
}

// exchange sends a packet and returns the reply: the source address the
// target saw and the payload.
func exchange(t *testing.T, c net.Conn, payload []byte) (string, []byte) {
	t.Helper()
	for try := 0; try < 3; try++ {
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 70000)
		n, err := c.Read(buf)
		if err != nil {
			continue // loopback UDP rarely drops, but do not flake
		}
		src, rest, _ := bytes.Cut(buf[:n], []byte(" "))
		return string(src), rest
	}
	return "", nil
}

func TestUDP(t *testing.T) {
	echo := udpEcho(t)
	port := freePort(t)
	start(t, testServer(), Rule{Port: port, Target: echo.LocalAddr().String(), UDP: true})

	dial := func() net.Conn {
		c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := dial(), dial()
	srcA, got := exchange(t, a, []byte("hello a"))
	if string(got) != "hello a" {
		t.Fatalf("a: %q", got)
	}
	srcB, got := exchange(t, b, []byte("hello b"))
	if string(got) != "hello b" {
		t.Fatalf("b: %q", got)
	}
	if srcA == srcB {
		t.Errorf("two clients share the source address %s", srcA)
	}
	// A session keeps its source port, and big datagrams pass whole.
	big := bytes.Repeat([]byte{7}, 60000)
	for i := 0; i < 5; i++ {
		src, got := exchange(t, a, big)
		if src != srcA || !bytes.Equal(got, big) {
			t.Fatalf("a again: source %s (was %s), %d bytes", src, srcA, len(got))
		}
	}
}

func TestUDPIdle(t *testing.T) {
	echo := udpEcho(t)
	s := testServer()
	s.UDPIdle = 300 * time.Millisecond
	port := freePort(t)
	start(t, s, Rule{Port: port, Target: echo.LocalAddr().String(), UDP: true})
	c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	first, _ := exchange(t, c, []byte("1"))
	// Traffic within the timeout keeps the session.
	for i := 0; i < 4; i++ {
		time.Sleep(150 * time.Millisecond)
		if src, _ := exchange(t, c, []byte("2")); src != first {
			t.Fatalf("session changed while active: %s → %s", first, src)
		}
	}
	time.Sleep(600 * time.Millisecond)
	if src, got := exchange(t, c, []byte("3")); string(got) != "3" || src == first {
		t.Errorf("after the idle timeout: source %s (was %s), reply %q", src, first, got)
	}
}

func TestUDPLimit(t *testing.T) {
	echo := udpEcho(t)
	s := testServer()
	s.MaxUDP = 1
	port := freePort(t)
	start(t, s, Rule{Port: port, Target: echo.LocalAddr().String(), UDP: true})
	a, _ := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	b, _ := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	defer a.Close()
	defer b.Close()
	if _, got := exchange(t, a, []byte("a")); string(got) != "a" {
		t.Fatalf("first client: %q", got)
	}
	if _, got := exchange(t, b, []byte("b")); got != nil {
		t.Errorf("second client over the limit got %q", got)
	}
	if _, got := exchange(t, a, []byte("a2")); string(got) != "a2" {
		t.Errorf("first client after the refusal: %q", got)
	}
}

func TestHostnameTarget(t *testing.T) {
	if _, err := net.DefaultResolver.LookupHost(context.Background(), "localhost"); err != nil {
		t.Skip("no localhost name:", err)
	}
	echo := udpEcho(t)
	_, p, _ := net.SplitHostPort(echo.LocalAddr().String())
	port := freePort(t)
	start(t, testServer(), Rule{Port: port, Target: "localhost:" + p, UDP: true})
	c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, got := exchange(t, c, []byte("named")); string(got) != "named" {
		t.Errorf("reply %q", got)
	}
}

func TestPortBusy(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	err = testServer().Run(context.Background(), Config{Rules: []Rule{{Port: port, Target: "1.2.3.4:1", TCP: true, UDP: true}}})
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(port)) {
		t.Errorf("busy port: %v", err)
	}
	if err := testServer().Run(context.Background(), Config{}); err == nil {
		t.Error("no rules accepted")
	}
}

func TestShutdownClosesConnections(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go io.Copy(c, c)
		}
	}()
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- testServer().Run(ctx, Config{Rules: []Rule{{Port: port, Target: ln.Addr().String(), TCP: true}}})
	}()
	var c net.Conn
	for i := 0; i < 100; i++ {
		if c, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c == nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("x"))
	io.ReadFull(c, make([]byte, 1))
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("connection still open after shutdown: %v", err)
	}
}
