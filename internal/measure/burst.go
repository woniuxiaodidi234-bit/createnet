package measure

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"
)

// BurstSecond is one second of a burst test timeline.
type BurstSecond struct {
	S    int      `json:"s"`
	Sent int      `json:"sent"`
	Lost int      `json:"lost"`
	RTT  *float64 `json:"rtt"` // average RTT of the second, ms
}

// BurstResult is the outcome of a UDP burst ("game traffic") test.
type BurstResult struct {
	Target      string        `json:"target"`
	Rate        int           `json:"rate"`
	DurationS   int           `json:"duration_s"`
	Size        int           `json:"size"`
	Sent        int           `json:"sent"`
	Recv        int           `json:"recv"`
	LossPct     float64       `json:"loss_pct"`
	UpLost      int           `json:"up_lost"`
	DownLost    int           `json:"down_lost"`
	UpLossPct   float64       `json:"up_loss_pct"`
	DownLossPct float64       `json:"down_loss_pct"`
	RTTMin      *float64      `json:"rtt_min"`
	RTTP50      *float64      `json:"rtt_p50"`
	RTTP95      *float64      `json:"rtt_p95"`
	RTTP99      *float64      `json:"rtt_p99"`
	RTTMax      *float64      `json:"rtt_max"`
	Jitter      *float64      `json:"jitter"`
	UpJitter    *float64      `json:"up_jitter"`
	DownJitter  *float64      `json:"down_jitter"`
	MaxBurst    int           `json:"max_burst"`
	BurstEvents int           `json:"burst_events"` // loss runs of 3 or more
	PerSec      []BurstSecond `json:"per_sec"`
}

// BurstOptions configures UDPBurst.
type BurstOptions struct {
	Rate     int           // packets per second, default 50
	Duration time.Duration // default 60s
	Size     int           // bytes, default 100
	Timeout  time.Duration // per packet, default 2s
}

// UDPBurst sends echo requests at a fixed rate and analyses the replies.
func UDPBurst(ctx context.Context, addr string, auth EchoAuth, o BurstOptions) (*BurstResult, error) {
	if o.Rate <= 0 {
		o.Rate = 50
	}
	if o.Rate > 1000 {
		o.Rate = 1000
	}
	if o.Duration <= 0 {
		o.Duration = 60 * time.Second
	}
	if o.Duration > 10*time.Minute {
		o.Duration = 10 * time.Minute
	}
	if o.Size <= 0 {
		o.Size = 100
	}
	if o.Timeout <= 0 {
		o.Timeout = 2 * time.Second
	}
	var mu sync.Mutex
	var samples []UDPSample
	cl, err := DialUDPEcho(addr, auth, o.Size, o.Timeout, func(s UDPSample) {
		mu.Lock()
		samples = append(samples, s)
		mu.Unlock()
	})
	if err != nil {
		return nil, err
	}
	start := time.Now()
	total := int(float64(o.Rate) * o.Duration.Seconds())
	interval := time.Second / time.Duration(o.Rate)
	tick := time.NewTicker(interval)
	sent := 0
loop:
	for sent < total {
		select {
		case <-ctx.Done():
			break loop
		case <-tick.C:
			_ = cl.Send()
			sent++
		}
	}
	tick.Stop()
	select {
	case <-ctx.Done():
	case <-time.After(o.Timeout + 200*time.Millisecond):
	}
	cl.Close()

	mu.Lock()
	defer mu.Unlock()
	res := analyzeBurst(samples, start)
	res.Target, res.Rate, res.DurationS, res.Size = addr, o.Rate, int(o.Duration.Seconds()), o.Size
	return res, ctx.Err()
}

func analyzeBurst(samples []UDPSample, start time.Time) *BurstResult {
	sort.Slice(samples, func(i, j int) bool { return samples[i].Seq < samples[j].Seq })
	res := &BurstResult{Sent: len(samples)}
	oks := make([]bool, len(samples))
	var rtts, ordered, upIPDV, downIPDV []float64
	type acc struct {
		sent, lost int
		rttSum     float64
		rttN       int
	}
	var secs []acc
	for i, s := range samples {
		oks[i] = s.OK
		sec := int(s.SentAt.Sub(start) / time.Second)
		if sec < 0 {
			sec = 0
		}
		for len(secs) <= sec {
			secs = append(secs, acc{})
		}
		secs[sec].sent++
		if !s.OK {
			secs[sec].lost++
			continue
		}
		res.Recv++
		r := Ms(s.RTT)
		rtts = append(rtts, r)
		ordered = append(ordered, r)
		secs[sec].rttSum += r
		secs[sec].rttN++
		res.UpLost += s.UpLost
		if !math.IsNaN(s.UpIPDV) {
			upIPDV = append(upIPDV, s.UpIPDV)
		}
		if !math.IsNaN(s.DownIPDV) {
			downIPDV = append(downIPDV, s.DownIPDV)
		}
	}
	lost := res.Sent - res.Recv
	if res.UpLost > lost {
		res.UpLost = lost
	}
	res.DownLost = lost - res.UpLost
	if res.Sent > 0 {
		res.LossPct = Round3(100 * float64(lost) / float64(res.Sent))
		res.UpLossPct = Round3(100 * float64(res.UpLost) / float64(res.Sent))
		res.DownLossPct = Round3(100 * float64(res.DownLost) / float64(res.Sent))
	}
	st := ComputeRTTStats(rtts)
	res.RTTMin, res.RTTP50, res.RTTP95, res.RTTP99, res.RTTMax = FloatPtr(st.Min), FloatPtr(st.P50), FloatPtr(st.P95), FloatPtr(st.P99), FloatPtr(st.Max)
	res.Jitter = FloatPtr(MeanAbsDiff(ordered))
	res.UpJitter = FloatPtr(Mean(upIPDV))
	res.DownJitter = FloatPtr(Mean(downIPDV))
	res.MaxBurst, res.BurstEvents = LossRuns(oks, 3)
	for i, a := range secs {
		bs := BurstSecond{S: i, Sent: a.sent, Lost: a.lost}
		if a.rttN > 0 {
			bs.RTT = FloatPtr(a.rttSum / float64(a.rttN))
		}
		res.PerSec = append(res.PerSec, bs)
	}
	return res
}

// UDPPingSeries sends count echo requests interval apart and returns the
// per-probe RTTs in ms (NaN when lost), ordered by sequence.
func UDPPingSeries(ctx context.Context, addr string, auth EchoAuth, count int, interval, timeout time.Duration, size int) ([]float64, error) {
	var mu sync.Mutex
	got := map[uint32]float64{}
	cl, err := DialUDPEcho(addr, auth, size, timeout, func(s UDPSample) {
		mu.Lock()
		if s.OK {
			got[s.Seq] = Ms(s.RTT)
		} else {
			got[s.Seq] = math.NaN()
		}
		mu.Unlock()
	})
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	sent := 0
	for sent < count {
		if sent > 0 {
			select {
			case <-ctx.Done():
				cl.Close()
				return nil, ctx.Err()
			case <-tick.C:
			}
		}
		_ = cl.Send()
		sent++
	}
	deadline := time.After(timeout + 200*time.Millisecond)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= sent {
			break
		}
		select {
		case <-deadline:
			goto done
		case <-time.After(20 * time.Millisecond):
		}
	}
done:
	cl.Close()
	mu.Lock()
	defer mu.Unlock()
	out := make([]float64, sent)
	for i := range out {
		if v, ok := got[uint32(i+1)]; ok {
			out[i] = v
		} else {
			out[i] = math.NaN()
		}
	}
	return out, nil
}
