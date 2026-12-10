package probe

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"runtime"
	"sync"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

const (
	maxQueuedRounds = 50000
	maxQueuedTraces = 2000
	sendInterval    = 15 * time.Second
	sendChunk       = 2000
	helloInterval   = 10 * time.Minute
)

// Agent is a running probe.
type Agent struct {
	cfg    Config
	client *hubClient
	logf   func(string, ...any)

	env       *env
	responder *measure.Responder
	caps      proto.Caps

	keyMu   sync.RWMutex
	meshKey string
	auth    measure.EchoAuth

	mu      sync.Mutex
	runners map[string]*runner
	aggs    map[string]*aggregator
	version int64
	probeID int64

	outMu     sync.Mutex
	outRounds []proto.Round
	outTraces []proto.Trace
	dropped   int

	jobs     chan proto.Job
	jobsSeen map[int64]time.Time

	// SendInterval overrides the result upload interval (tests).
	SendInterval time.Duration
}

// NewAgent creates an agent. logger may be nil (standard logger).
func NewAgent(cfg Config, logger *log.Logger) (*Agent, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = log.New(os.Stderr, "[probe] ", log.LstdFlags)
	}
	a := &Agent{
		cfg:      cfg,
		client:   newHubClient(cfg),
		logf:     logger.Printf,
		runners:  map[string]*runner{},
		aggs:     map[string]*aggregator{},
		jobs:     make(chan proto.Job, 64),
		jobsSeen: map[int64]time.Time{},
	}
	a.env = &env{
		icmp:    measure.NewICMPPinger(),
		auth:    a.currentAuth,
		onTrace: a.queueTrace,
		logf:    a.logf,
	}
	return a, nil
}

func (a *Agent) currentAuth() (measure.EchoAuth, bool) {
	a.keyMu.RLock()
	defer a.keyMu.RUnlock()
	return a.auth, a.meshKey != ""
}

func (a *Agent) setMeshKey(k string) {
	if k == "" {
		return
	}
	a.keyMu.Lock()
	changed := k != a.meshKey
	a.meshKey, a.auth = k, measure.DeriveAuth(k)
	a.keyMu.Unlock()
	if changed && a.responder != nil {
		a.responder.SetMeshKey(k)
	}
}

// Run blocks until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	if a.cfg.ListenPort > 0 {
		r, err := measure.ListenResponder(fmt.Sprintf(":%d", a.cfg.ListenPort))
		if err != nil {
			a.logf("回显服务启动失败（端口 %d）: %v；A 级实测将无法连到本机", a.cfg.ListenPort, err)
		} else {
			a.responder = r
			defer r.Close()
		}
	}
	mode := measure.ProbeICMPMode(a.env.icmp)
	a.caps = proto.Caps{ICMP: mode, Trace: mode == "raw" || mode == "win", Responder: a.responder != nil}
	defer a.env.icmp.Close()
	a.logf("nettest 探针 %s 启动，汇总端 %s，ICMP 模式 %s", version.Version, a.cfg.Hub, mode)

	if err := a.helloUntilOK(ctx); err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, f := range []func(context.Context){a.pollLoop, a.sendLoop, a.jobLoop, a.helloLoop} {
		wg.Add(1)
		go func(f func(context.Context)) {
			defer wg.Done()
			f(ctx)
		}(f)
	}
	wg.Wait()
	// Stop all runners and try a last upload.
	a.mu.Lock()
	for k, r := range a.runners {
		r.stop()
		delete(a.runners, k)
	}
	a.mu.Unlock()
	a.collect(time.Now(), true)
	fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.flush(fctx)
	return nil
}

func (a *Agent) hello(ctx context.Context) error {
	host, _ := os.Hostname()
	resp, err := a.client.hello(ctx, proto.Hello{
		Version: version.Version, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host,
		ListenPort: a.cfg.ListenPort, TimeMs: time.Now().UnixMilli(), Caps: a.caps,
	})
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.probeID = resp.ProbeID
	a.mu.Unlock()
	a.setMeshKey(resp.MeshKey)
	return nil
}

