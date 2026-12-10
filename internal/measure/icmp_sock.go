//go:build !windows

package measure

import (
	"context"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// sockPinger multiplexes all echo requests of the process over one socket
// per address family. A reader goroutine dispatches replies by sequence.
type sockPinger struct {
	mu      sync.Mutex
	id      int
	seq     uint16
	socks   map[int]*icmpSock // keyed by family (4 or 6)
	modes   map[int]string
	pending map[uint32]*pendingEcho
	closed  bool
}

type icmpSock struct {
	conn       *icmp.PacketConn
	privileged bool
	family     int
}

type pendingEcho struct {
	ip net.IP
	ch chan time.Time
}

// NewICMPPinger returns the platform ICMP implementation.
func NewICMPPinger() ICMPPinger {
	return &sockPinger{
		id:      int(rand.Uint32() & 0xffff),
		socks:   map[int]*icmpSock{},
		modes:   map[int]string{},
		pending: map[uint32]*pendingEcho{},
	}
}

func (p *sockPinger) Mode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.modes[4]
}

// ProbeMode opens the IPv4 socket (if not yet open) and reports the mode.
func ProbeICMPMode(p ICMPPinger) string {
	if sp, ok := p.(*sockPinger); ok {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if _, err := sp.sockLocked(4); err != nil {
			return "none"
		}
		return sp.modes[4]
	}
	return p.Mode()
}

func (p *sockPinger) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, s := range p.socks {
		s.conn.Close()
	}
	p.socks = map[int]*icmpSock{}
	return nil
}

func familyOf(ip net.IP) int {
	if ip.To4() != nil {
		return 4
	}
	return 6
}

// sockLocked returns the socket for family, opening it on first use.
// Caller holds p.mu.
func (p *sockPinger) sockLocked(family int) (*icmpSock, error) {
	if s, ok := p.socks[family]; ok {
		return s, nil
	}
	if p.modes[family] == "none" {
		return nil, ErrICMPUnavailable
	}
	var tries [][2]string
	if family == 4 {
		tries = [][2]string{{"ip4:icmp", "0.0.0.0"}, {"udp4", "0.0.0.0"}}
	} else {
		tries = [][2]string{{"ip6:ipv6-icmp", "::"}, {"udp6", "::"}}
	}
	for i, t := range tries {
		c, err := icmp.ListenPacket(t[0], t[1])
		if err != nil {
			continue
		}
		s := &icmpSock{conn: c, privileged: i == 0, family: family}
		p.socks[family] = s
		if s.privileged {
			p.modes[family] = "raw"
		} else {
			p.modes[family] = "udp"
		}
		go p.readLoop(s)
		return s, nil
	}
	p.modes[family] = "none"
	return nil, ErrICMPUnavailable
}

func pendKey(family int, seq uint16) uint32 { return uint32(family)<<16 | uint32(seq) }

func (p *sockPinger) Ping(ctx context.Context, ip net.IP, size int, timeout time.Duration) (time.Duration, error) {
	family := familyOf(ip)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, net.ErrClosed
	}
	s, err := p.sockLocked(family)
	if err != nil {
		p.mu.Unlock()
		return 0, err
	}
	// Find a free sequence number (collisions only happen after 65536
	// outstanding probes, which never occurs with sane intervals).
	var seq uint16
	for i := 0; i < 65536; i++ {
		p.seq++
		if _, busy := p.pending[pendKey(family, p.seq)]; !busy {
			break
		}
	}
	seq = p.seq
	pe := &pendingEcho{ip: ip, ch: make(chan time.Time, 1)}
	key := pendKey(family, seq)
	p.pending[key] = pe
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		if p.pending[key] == pe {
			delete(p.pending, key)
		}
		p.mu.Unlock()
	}()

	var typ icmp.Type = ipv4.ICMPTypeEcho
	if family == 6 {
		typ = ipv6.ICMPTypeEchoRequest
	}
	msg := icmp.Message{Type: typ, Body: &icmp.Echo{ID: p.id, Seq: int(seq), Data: echoPayload(size)}}
	b, err := msg.Marshal(nil)
	if err != nil {
		return 0, err
	}
	var dst net.Addr = &net.IPAddr{IP: ip}
	if !s.privileged {
		dst = &net.UDPAddr{IP: ip}
	}
	start := time.Now()
	if _, err := s.conn.WriteTo(b, dst); err != nil {
		return 0, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case at := <-pe.ch:
		return at.Sub(start), nil
	case <-timer.C:
		return 0, ErrTimeout
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (p *sockPinger) readLoop(s *icmpSock) {
	buf := make([]byte, 1600)
	proto := 1
	if s.family == 6 {
		proto = 58
	}
	for {
		n, peer, err := s.conn.ReadFrom(buf)
		if err != nil {
			p.mu.Lock()
			closed := p.closed || p.socks[s.family] != s
			p.mu.Unlock()
			if closed {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		now := time.Now()
		m, err := icmp.ParseMessage(proto, buf[:n])
		if err != nil {
			continue
		}
		if m.Type != ipv4.ICMPTypeEchoReply && m.Type != ipv6.ICMPTypeEchoReply {
			continue
		}
		echo, ok := m.Body.(*icmp.Echo)
		if !ok {
			continue
		}
		// Unprivileged sockets get their ID rewritten by the kernel and only
		// receive their own replies, so the ID is checked for raw sockets only.
		if s.privileged && echo.ID != p.id {
			continue
		}
		key := pendKey(s.family, uint16(echo.Seq))
		p.mu.Lock()
		pe := p.pending[key]
		if pe != nil && peerIP(peer).Equal(pe.ip) {
			delete(p.pending, key)
		} else {
			pe = nil
		}
		p.mu.Unlock()
		if pe != nil {
			select {
			case pe.ch <- now:
			default:
			}
		}
	}
}

func peerIP(a net.Addr) net.IP {
	switch v := a.(type) {
	case *net.IPAddr:
		return v.IP
	case *net.UDPAddr:
		return v.IP
	}
	return nil
}
