package probe

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
)

// env is what task runners need from the agent.
type env struct {
	icmp    measure.ICMPPinger
	auth    func() (measure.EchoAuth, bool)
	onTrace func(proto.Trace)
	logf    func(string, ...any)
}

// runner executes one continuous task until stopped.
type runner struct {
	task   proto.Task
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *runner) stop() {
	r.cancel()
	<-r.done
}

func ms(v int, def time.Duration) time.Duration {
	if v <= 0 {
		return def
	}
	return time.Duration(v) * time.Millisecond
}

// errText converts a probe error into the text stored in a round. Plain
// timeouts are not errors: they are already counted as loss.
func errText(err error) string {
	if err == nil || errors.Is(err, measure.ErrTimeout) || errors.Is(err, context.Canceled) {
		return ""
	}
	if errors.Is(err, measure.ErrRefused) {
		return "refused"
	}
	return err.Error()
}

func startRunner(parent context.Context, e *env, t proto.Task, agg *aggregator) *runner {
	ctx, cancel := context.WithCancel(parent)
	r := &runner{task: t, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		switch t.Type {
		case proto.TaskICMP:
			runICMP(ctx, e, t, agg)
		case proto.TaskTCP:
			runTCP(ctx, e, t, agg)
		case proto.TaskUDP:
			runUDP(ctx, e, t, agg)
		case proto.TaskTrace:
			runTrace(ctx, e, t)
		default:
			e.logf("未知任务类型 %q（%s）", t.Type, t.Key)
			<-ctx.Done()
		}
	}()
	return r
}

// tickLoop calls fn every interval after a random initial offset that
// spreads probes of different tasks over time.
func tickLoop(ctx context.Context, interval time.Duration, fn func()) {
	offset := time.Duration(rand.Int64N(int64(interval)))
	select {
	case <-ctx.Done():
		return
	case <-time.After(offset):
	}
	fn()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
		}
	}
}

// resolver caches a DNS resolution for ten minutes.
type resolver struct {
	host string
	ip   net.IP
	at   time.Time
	err  error
}

func (r *resolver) get(ctx context.Context) (net.IP, error) {
	if r.ip != nil && time.Since(r.at) < 10*time.Minute {
		return r.ip, nil
	}
	ip, err := measure.ResolveIP(ctx, r.host)
	if err != nil {
		if r.ip != nil {
			return r.ip, nil // keep using the last good address
		}
		return nil, err
	}
	r.ip, r.at = ip, time.Now()
	return ip, nil
}

func runICMP(ctx context.Context, e *env, t proto.Task, agg *aggregator) {
	interval := ms(t.IntervalMs, 2*time.Second)
	timeout := ms(t.TimeoutMs, 2*time.Second)
	size := t.Size
	if size <= 0 {
		size = 56
	}
	res := &resolver{host: t.Host}
	tickLoop(ctx, interval, func() {
		sent := time.Now()
		ip, err := res.get(ctx)
		if err != nil {
			agg.add(sample{sentAt: sent, err: err.Error()})
			return
		}
		go func() {
			rtt, err := e.icmp.Ping(ctx, ip, size, timeout)
			if ctx.Err() != nil {
				return
			}
			agg.add(sample{sentAt: sent, ok: err == nil, rtt: measure.Ms(rtt), err: errText(err)})
		}()
	})
}

func runTCP(ctx context.Context, e *env, t proto.Task, agg *aggregator) {
	interval := ms(t.IntervalMs, 5*time.Second)
	timeout := ms(t.TimeoutMs, 3*time.Second)
	addr := t.Addr()
	tickLoop(ctx, interval, func() {
		sent := time.Now()
		go func() {
			rtt, err := measure.TCPPing(ctx, addr, timeout)
			if ctx.Err() != nil {
				return
			}
			ok := err == nil || (errors.Is(err, measure.ErrRefused) && rtt > 0)
			agg.add(sample{sentAt: sent, ok: ok, rtt: measure.Ms(rtt), err: errText(err)})
		}()
	})
}

func runUDP(ctx context.Context, e *env, t proto.Task, agg *aggregator) {
	interval := ms(t.IntervalMs, time.Second)
	timeout := ms(t.TimeoutMs, 2*time.Second)
	addr := t.Addr()
	var cl *measure.UDPEchoClient
	var clAuth measure.EchoAuth
	defer func() {
		if cl != nil {
			cl.Close()
		}
	}()
	onSample := func(s measure.UDPSample) {
		agg.add(sample{sentAt: s.SentAt, ok: s.OK, rtt: measure.Ms(s.RTT), udp: true, upLost: s.UpLost, upIPDV: s.UpIPDV, downIPDV: s.DownIPDV})
	}
	tickLoop(ctx, interval, func() {
		auth, ok := e.auth()
		if !ok {
			return // mesh key not known yet
		}
		if cl != nil && auth != clAuth {
			cl.Close()
			cl = nil
		}
		if cl == nil {
			c, err := measure.DialUDPEcho(addr, auth, t.Size, timeout, onSample)
			if err != nil {
				agg.add(sample{sentAt: time.Now(), udp: true, err: err.Error(), upIPDV: math.NaN(), downIPDV: math.NaN()})
				return
			}
			cl, clAuth = c, auth
		}
		_ = cl.Send()
	})
}

func runTrace(ctx context.Context, e *env, t proto.Task) {
	interval := ms(t.IntervalMs, 30*time.Minute)
	// First trace soon after start, then on the regular schedule.
	first := 5*time.Second + time.Duration(rand.Int64N(int64(55*time.Second)))
	select {
	case <-ctx.Done():
		return
	case <-time.After(first):
	}
	do := func() {
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := measure.Traceroute(tctx, t.Host, measure.TraceOptions{})
		if ctx.Err() != nil {
			return
		}
		tr := proto.Trace{Key: t.Key, TS: time.Now().Unix(), Dest: t.Host}
		if err != nil {
			tr.Err = err.Error()
		} else {
			tr.Dest, tr.Reached, tr.Hops = res.Dest, res.Reached, res.Hops
		}
		e.onTrace(tr)
	}
	do()
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			do()
		}
	}
}
