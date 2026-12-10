package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
)

// runJob executes an on-demand job and returns its JSON result.
func runJob(ctx context.Context, e *env, j proto.Job) (json.RawMessage, error) {
	var res any
	var err error
	switch j.Type {
	case proto.JobUDPBurst:
		var p proto.UDPBurstParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return nil, err
		}
		auth, ok := e.auth()
		if !ok {
			return nil, errors.New("还没有从汇总端拿到 mesh_key")
		}
		res, err = measure.UDPBurst(ctx, proto.JoinHostPort(p.Host, p.Port), auth, measure.BurstOptions{
			Rate: p.Rate, Duration: time.Duration(p.DurationS) * time.Second, Size: p.Size,
		})
	case proto.JobBW:
		var p proto.BWParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return nil, err
		}
		auth, ok := e.auth()
		if !ok {
			return nil, errors.New("还没有从汇总端拿到 mesh_key")
		}
		res, err = measure.BandwidthTest(ctx, proto.JoinHostPort(p.Host, p.Port), auth, p.Mode, time.Duration(p.DurationS)*time.Second, p.Streams)
	case proto.JobTrace:
		var p proto.TraceParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return nil, err
		}
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err = measure.Traceroute(tctx, p.Host, measure.TraceOptions{})
	case proto.JobPing:
		var p proto.PingParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return nil, err
		}
		res, err = runPingJob(ctx, e, p)
	default:
		return nil, fmt.Errorf("不支持的作业类型 %q", j.Type)
	}
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(res)
	return b, err
}

func runPingJob(ctx context.Context, e *env, p proto.PingParams) (measure.PingSummary, error) {
	if p.Count <= 0 || p.Count > 100 {
		p.Count = 10
	}
	interval, timeout := time.Second, 2*time.Second
	var rtts []float64
	var err error
	target := p.Host
	switch p.Method {
	case "", proto.TaskICMP:
		p.Method = proto.TaskICMP
		ip, rerr := measure.ResolveIP(ctx, p.Host)
		if rerr != nil {
			return measure.PingSummary{}, rerr
		}
		rtts, err = measure.PingSeries(ctx, e.icmp, ip, p.Count, interval, timeout, 56)
	case proto.TaskTCP:
		target = proto.JoinHostPort(p.Host, p.Port)
		rtts, err = measure.TCPPingSeries(ctx, target, p.Count, interval, timeout)
	case proto.TaskUDP:
		auth, ok := e.auth()
		if !ok {
			return measure.PingSummary{}, errors.New("还没有从汇总端拿到 mesh_key")
		}
		target = proto.JoinHostPort(p.Host, p.Port)
		rtts, err = measure.UDPPingSeries(ctx, target, auth, p.Count, interval, timeout, 64)
	default:
		return measure.PingSummary{}, fmt.Errorf("不支持的方法 %q", p.Method)
	}
	s := measure.Summarize(target, p.Method, rtts)
	if err != nil && s.Recv == 0 {
		s.Error = err.Error()
	}
	return s, nil
}
