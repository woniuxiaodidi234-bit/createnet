//go:build windows

package measure

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows ICMP uses the IP Helper API (IcmpSendEcho), which does not need
// administrator rights, unlike raw sockets.

var (
	modIphlpapi         = windows.NewLazySystemDLL("iphlpapi.dll")
	procIcmpCreateFile  = modIphlpapi.NewProc("IcmpCreateFile")
	procIcmpCloseHandle = modIphlpapi.NewProc("IcmpCloseHandle")
	procIcmpSendEcho    = modIphlpapi.NewProc("IcmpSendEcho")
)

const (
	ipSuccess           = 0
	ipDestNetUnreach    = 11002
	ipDestHostUnreach   = 11003
	ipReqTimedOut       = 11010
	ipTTLExpiredTransit = 11013
)

type ipOptionInformation struct {
	TTL         uint8
	Tos         uint8
	Flags       uint8
	OptionsSize uint8
	OptionsData uintptr
}

type icmpEchoReply struct {
	Address       uint32
	Status        uint32
	RoundTripTime uint32
	DataSize      uint16
	Reserved      uint16
	Data          uintptr
	Options       ipOptionInformation
}

type winEchoResult struct {
	from    net.IP
	status  uint32
	elapsed time.Duration
}

// icmpSendEcho sends one IPv4 echo request. ttl <= 0 uses the system default.
func icmpSendEcho(dst net.IP, ttl int, size int, timeout time.Duration) (winEchoResult, error) {
	ip4 := dst.To4()
	if ip4 == nil {
		return winEchoResult{}, errors.New("Windows 下暂不支持 IPv6 ICMP")
	}
	h, _, callErr := procIcmpCreateFile.Call()
	if h == 0 || h == uintptr(windows.InvalidHandle) {
		return winEchoResult{}, fmt.Errorf("IcmpCreateFile: %v", callErr)
	}
	defer procIcmpCloseHandle.Call(h)

	req := echoPayload(size)
	replySize := int(unsafe.Sizeof(icmpEchoReply{})) + len(req) + 8 + 64
	reply := make([]byte, replySize)
	var opts *ipOptionInformation
	if ttl > 0 {
		opts = &ipOptionInformation{TTL: uint8(ttl)}
	}
	addr := binary.LittleEndian.Uint32(ip4)
	ms := timeout.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	start := time.Now()
	n, _, callErr := procIcmpSendEcho.Call(
		h,
		uintptr(addr),
		uintptr(unsafe.Pointer(&req[0])),
		uintptr(len(req)),
		uintptr(unsafe.Pointer(opts)),
		uintptr(unsafe.Pointer(&reply[0])),
		uintptr(replySize),
		uintptr(ms),
	)
	elapsed := time.Since(start)
	r := (*icmpEchoReply)(unsafe.Pointer(&reply[0]))
	res := winEchoResult{status: r.Status, elapsed: elapsed}
	if r.Address != 0 {
		res.from = make(net.IP, 4)
		binary.LittleEndian.PutUint32(res.from, r.Address)
	}
	if n == 0 {
		var errno syscall.Errno
		if errors.As(callErr, &errno) && uint32(errno) == ipTTLExpiredTransit && res.from != nil {
			res.status = ipTTLExpiredTransit
			return res, nil
		}
		return res, ErrTimeout
	}
	return res, nil
}

type winPinger struct{}

// NewICMPPinger returns the platform ICMP implementation.
func NewICMPPinger() ICMPPinger { return winPinger{} }

// ProbeICMPMode reports the ICMP mode without sending traffic.
func ProbeICMPMode(p ICMPPinger) string { return p.Mode() }

func (winPinger) Mode() string { return "win" }
func (winPinger) Close() error { return nil }

func (winPinger) Ping(ctx context.Context, ip net.IP, size int, timeout time.Duration) (time.Duration, error) {
	type out struct {
		r   winEchoResult
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, err := icmpSendEcho(ip, 0, size, timeout)
		ch <- out{r, err}
	}()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case o := <-ch:
		if o.err != nil {
			return 0, o.err
		}
		if o.r.status != ipSuccess {
			return 0, fmt.Errorf("ICMP 状态码 %d", o.r.status)
		}
		return o.r.elapsed, nil
	}
}
