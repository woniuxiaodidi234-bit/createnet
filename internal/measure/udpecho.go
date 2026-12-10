package measure

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"sync"
	"time"
)

// UDP echo wire format (big endian), see docs/04 section 5.
const (
	EchoHeaderLen  = 48
	EchoMaxLen     = 1400
	EchoDefaultLen = 64
	echoTypeReq    = 1
	echoTypeReply  = 2
)

var echoMagic = [4]byte{'N', 'T', 'U', '1'}

// EchoAuth is the 8-byte authenticator carried by every echo / bandwidth
// request. It is derived from the hub's mesh key.
type EchoAuth [8]byte

// DeriveAuth derives the authenticator from a mesh key.
func DeriveAuth(meshKey string) EchoAuth {
	h := sha256.Sum256([]byte("nettest-echo-v1" + meshKey))
	var a EchoAuth
	copy(a[:], h[:8])
	return a
}

// EchoPacket is the decoded header of an echo request or reply.
type EchoPacket struct {
	Type    uint8
	Session uint64
	Seq     uint32
	SendNs  int64  // sender wall clock at send time
	RecvNs  int64  // responder wall clock at receive time (reply only)
	Count   uint32 // packets of this session received by the responder (reply only)
}

// MarshalHeader writes the header into b[:EchoHeaderLen]. Bytes after the
// header are left untouched (padding).
func (p *EchoPacket) MarshalHeader(b []byte, auth EchoAuth) {
	copy(b[0:4], echoMagic[:])
	copy(b[4:12], auth[:])
	b[12] = p.Type
	b[13], b[14], b[15] = 0, 0, 0
	binary.BigEndian.PutUint64(b[16:24], p.Session)
	binary.BigEndian.PutUint32(b[24:28], p.Seq)
	binary.BigEndian.PutUint64(b[28:36], uint64(p.SendNs))
	binary.BigEndian.PutUint64(b[36:44], uint64(p.RecvNs))
	binary.BigEndian.PutUint32(b[44:48], p.Count)
}

// ParseEcho decodes and authenticates a packet.
func ParseEcho(b []byte, auth EchoAuth) (EchoPacket, bool) {
	if len(b) < EchoHeaderLen || len(b) > EchoMaxLen {
		return EchoPacket{}, false
	}
	if [4]byte(b[0:4]) != echoMagic || EchoAuth(b[4:12]) != auth {
		return EchoPacket{}, false
	}
	return EchoPacket{
		Type:    b[12],
		Session: binary.BigEndian.Uint64(b[16:24]),
		Seq:     binary.BigEndian.Uint32(b[24:28]),
		SendNs:  int64(binary.BigEndian.Uint64(b[28:36])),
		RecvNs:  int64(binary.BigEndian.Uint64(b[36:44])),
		Count:   binary.BigEndian.Uint32(b[44:48]),
	}, true
}

func clampEchoSize(size int) int {
	if size <= 0 {
		return EchoDefaultLen
	}
	if size < EchoHeaderLen {
		return EchoHeaderLen
	}
	if size > EchoMaxLen {
		return EchoMaxLen
	}
	return size
}

// UDPSample is the outcome of one UDP echo probe.
type UDPSample struct {
	Seq    uint32
	SentAt time.Time
	OK     bool
	RTT    time.Duration
	// UpLost is the number of upstream (sender→responder) losses detected
	// in the sequence span closed by this reply.
	UpLost int
	// UpIPDV / DownIPDV are |Δ one-way delay| in ms relative to the
	// previous in-order reply; NaN when unavailable.
	UpIPDV   float64
	DownIPDV float64
}

type udpPending struct {
	sent     time.Time
	sentWall int64
}

// UDPEchoClient sends echo requests to one responder and reports every
// probe outcome through the out callback (called from internal goroutines;
// it must be safe for concurrent use).
type UDPEchoClient struct {
	conn    *net.UDPConn
	auth    EchoAuth
	session uint64
	size    int
	timeout time.Duration
	out     func(UDPSample)

	mu         sync.Mutex
	seq        uint32
	pending    map[uint32]udpPending
	haveLast   bool
	lastSeq    uint32
	lastCount  uint32
	haveOneWay bool
	lastUp     int64
	lastDown   int64

	done chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

// DialUDPEcho creates a client for the responder at addr ("host:port").
func DialUDPEcho(addr string, auth EchoAuth, size int, timeout time.Duration, out func(UDPSample)) (*UDPEchoClient, error) {
	raddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return nil, err
	}
	var sid [8]byte
	_, _ = rand.Read(sid[:])
	c := &UDPEchoClient{
		conn:    conn,
		auth:    auth,
		session: binary.BigEndian.Uint64(sid[:]),
		size:    clampEchoSize(size),
		timeout: timeout,
		out:     out,
		pending: map[uint32]udpPending{},
		done:    make(chan struct{}),
	}
	c.wg.Add(2)
	go c.readLoop()
	go c.reapLoop()
	return c, nil
}

