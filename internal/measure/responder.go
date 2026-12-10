package measure

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Responder serves UDP echo and TCP bandwidth tests on one port number.
// It answers only requests carrying the authenticator derived from the
// mesh key (see SetMeshKey); until a key is set every request is dropped.
type Responder struct {
	udp *net.UDPConn
	ln  net.Listener

	auth atomic.Pointer[EchoAuth]

	mu       sync.Mutex
	sessions map[uint64]*echoSession

	bwSlots chan struct{}
	closed  atomic.Bool
	wg      sync.WaitGroup
	done    chan struct{}
}

type echoSession struct {
	count uint32
	last  time.Time
}

const (
	maxEchoSessions = 4096
	sessionIdle     = 5 * time.Minute
	bwMaxDuration   = 60 * time.Second
	bwMaxParallel   = 2
	bwHeaderLen     = 32
	bwModeUpload    = 1
	bwModeDownload  = 2
)

var bwMagic = [4]byte{'N', 'T', 'B', '1'}

// ListenResponder binds UDP and TCP on addr (for example ":9481").
func ListenResponder(addr string) (*Responder, error) {
	uaddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	u, err := net.ListenUDP("udp", uaddr)
	if err != nil {
		return nil, err
	}
	// Bind TCP to the same port UDP actually got (matters when addr uses port 0).
	tcpAddr := &net.TCPAddr{IP: uaddr.IP, Port: u.LocalAddr().(*net.UDPAddr).Port, Zone: uaddr.Zone}
	ln, err := net.ListenTCP("tcp", tcpAddr)
	if err != nil {
		u.Close()
		return nil, err
	}
	r := &Responder{
		udp:      u,
		ln:       ln,
		sessions: map[uint64]*echoSession{},
		bwSlots:  make(chan struct{}, bwMaxParallel),
		done:     make(chan struct{}),
	}
	r.wg.Add(3)
	go r.udpLoop()
	go r.tcpLoop()
	go r.gcLoop()
	return r, nil
}

// SetMeshKey enables the responder with the given mesh key.
func (r *Responder) SetMeshKey(key string) {
	a := DeriveAuth(key)
	r.auth.Store(&a)
}

// Port returns the bound port.
func (r *Responder) Port() int { return r.udp.LocalAddr().(*net.UDPAddr).Port }

// Close stops the responder.
func (r *Responder) Close() error {
	if r.closed.Swap(true) {
		return nil
	}
	close(r.done)
	r.udp.Close()
	r.ln.Close()
	r.wg.Wait()
	return nil
}

func (r *Responder) udpLoop() {
	defer r.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, addr, err := r.udp.ReadFromUDP(buf)
		if err != nil {
			if r.closed.Load() {
				return
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		auth := r.auth.Load()
		if auth == nil {
			continue
		}
		p, ok := ParseEcho(buf[:n], *auth)
		if !ok || p.Type != echoTypeReq {
			continue
		}
		now := time.Now()
		p.Count = r.bump(p.Session, now)
		p.Type = echoTypeReply
		p.RecvNs = now.UnixNano()
		p.MarshalHeader(buf[:n], *auth)
		_, _ = r.udp.WriteToUDP(buf[:n], addr)
	}
}

func (r *Responder) bump(id uint64, now time.Time) uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.sessions[id]
	if s == nil {
		if len(r.sessions) >= maxEchoSessions {
			r.evictLocked(now)
		}
		s = &echoSession{}
		r.sessions[id] = s
	}
	s.count++
	s.last = now
	return s.count
}

// evictLocked drops idle sessions, or the least recently used one when
// none is idle.
func (r *Responder) evictLocked(now time.Time) {
	var oldestID uint64
	var oldest time.Time
	first := true
	for id, s := range r.sessions {
		if now.Sub(s.last) > sessionIdle {
			delete(r.sessions, id)
			continue
		}
		if first || s.last.Before(oldest) {
			oldestID, oldest, first = id, s.last, false
		}
	}
	if len(r.sessions) >= maxEchoSessions && !first {
		delete(r.sessions, oldestID)
	}
}

