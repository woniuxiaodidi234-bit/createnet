package measure

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"time"
)

// BWResult is the outcome of a bandwidth test.
type BWResult struct {
	Target       string    `json:"target"`
	Mode         string    `json:"mode"` // upload | download
	Streams      int       `json:"streams"`
	DurationS    float64   `json:"duration_s"`
	Bytes        int64     `json:"bytes"`
	Mbps         float64   `json:"mbps"`
	PerSecMbps   []float64 `json:"per_sec_mbps"`
	MinSecMbps   float64   `json:"min_sec_mbps"`
	StallSeconds int       `json:"stall_seconds"`
}

// BandwidthTest runs a TCP throughput test against a nettest responder.
func BandwidthTest(ctx context.Context, addr string, auth EchoAuth, mode string, dur time.Duration, streams int) (*BWResult, error) {
	var m uint8
	switch mode {
	case "upload", "":
		m, mode = bwModeUpload, "upload"
	case "download":
		m = bwModeDownload
	default:
		return nil, fmt.Errorf("未知的带宽测试模式 %q", mode)
	}
	if dur <= 0 {
		dur = 10 * time.Second
	}
	if dur > bwMaxDuration {
		dur = bwMaxDuration
	}
	if streams < 1 {
		streams = 1
	}
	if streams > 8 {
		streams = 8
	}
	per := make([][]int64, streams)
	errs := make([]error, streams)
	var wg sync.WaitGroup
	for i := 0; i < streams; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			per[i], errs[i] = bwStream(ctx, addr, auth, m, dur)
		}(i)
	}
	wg.Wait()
	var firstErr error
	ok := 0
	for i := range errs {
		if errs[i] == nil {
			ok++
		} else if firstErr == nil {
			firstErr = errs[i]
		}
	}
	if ok == 0 {
		return nil, firstErr
	}
	secs := int(dur / time.Second)
	if secs < 1 {
		secs = 1
	}
	sum := make([]int64, secs)
	var total int64
	for _, p := range per {
		for s, b := range p {
			total += b
			if s < secs {
				sum[s] += b
			}
		}
	}
	res := &BWResult{Target: addr, Mode: mode, Streams: streams, DurationS: dur.Seconds(), Bytes: total}
	res.Mbps = Round3(float64(total) * 8 / dur.Seconds() / 1e6)
	res.PerSecMbps = make([]float64, secs)
	vals := make([]float64, secs)
	for i, b := range sum {
		v := Round3(float64(b) * 8 / 1e6)
		res.PerSecMbps[i] = v
		vals[i] = v
	}
	sort.Float64s(vals)
	res.MinSecMbps = vals[0]
	med := Percentile(vals, 50)
	for _, v := range res.PerSecMbps {
		if v < med*0.1 {
			res.StallSeconds++
		}
	}
	return res, nil
}

func bwStream(ctx context.Context, addr string, auth EchoAuth, mode uint8, dur time.Duration) ([]int64, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write(marshalBWHeader(auth, bwHeader{Mode: mode, Duration: dur})); err != nil {
		return nil, err
	}
	var st [1]byte
	if _, err := io.ReadFull(c, st[:]); err != nil {
		return nil, fmt.Errorf("对端没有响应（端口不通或认证失败）: %w", err)
	}
	switch st[0] {
	case 0:
	case 1:
		return nil, errors.New("对端正忙（已有带宽测试在进行）")
	default:
		return nil, errors.New("对端拒绝了请求（认证失败或参数无效）")
	}
	_ = c.SetDeadline(time.Now().Add(dur + 20*time.Second))
	if mode == bwModeDownload {
		per, _ := countPerSecond(c, dur+10*time.Second)
		return per, nil
	}
	buf := make([]byte, 64*1024)
	end := time.Now().Add(dur)
	for time.Now().Before(end) {
		if _, err := c.Write(buf); err != nil {
			return nil, err
		}
	}
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("读取对端统计失败: %w", err)
	}
	var sum bwSummary
	if err := json.Unmarshal(line, &sum); err != nil {
		return nil, err
	}
	return sum.PerSec, nil
}