// Send transmits the next echo request.
func (c *UDPEchoClient) Send() error {
	buf := make([]byte, c.size)
	c.mu.Lock()
	c.seq++
	seq := c.seq
	now := time.Now()
	c.pending[seq] = udpPending{sent: now, sentWall: now.UnixNano()}
	c.mu.Unlock()
	p := EchoPacket{Type: echoTypeReq, Session: c.session, Seq: seq, SendNs: now.UnixNano()}
	p.MarshalHeader(buf, c.auth)
	_, err := c.conn.Write(buf)
	if err != nil {
		// Keep the pending entry: it will be reported as lost, which is what
		// a send failure means for the measurement.
		return err
	}
	return nil
}

// Close stops the client. Outstanding probes are reported as lost.
func (c *UDPEchoClient) Close() {
	c.once.Do(func() {
		close(c.done)
		c.conn.Close()
		c.wg.Wait()
		c.mu.Lock()
		rest := c.pending
		c.pending = map[uint32]udpPending{}
		c.mu.Unlock()
		for seq, p := range rest {
			c.out(UDPSample{Seq: seq, SentAt: p.sent, OK: false, UpIPDV: math.NaN(), DownIPDV: math.NaN()})
		}
	})
}

func (c *UDPEchoClient) readLoop() {
	defer c.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, err := c.conn.Read(buf)
		if err != nil {
			select {
			case <-c.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// ICMP port unreachable surfaces as a read error on connected
			// UDP sockets; just keep reading.
			time.Sleep(5 * time.Millisecond)
			continue
		}
		now := time.Now()
		p, ok := ParseEcho(buf[:n], c.auth)
		if !ok || p.Type != echoTypeReply || p.Session != c.session {
			continue
		}
		c.mu.Lock()
		pend, found := c.pending[p.Seq]
		if !found {
			c.mu.Unlock()
			continue // late duplicate or already reported lost
		}
		delete(c.pending, p.Seq)
		s := UDPSample{Seq: p.Seq, SentAt: pend.sent, OK: true, RTT: now.Sub(pend.sent), UpIPDV: math.NaN(), DownIPDV: math.NaN()}
		if !c.haveLast || p.Seq > c.lastSeq {
			// Upstream losses in the span (lastSeq, Seq].
			var span, got int64
			if c.haveLast {
				span = int64(p.Seq - c.lastSeq)
				got = int64(p.Count) - int64(c.lastCount)
			} else {
				span = int64(p.Seq)
				got = int64(p.Count)
			}
			// A counter that went backwards means the responder restarted;
			// only re-baseline in that case.
			if lost := span - got; lost > 0 && got >= 0 {
				s.UpLost = int(lost)
			}
			c.haveLast, c.lastSeq, c.lastCount = true, p.Seq, p.Count
			up := p.RecvNs - pend.sentWall
			down := now.UnixNano() - p.RecvNs
			if c.haveOneWay {
				s.UpIPDV = math.Abs(float64(up-c.lastUp)) / 1e6
				s.DownIPDV = math.Abs(float64(down-c.lastDown)) / 1e6
			}
			c.haveOneWay, c.lastUp, c.lastDown = true, up, down
		}
		c.mu.Unlock()
		c.out(s)
	}
}

func (c *UDPEchoClient) reapLoop() {
	defer c.wg.Done()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case now := <-tick.C:
			var lost []UDPSample
			c.mu.Lock()
			for seq, p := range c.pending {
				if now.Sub(p.sent) > c.timeout {
					delete(c.pending, seq)
					lost = append(lost, UDPSample{Seq: seq, SentAt: p.sent, OK: false, UpIPDV: math.NaN(), DownIPDV: math.NaN()})
				}
			}
			c.mu.Unlock()
			for _, s := range lost {
				c.out(s)
			}
		}
	}
}