func (r *Responder) gcLoop() {
	defer r.wg.Done()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-r.done:
			return
		case now := <-t.C:
			r.mu.Lock()
			for id, s := range r.sessions {
				if now.Sub(s.last) > sessionIdle {
					delete(r.sessions, id)
				}
			}
			r.mu.Unlock()
		}
	}
}

func (r *Responder) tcpLoop() {
	defer r.wg.Done()
	for {
		c, err := r.ln.Accept()
		if err != nil {
			if r.closed.Load() {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		go r.handleTCP(c)
	}
}

type bwHeader struct {
	Mode     uint8
	Duration time.Duration
}

func marshalBWHeader(auth EchoAuth, h bwHeader) []byte {
	b := make([]byte, bwHeaderLen)
	copy(b[0:4], bwMagic[:])
	copy(b[4:12], auth[:])
	b[12] = h.Mode
	binary.BigEndian.PutUint32(b[16:20], uint32(h.Duration/time.Millisecond))
	return b
}

func parseBWHeader(b []byte, auth EchoAuth) (bwHeader, bool) {
	if len(b) != bwHeaderLen || [4]byte(b[0:4]) != bwMagic || EchoAuth(b[4:12]) != auth {
		return bwHeader{}, false
	}
	h := bwHeader{Mode: b[12], Duration: time.Duration(binary.BigEndian.Uint32(b[16:20])) * time.Millisecond}
	if h.Mode != bwModeUpload && h.Mode != bwModeDownload {
		return bwHeader{}, false
	}
	if h.Duration <= 0 || h.Duration > bwMaxDuration {
		return bwHeader{}, false
	}
	return h, true
}

// bwSummary is what the responder returns after an upload test.
type bwSummary struct {
	Bytes  int64   `json:"bytes"`
	PerSec []int64 `json:"per_sec"`
}

func (r *Responder) handleTCP(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	hdr := make([]byte, bwHeaderLen)
	if _, err := io.ReadFull(c, hdr); err != nil {
		return
	}
	auth := r.auth.Load()
	if auth == nil {
		return
	}
	h, ok := parseBWHeader(hdr, *auth)
	if !ok {
		_, _ = c.Write([]byte{2})
		return
	}
	select {
	case r.bwSlots <- struct{}{}:
		defer func() { <-r.bwSlots }()
	default:
		_, _ = c.Write([]byte{1})
		return
	}
	if _, err := c.Write([]byte{0}); err != nil {
		return
	}
	_ = c.SetDeadline(time.Now().Add(h.Duration + 15*time.Second))
	switch h.Mode {
	case bwModeUpload:
		perSec, total := countPerSecond(c, h.Duration+5*time.Second)
		out, _ := json.Marshal(bwSummary{Bytes: total, PerSec: perSec})
		_, _ = c.Write(append(out, '\n'))
	case bwModeDownload:
		buf := make([]byte, 64*1024)
		end := time.Now().Add(h.Duration)
		for time.Now().Before(end) {
			if _, err := c.Write(buf); err != nil {
				return
			}
		}
	}
}

// countPerSecond reads until EOF (or the limit) and returns the bytes
// received in each second since the first byte arrived.
func countPerSecond(c net.Conn, limit time.Duration) ([]int64, int64) {
	buf := make([]byte, 64*1024)
	var per []int64
	var total int64
	var start time.Time
	deadline := time.Now().Add(limit)
	for {
		if time.Now().After(deadline) {
			break
		}
		n, err := c.Read(buf)
		if n > 0 {
			now := time.Now()
			if start.IsZero() {
				start = now
			}
			idx := int(now.Sub(start) / time.Second)
			if idx > 120 {
				idx = 120
			}
			for len(per) <= idx {
				per = append(per, 0)
			}
			per[idx] += int64(n)
			total += int64(n)
		}
		if err != nil {
			// EOF or any other error ends the stream; partial data still counts.
			break
		}
	}
	return per, total
}
