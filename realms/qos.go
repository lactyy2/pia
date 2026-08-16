package realms

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

type QOSEnvironment map[string]string

func (e QOSEnvironment) ServiceName() string {
	return "qos-beacons"
}

func (e QOSEnvironment) PingRegion(ctx context.Context, region string) (result PingResult, err error) {
	addr, ok := e[region]
	if !ok {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("region not found: %q", region)
	}
	return e.ping(ctx, region, addr)
}

func (e QOSEnvironment) ping(ctx context.Context, region, addr string) (PingResult, error) {
	if !strings.Contains(addr, ":") {
		addr = net.JoinHostPort(addr, "3075")
	}

	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()

	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stop()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
	}

	req := make([]byte, 10)
	binary.LittleEndian.PutUint16(req[:2], 0xffff)
	if _, err := rand.Read(req[2:]); err != nil {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("fill payload: %w", err)
	}

	start := time.Now()
	if _, err := conn.Write(req); err != nil {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("write: %w", err)
	}

	resp := make([]byte, 10)
	if n, err := conn.Read(resp); err != nil {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("read: %w", err)
	} else if n != 10 {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("message mismatch: %x != %x", req, resp)
	}
	if binary.LittleEndian.Uint16(resp[:2]) != 0 {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("first two bytes must be swapped with zeros: %x", resp)
	}
	if !bytes.Equal(resp[2:], req[2:]) {
		return PingResult{LatencyMS: 1500, Region: region}, fmt.Errorf("message payload must be equal: %x != %x", req[2:], resp[2:])
	}
	return PingResult{LatencyMS: time.Since(start).Milliseconds(), Region: region}, nil
}

func (e QOSEnvironment) PingRegions(ctx context.Context) ([]PingResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		resultMu sync.RWMutex
		results  = make([]PingResult, 0, len(e))
		errs     = make([]error, 0, len(e))
	)
	wg.Add(len(e))

	for region, address := range e {
		go func(region, address string) {
			defer wg.Done()

			result, err2 := e.ping(ctx, region, address)

			resultMu.Lock()
			results = append(results, result)
			if err2 != nil {
				errs = append(errs, err2)
			}
			resultMu.Unlock()
		}(region, address)
	}

	wg.Wait()

	resultMu.RLock()
	defer resultMu.RUnlock()

	return results, errors.Join(append(errs, ctx.Err())...)
}

type PingResult struct {
	LatencyMS int64  `json:"latencyMs"`
	Region    string `json:"region"`
}
