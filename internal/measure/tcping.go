package measure

import (
	"context"
	"errors"
	"net"
	"runtime"
	"time"
)

// ErrRefused reports that the target answered the SYN with a RST. On
// non-Windows systems this still yields a valid RTT and counts as a reply.
var ErrRefused = errors.New("refused")

// refusedCountsAsReply is false on Windows because its TCP stack retries
// the SYN after a RST, which inflates the measured time by about a second.
var refusedCountsAsReply = runtime.GOOS != "windows"

// TCPPing measures the time needed to establish a TCP connection to addr
// ("host:port"). The connection is closed with SO_LINGER=0 (RST) right away
// so that no TIME_WAIT state accumulates on the probe.
func TCPPing(ctx context.Context, addr string, timeout time.Duration) (time.Duration, error) {
	d := net.Dialer{Timeout: timeout}
	start := time.Now()
	c, err := d.DialContext(ctx, "tcp", addr)
	rtt := time.Since(start)
	if err != nil {
		if isRefused(err) {
			if refusedCountsAsReply {
				return rtt, ErrRefused
			}
			return 0, ErrRefused
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return 0, ErrTimeout
		}
		return 0, err
	}
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
	return rtt, nil
}

// TCPPingSeries runs count TCP pings interval apart.
func TCPPingSeries(ctx context.Context, addr string, count int, interval, timeout time.Duration) ([]float64, error) {
	return runSeries(ctx, count, interval, func(ctx context.Context) (time.Duration, error) {
		return TCPPing(ctx, addr, timeout)
	})
}
