package hub

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/proto"
)

// TestRecomputeSerialized: a recompute that read the configuration before
// a probe's hello must not publish after the recompute of that hello and
// leave the older task list in place. This happened when several probes
// said hello at once (after a hub restart): the origin could lose its
// task to the relay until the next configuration change.
func TestRecomputeSerialized(t *testing.T) {
	th := startHub(t, t.TempDir())
	var p created
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "本地", "role": "origin"}, &p)
	o := p.ID
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "落地", "role": "landing"}, &p)
	l := p.ID
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "中转", "role": "relay"}, &p)
	r := p.ID
	th.mustAdmin("POST", "/api/plans", map[string]any{"name": "方案", "origin_probe_id": o, "landing_probe_id": l}, &p)
	th.mustAdmin("POST", "/api/candidates", map[string]any{"name": "中转", "type": "nat", "relay_probe_id": r}, &p)

	p2p := proto.P2PKey(o, r)
	hasP2P := func() bool {
		_, tasks, _ := th.tasksFor(o)
		for _, tk := range tasks {
			if tk.Key == p2p {
				return true
			}
		}
		return false
	}
	if hasP2P() {
		t.Fatal("the relay has no address yet, but the origin already has a task to it")
	}

	// A reads the configuration while the relay has no address and is
	// held between the read and the publish.
	read, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool // not sync.Once: its other callers would wait too
	th.testHookRecompute = func() {
		if first.CompareAndSwap(false, true) {
			close(read)
			<-release
		}
	}
	aDone := make(chan struct{})
	go func() {
		defer close(aDone)
		if err := th.recompute(); err != nil {
			t.Error(err)
		}
	}()
	<-read

	// Meanwhile the relay says hello: its address is stored and B
	// recomputes.
	relay, err := th.Store().Probe(r)
	if err != nil {
		t.Fatal(err)
	}
	relay.RemoteIP, relay.ListenPort = "127.0.0.1", 9481
	if err := th.Store().UpdateProbeHello(&relay); err != nil {
		t.Fatal(err)
	}
	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		if err := th.recompute(); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-bDone: // unserialized: B publishes before A
	case <-time.After(200 * time.Millisecond): // serialized: B waits for A
	}
	close(release)
	<-aDone
	<-bDone
	if !hasP2P() {
		t.Fatal("an older task list was published last: the origin lost its task to the relay")
	}
}
