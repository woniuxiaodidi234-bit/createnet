package measure

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// ErrICMPUnavailable is returned when the process cannot send ICMP echo
// requests (no raw socket permission and no unprivileged ping socket).
var ErrICMPUnavailable = errors.New("ICMP 不可用：需要 root、CAP_NET_RAW 或允许非特权 ping（net.ipv4.ping_group_range）")

// ErrTraceUnavailable is returned when traceroute cannot run.
var ErrTraceUnavailable = errors.New("路由追踪不可用：需要 root 或 CAP_NET_RAW 权限")

// ErrTimeout marks a probe that received no answer in time.
var ErrTimeout = errors.New("timeout")

// ICMPPinger sends ICMP echo requests. Implementations are safe for
// concurrent use.
type ICMPPinger interface {
	// Ping sends one echo request carrying size bytes of payload and waits
	// up to timeout for the reply.
	Ping(ctx context.Context, ip net.IP, size int, timeout time.Duration) (time.Duration, error)
	// Mode reports how ICMP is sent: "raw", "udp" (unprivileged datagram
	// socket), "win" (Windows IcmpSendEcho), "none" or "" when not yet probed.
	Mode() string
	Close() error
}

// ResolveIP resolves host to an IP address, preferring IPv4.
func ResolveIP(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", host, err)
	}
	for _, ip := range ips {
		if ip.To4() != nil {
			return ip, nil
		}
	}
	if len(ips) > 0 {
		return ips[0], nil
	}
	return nil, fmt.Errorf("解析 %s 没有得到地址", host)
}

func echoPayload(size int) []byte {
	if size < 8 {
		size = 8
	}
	if size > 1400 {
		size = 1400
	}
	b := make([]byte, size)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

// PingSeries pings ip count times at the given interval and returns the
// per-probe RTTs in ms (NaN for lost probes) plus the last error seen.
func PingSeries(ctx context.Context, p ICMPPinger, ip net.IP, count int, interval, timeout time.Duration, size int) ([]float64, error) {
	return runSeries(ctx, count, interval, func(ctx context.Context) (time.Duration, error) {
		return p.Ping(ctx, ip, size, timeout)
	})
}

// runSeries runs probe count times, interval apart, concurrently so that a
// slow reply does not delay the schedule. Results keep send order.
func runSeries(ctx context.Context, count int, interval time.Duration, probe func(context.Context) (time.Duration, error)) ([]float64, error) {
	type res struct {
		i   int
		rtt float64
		err error
	}
	out := make([]float64, count)
	ch := make(chan res, count)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	launched := 0
	for i := 0; i < count; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				goto wait
			case <-ticker.C:
			}
		}
		launched++
		go func(i int) {
			d, err := probe(ctx)
			r := res{i: i, err: err}
			if err != nil && !errors.Is(err, ErrRefused) {
				r.rtt = nan()
			} else {
				r.rtt = Ms(d)
			}
			ch <- r
		}(i)
	}
wait:
	var lastErr error
	for i := launched; i < count; i++ {
		out[i] = nan()
	}
	for i := 0; i < launched; i++ {
		r := <-ch
		out[r.i] = r.rtt
		if r.err != nil {
			lastErr = r.err
		}
	}
	return out, lastErr
}
