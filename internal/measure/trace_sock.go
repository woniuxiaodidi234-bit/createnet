//go:build !windows

package measure

import (
	"context"
	"encoding/binary"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// Traceroute sends ICMP echo requests with increasing TTL. All TTLs are
// probed at once and answers are collected for opt.Wait, so a full trace
// takes about three seconds. It needs a raw ICMP socket.
func Traceroute(ctx context.Context, host string, opt TraceOptions) (*TraceResult, error) {
	opt.defaults()
	ip, err := ResolveIP(ctx, host)
	if err != nil {
		return nil, err
	}
	family := familyOf(ip)
	network, laddr, proto := "ip4:icmp", "0.0.0.0", 1
	var echoType icmp.Type = ipv4.ICMPTypeEcho
	if family == 6 {
		network, laddr, proto = "ip6:ipv6-icmp", "::", 58
		echoType = ipv6.ICMPTypeEchoRequest
	}
	conn, err := icmp.ListenPacket(network, laddr)
	if err != nil {
		return nil, ErrTraceUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	id := int(rand.Uint32() & 0xffff)
	var mu sync.Mutex
	sentAt := map[int]time.Time{} // seq -> send time
	seqTTL := func(seq int) int { return seq / 8 }
	payload := echoPayload(32)

	// The reader runs while probes are still being sent so that receive
	// timestamps are taken as soon as answers arrive.
	answersCh := make(chan []traceAnswer, 1)
	_ = conn.SetReadDeadline(time.Now().Add(opt.Wait + time.Duration(opt.MaxHops)*3*time.Millisecond))
	go func() {
		var answers []traceAnswer
		seen := map[int]bool{}
		reachedTTL := 0
		buf := make([]byte, 1600)
		for {
			n, peer, err := conn.ReadFrom(buf)
			if err != nil {
				break
			}
			now := time.Now()
			m, err := icmp.ParseMessage(proto, buf[:n])
			if err != nil {
				continue
			}
			var seq int
			var reached bool
			switch body := m.Body.(type) {
			case *icmp.Echo:
				if (m.Type != ipv4.ICMPTypeEchoReply && m.Type != ipv6.ICMPTypeEchoReply) || body.ID != id {
					continue
				}
				seq, reached = body.Seq, true
			case *icmp.TimeExceeded:
				s, ok := innerEchoSeq(body.Data, family, id)
				if !ok {
					continue
				}
				seq = s
			case *icmp.DstUnreach:
				s, ok := innerEchoSeq(body.Data, family, id)
				if !ok {
					continue
				}
				seq, reached = s, true
			default:
				continue
			}
			mu.Lock()
			t0, ok := sentAt[seq]
			mu.Unlock()
			if !ok || seen[seq] {
				continue
			}
			seen[seq] = true
			ttl := seqTTL(seq)
			answers = append(answers, traceAnswer{ttl: ttl, from: peerIP(peer), rtt: now.Sub(t0), reached: reached})
			if reached && (reachedTTL == 0 || ttl < reachedTTL) {
				reachedTTL = ttl
			}
			if reachedTTL > 0 && allAnswered(seen, reachedTTL, opt.Probes) {
				break
			}
		}
		answersCh <- answers
	}()

	for ttl := 1; ttl <= opt.MaxHops; ttl++ {
		var err error
		if family == 4 {
			err = conn.IPv4PacketConn().SetTTL(ttl)
		} else {
			err = conn.IPv6PacketConn().SetHopLimit(ttl)
		}
		if err != nil {
			conn.Close()
			<-answersCh
			return nil, err
		}
		for k := 0; k < opt.Probes; k++ {
			seq := ttl*8 + k
			msg := icmp.Message{Type: echoType, Body: &icmp.Echo{ID: id, Seq: seq, Data: payload}}
			b, err := msg.Marshal(nil)
			if err != nil {
				continue
			}
			mu.Lock()
			sentAt[seq] = time.Now()
			mu.Unlock()
			_, _ = conn.WriteTo(b, &net.IPAddr{IP: ip})
		}
		time.Sleep(2 * time.Millisecond)
	}
	answers := <-answersCh
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return buildHops(ip, answers, opt.MaxHops, opt.Probes), nil
}

func allAnswered(seen map[int]bool, upTo, probes int) bool {
	for ttl := 1; ttl <= upTo; ttl++ {
		for k := 0; k < probes; k++ {
			if !seen[ttl*8+k] {
				return false
			}
		}
	}
	return true
}

// innerEchoSeq extracts the sequence number of our echo request quoted in
// an ICMP error message.
func innerEchoSeq(data []byte, family, id int) (int, bool) {
	var icmpHdr []byte
	if family == 4 {
		if len(data) < 20 {
			return 0, false
		}
		ihl := int(data[0]&0x0f) * 4
		if ihl < 20 || len(data) < ihl+8 {
			return 0, false
		}
		icmpHdr = data[ihl:]
		if icmpHdr[0] != 8 { // echo request
			return 0, false
		}
	} else {
		if len(data) < 48 || data[6] != 58 {
			return 0, false
		}
		icmpHdr = data[40:]
		if icmpHdr[0] != 128 {
			return 0, false
		}
	}
	if int(binary.BigEndian.Uint16(icmpHdr[4:6])) != id {
		return 0, false
	}
	return int(binary.BigEndian.Uint16(icmpHdr[6:8])), true
}
