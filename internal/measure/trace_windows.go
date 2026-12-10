//go:build windows

package measure

import (
	"context"
	"sync"
	"time"
)

// Traceroute on Windows uses IcmpSendEcho with the TTL option, one
// goroutine per probe, so it needs no administrator rights.
func Traceroute(ctx context.Context, host string, opt TraceOptions) (*TraceResult, error) {
	opt.defaults()
	ip, err := ResolveIP(ctx, host)
	if err != nil {
		return nil, err
	}
	if ip.To4() == nil {
		return nil, ErrTraceUnavailable
	}
	var mu sync.Mutex
	var answers []traceAnswer
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for ttl := 1; ttl <= opt.MaxHops; ttl++ {
		for k := 0; k < opt.Probes; k++ {
			wg.Add(1)
			go func(ttl int) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-sem }()
				r, err := icmpSendEcho(ip, ttl, 32, opt.Wait)
				if err != nil || r.from == nil {
					return
				}
				var reached bool
				switch r.status {
				case ipSuccess, ipDestHostUnreach, ipDestNetUnreach:
					reached = true
				case ipTTLExpiredTransit:
				default:
					return
				}
				mu.Lock()
				answers = append(answers, traceAnswer{ttl: ttl, from: r.from, rtt: r.elapsed, reached: reached})
				mu.Unlock()
			}(ttl)
		}
		time.Sleep(2 * time.Millisecond)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return buildHops(ip, answers, opt.MaxHops, opt.Probes), nil
}
