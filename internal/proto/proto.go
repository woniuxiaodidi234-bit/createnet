// Package proto defines the JSON structures exchanged between the hub and
// the probes (see docs/04 sections 3.3 and 4).
package proto

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
)

// Probe roles.
const (
	RoleOrigin  = "origin"
	RoleLanding = "landing"
	RoleRelay   = "relay"
)

// Task types.
const (
	TaskICMP  = "icmp"
	TaskTCP   = "tcp"
	TaskUDP   = "udp"
	TaskTrace = "trace"
)

// Job types.
const (
	JobUDPBurst = "udpburst"
	JobBW       = "bw"
	JobTrace    = "trace"
	JobPing     = "ping"
)

// Caps reports what a probe can do on its platform.
type Caps struct {
	ICMP      string `json:"icmp"`      // raw | udp | win | none
	Trace     bool   `json:"trace"`     // traceroute permitted
	Responder bool   `json:"responder"` // echo responder listening
}

// Hello is sent by a probe when it starts (and periodically).
type Hello struct {
	Version    string `json:"version"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Hostname   string `json:"hostname"`
	ListenPort int    `json:"listen_port"`
	TimeMs     int64  `json:"time_ms"`
	Caps       Caps   `json:"caps"`
}

// HelloResp is the hub's answer to Hello.
type HelloResp struct {
	ProbeID      int64  `json:"probe_id"`
	Name         string `json:"name"`
	Role         string `json:"role"`
	MeshKey      string `json:"mesh_key"`
	ServerTimeMs int64  `json:"server_time_ms"`
}

// Task is a continuous measurement assigned to a probe.
type Task struct {
	Key        string `json:"key"`
	Type       string `json:"type"`
	Host       string `json:"host"`
	Port       int    `json:"port,omitempty"`
	IntervalMs int    `json:"interval_ms"`
	TimeoutMs  int    `json:"timeout_ms"`
	Size       int    `json:"size,omitempty"`
}

// Addr returns host:port for tcp/udp tasks.
func (t Task) Addr() string { return JoinHostPort(t.Host, t.Port) }

// Job is an on-demand measurement.
type Job struct {
	ID     int64           `json:"id"`
	Type   string          `json:"type"`
	Params json.RawMessage `json:"params"`
}

// PollResp is returned by the long poll.
type PollResp struct {
	Version int64  `json:"version"`
	Tasks   []Task `json:"tasks"`
	Jobs    []Job  `json:"jobs"`
}

// Round is one minute of results for one task (docs/03 section 4).
type Round struct {
	Key        string   `json:"key"`
	TS         int64    `json:"ts"`
	Sent       int      `json:"sent"`
	Recv       int      `json:"recv"`
	Min        *float64 `json:"min"`
	P50        *float64 `json:"p50"`
	Avg        *float64 `json:"avg"`
	P95        *float64 `json:"p95"`
	Max        *float64 `json:"max"`
	Jitter     *float64 `json:"jitter"`
	Burst      int      `json:"burst"`
	UpLost     *int     `json:"up_lost"`
	DownLost   *int     `json:"down_lost"`
	UpJitter   *float64 `json:"up_jitter"`
	DownJitter *float64 `json:"down_jitter"`
	Err        string   `json:"err,omitempty"`
}

// Trace is one traceroute result.
type Trace struct {
	Key     string        `json:"key"`
	TS      int64         `json:"ts"`
	Dest    string        `json:"dest"`
	Reached bool          `json:"reached"`
	Hops    []measure.Hop `json:"hops"`
	Err     string        `json:"err,omitempty"`
}

// Results is the body of POST /api/probe/results.
type Results struct {
	Rounds []Round `json:"rounds"`
	Traces []Trace `json:"traces"`
}

// JobResult is the body of POST /api/probe/jobs/{id}.
type JobResult struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// UDPBurstParams are the parameters of a udpburst job.
type UDPBurstParams struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Rate      int    `json:"rate"`
	DurationS int    `json:"duration_s"`
	Size      int    `json:"size"`
}

// BWParams are the parameters of a bw job.
type BWParams struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Mode      string `json:"mode"`
	DurationS int    `json:"duration_s"`
	Streams   int    `json:"streams"`
}

// TraceParams are the parameters of a trace job.
type TraceParams struct {
	Host string `json:"host"`
}

// PingParams are the parameters of a ping job.
type PingParams struct {
	Host   string `json:"host"`
	Method string `json:"method"` // icmp | tcp | udp
	Count  int    `json:"count"`
	Port   int    `json:"port"`
}

// Task key helpers (docs/03 section 3).

// TargetKey identifies a target measured with method.
func TargetKey(targetID int64, method string) string {
	return fmt.Sprintf("tgt:%d:%s", targetID, method)
}

// TraceKey identifies the traceroute of a target.
func TraceKey(targetID int64) string { return fmt.Sprintf("trc:%d", targetID) }

// P2PKey identifies the probe-to-probe UDP link from -> to.
func P2PKey(from, to int64) string { return fmt.Sprintf("p2p:%d:%d:udp", from, to) }

// FwdKey identifies the end-to-end test through a candidate's forward port.
func FwdKey(candidateID int64) string { return fmt.Sprintf("fwd:%d:udp", candidateID) }

// ValidKey reports whether a result key has one of the known shapes.
func ValidKey(k string) bool {
	parts := strings.Split(k, ":")
	num := func(s string) bool {
		_, err := strconv.ParseInt(s, 10, 64)
		return err == nil
	}
	switch {
	case len(parts) == 3 && parts[0] == "tgt":
		return num(parts[1]) && (parts[2] == TaskICMP || parts[2] == TaskTCP)
	case len(parts) == 2 && parts[0] == "trc":
		return num(parts[1])
	case len(parts) == 4 && parts[0] == "p2p":
		return num(parts[1]) && num(parts[2]) && parts[3] == "udp"
	case len(parts) == 3 && parts[0] == "fwd":
		return num(parts[1]) && parts[2] == "udp"
	}
	return false
}

// JoinHostPort is net.JoinHostPort with an int port.
func JoinHostPort(host string, port int) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]:" + strconv.Itoa(port)
	}
	return host + ":" + strconv.Itoa(port)
}
