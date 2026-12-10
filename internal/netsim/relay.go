// Package netsim provides a UDP relay that injects delay, jitter and loss.
// It exists only for tests and local development (the kernel netem module
// is not always available); production code must not use it.
package netsim

import (
	"math/rand/v2"
	"net"
	"sync"
	"time"
)

// Impairment describes what happens to packets in one direction.
type Impairment struct {
	Loss   float64       // drop probability 0..1
	Delay  time.Duration // fixed one-way delay
	Jitter time.Duration // uniform extra delay in [0, Jitter)
}

// UDPRelay forwards datagrams between clients and one upstream address.
type UDPRelay struct {
	conn     *net.UDPConn
	upstream *net.UDPAddr

	mu      sync.Mutex
	up      Impairment // client -> upstream
	down    Impairment // upstream -> client
	clients map[string]*relayClient
	closed  bool
}

type relayClient struct {
	addr *net.UDPAddr
	conn *net.UDPConn // dedicated upstream socket
}

// NewUDPRelay listens on 127.0.0.1 (random port) and relays to upstream.
func NewUDPRelay(upstream string, up, down Impairment) (*UDPRelay, error) {
	ua, err := net.ResolveUDPAddr("udp", upstream)
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	r := &UDPRelay{conn: c, upstream: ua, up: up, down: down, clients: map[string]*relayClient{}}
	go r.loop()
	return r, nil
}

// Addr returns the relay's listening address.
func (r *UDPRelay) Addr() string { return r.conn.LocalAddr().String() }

// Set changes the impairments.
func (r *UDPRelay) Set(up, down Impairment) {
	r.mu.Lock()
	r.up, r.down = up, down
	r.mu.Unlock()
}

// Close stops the relay.
func (r *UDPRelay) Close() {
	r.mu.Lock()
	r.closed = true
	for _, c := range r.clients {
		c.conn.Close()
	}
	r.mu.Unlock()
	r.conn.Close()
}

func (r *UDPRelay) loop() {
	buf := make([]byte, 2048)
	for {
		n, from, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		cl := r.clients[from.String()]
		if cl == nil {
			uc, err := net.DialUDP("udp", nil, r.upstream)
			if err != nil {
				r.mu.Unlock()
				continue
			}
			cl = &relayClient{addr: from, conn: uc}
			r.clients[from.String()] = cl
			go r.downLoop(cl)
		}
		imp := r.up
		r.mu.Unlock()
		deliver(imp, func() { _, _ = cl.conn.Write(pkt) })
	}
}

func (r *UDPRelay) downLoop(cl *relayClient) {
	buf := make([]byte, 2048)
	for {
		n, err := cl.conn.Read(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)
		r.mu.Lock()
		imp := r.down
		r.mu.Unlock()
		deliver(imp, func() { _, _ = r.conn.WriteToUDP(pkt, cl.addr) })
	}
}

func deliver(imp Impairment, send func()) {
	if imp.Loss > 0 && rand.Float64() < imp.Loss {
		return
	}
	d := imp.Delay
	if imp.Jitter > 0 {
		d += time.Duration(rand.Int64N(int64(imp.Jitter)))
	}
	if d <= 0 {
		send()
		return
	}
	time.AfterFunc(d, send)
}