func (a *Agent) helloUntilOK(ctx context.Context) error {
	backoff := time.Second
	for {
		err := a.hello(ctx)
		if err == nil {
			a.logf("已连接汇总端")
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := backoff
		if errors.Is(err, ErrUnauthorized) {
			wait = time.Minute
		}
		a.logf("连接汇总端失败: %v（%s 后重试）", err, wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

func (a *Agent) helloLoop(ctx context.Context) {
	t := time.NewTicker(helloInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := a.hello(ctx); err != nil && ctx.Err() == nil {
				a.logf("定期登记失败: %v", err)
			}
		}
	}
}

func (a *Agent) pollLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		a.mu.Lock()
		v := a.version
		a.mu.Unlock()
		resp, err := a.client.poll(ctx, v)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			wait := backoff
			if errors.Is(err, ErrUnauthorized) {
				wait = time.Minute
			}
			a.logf("拉取任务失败: %v（%s 后重试）", err, wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if resp.Version != v {
			a.applyTasks(ctx, resp.Tasks)
			a.mu.Lock()
			a.version = resp.Version
			a.mu.Unlock()
		}
		for _, j := range resp.Jobs {
			if _, seen := a.jobsSeen[j.ID]; seen {
				continue
			}
			a.jobsSeen[j.ID] = time.Now()
			select {
			case a.jobs <- j:
			default:
				a.logf("作业队列已满，丢弃作业 %d", j.ID)
			}
		}
		for id, at := range a.jobsSeen {
			if time.Since(at) > 24*time.Hour {
				delete(a.jobsSeen, id)
			}
		}
	}
}

// applyTasks starts, restarts and stops runners to match the task list.
func (a *Agent) applyTasks(ctx context.Context, tasks []proto.Task) {
	a.mu.Lock()
	defer a.mu.Unlock()
	want := map[string]proto.Task{}
	for _, t := range tasks {
		want[t.Key] = t
	}
	for key, r := range a.runners {
		t, ok := want[key]
		if ok && reflect.DeepEqual(t, r.task) {
			continue
		}
		r.stop()
		delete(a.runners, key)
		if !ok {
			if agg := a.aggs[key]; agg != nil {
				a.queueRounds(agg.collect(time.Now(), true))
				delete(a.aggs, key)
			}
		}
	}
	for key, t := range want {
		if _, running := a.runners[key]; running {
			continue
		}
		agg := a.aggs[key]
		if agg == nil && t.Type != proto.TaskTrace {
			agg = newAggregator(key, ms(t.TimeoutMs, 3*time.Second))
			a.aggs[key] = agg
		}
		a.runners[key] = startRunner(ctx, a.env, t, agg)
	}
	a.logf("任务已更新，共 %d 个", len(a.runners))
}

func (a *Agent) queueRounds(rs []proto.Round) {
	if len(rs) == 0 {
		return
	}
	a.outMu.Lock()
	a.outRounds = append(a.outRounds, rs...)
	if over := len(a.outRounds) - maxQueuedRounds; over > 0 {
		a.outRounds = append([]proto.Round(nil), a.outRounds[over:]...)
		a.dropped += over
	}
	a.outMu.Unlock()
}

func (a *Agent) queueTrace(t proto.Trace) {
	a.outMu.Lock()
	a.outTraces = append(a.outTraces, t)
	if over := len(a.outTraces) - maxQueuedTraces; over > 0 {
		a.outTraces = append([]proto.Trace(nil), a.outTraces[over:]...)
	}
	a.outMu.Unlock()
}

// collect moves closed minutes from the aggregators to the upload queue.
func (a *Agent) collect(now time.Time, force bool) {
	a.mu.Lock()
	aggs := make([]*aggregator, 0, len(a.aggs))
	for _, g := range a.aggs {
		aggs = append(aggs, g)
	}
	a.mu.Unlock()
	for _, g := range aggs {
		a.queueRounds(g.collect(now, force))
	}
}

// flush uploads queued results in chunks; unsent data stays queued.
func (a *Agent) flush(ctx context.Context) error {
	for {
		a.outMu.Lock()
		nr := min(len(a.outRounds), sendChunk)
		nt := min(len(a.outTraces), 200)
		batch := proto.Results{
			Rounds: append([]proto.Round(nil), a.outRounds[:nr]...),
			Traces: append([]proto.Trace(nil), a.outTraces[:nt]...),
		}
		a.outMu.Unlock()
		if nr == 0 && nt == 0 {
			return nil
		}
		if err := a.client.results(ctx, batch); err != nil {
			return err
		}
		a.outMu.Lock()
		a.outRounds = a.outRounds[nr:]
		a.outTraces = a.outTraces[nt:]
		dropped := a.dropped
		a.dropped = 0
		a.outMu.Unlock()
		if dropped > 0 {
			a.logf("汇总端长时间不可达，丢弃了 %d 条最旧的分钟记录", dropped)
		}
	}
}

func (a *Agent) sendLoop(ctx context.Context) {
	iv := sendInterval
	if a.SendInterval > 0 {
		iv = a.SendInterval
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			a.collect(now, false)
			if err := a.flush(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				if !failing {
					a.logf("上报结果失败: %v（数据已缓存，稍后补传）", err)
				}
				failing = true
			} else if failing {
				a.logf("上报恢复正常")
				failing = false
			}
		}
	}
}

func (a *Agent) jobLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-a.jobs:
			a.logf("开始作业 %d（%s）", j.ID, j.Type)
			res, err := runJob(ctx, a.env, j)
			if ctx.Err() != nil {
				return
			}
			jr := proto.JobResult{OK: err == nil, Result: res}
			if err != nil {
				jr.Error = err.Error()
			}
			for attempt := 0; attempt < 5; attempt++ {
				if err := a.client.jobResult(ctx, j.ID, jr); err == nil {
					break
				} else if ctx.Err() != nil {
					return
				} else {
					a.logf("回报作业 %d 结果失败: %v", j.ID, err)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Duration(attempt+1) * 3 * time.Second):
				}
			}
		}
	}
}
