package qos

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

	"github.com/sandertv/gophertunnel/minecraft/service"
)

// Environment represents a service environment for QoS (Quality of Service) measurement.
// The underlying type is a map where key is an Azure Region identifier and the value
// is the IP address for the beacon that can be pinged via UDP.
type Environment map[string]string

// ServiceName returns the name for the QoS service. It is always 'qos-beacons'.
func (e Environment) ServiceName() string {
	return "qos-beacons"
}

// PingRegion pings a region identified by the given name using the context.
func (e Environment) PingRegion(ctx context.Context, region string) (result PingResult, err error) {
	addr, ok := e[region]
	if !ok {
		return wrapPingError(region, fmt.Errorf("region not found: %q", region))
	}
	return e.ping(ctx, region, addr)
}

// wrapPingError returns a PingResult with the given error and a default latency
// of 1500ms. The error is also returned as the second return value so it can be
// used directly when returning the value from Ping-related methods.
func wrapPingError(region string, err error) (PingResult, error) {
	return PingResult{LatencyMS: 1500, Region: region, Error: err}, err
}

// ping sends a UDP request to the QoS beacon at the specified address
// and measures the round-trip latency until the corresponding response
// is received. The request contains 10 bytes of data, and the response must
// contain the same payload with the first two bytes swapped from 0xffff to zeros.
// If the measurement fails, it returns a PingResult with a latency of 1500 milliseconds,
// matching the behavior observed in vanilla clients.
func (e Environment) ping(ctx context.Context, region, addr string) (PingResult, error) {
	if !strings.Contains(addr, ":") {
		addr = net.JoinHostPort(addr, "3075")
	}

	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return wrapPingError(region, fmt.Errorf("dial: %w", err))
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

	// The vanilla client sends blobs like this:
	// {0xff, 0xff, <seq?>, 10, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0}
	// In this code, we send blobs like this, which is still functional:
	// {0xff, 0xff, <random 8 bytes>...}

	// The PlayFab docs states that the trailing bytes can contain
	// arbitrary data, so we don't simulate the vanilla client behavior exactly
	// in order to keep the implementation simple.

	req := make([]byte, 10)
	binary.LittleEndian.PutUint16(req[:2], 0xffff)
	if _, err := rand.Read(req[2:]); err != nil {
		return wrapPingError(region, fmt.Errorf("fill random payload: %w", err))
	}

	start := time.Now()
	if _, err := conn.Write(req); err != nil {
		return wrapPingError(region, fmt.Errorf("write: %w", err))
	}

	// The beacon would respond like this:
	// {0x00, 0x00, <same 8 bytes from the request>}

	resp := make([]byte, 10)
	if n, err := conn.Read(resp); err != nil {
		return wrapPingError(region, fmt.Errorf("read: %w", err))
	} else if n != 10 {
		return wrapPingError(region, fmt.Errorf("message mismatch: %x != %x", req, resp))
	}
	if binary.LittleEndian.Uint16(resp[:2]) != 0 {
		return wrapPingError(region, fmt.Errorf("first two bytes must be swapped with zeros: %x", resp))
	}
	if !bytes.Equal(resp[2:], req[2:]) {
		return wrapPingError(region, fmt.Errorf("message payload must be equal: %x != %x", req[2:], resp[2:]))
	}
	return PingResult{LatencyMS: time.Since(start).Milliseconds(), Region: region}, nil
}

// PingRegions pings all regions in the QoS environment concurrently using the given context.
// It returns a result for each region, including regions whose measurements failed.
// The returned results can be passed to [Client.RealmAddress] or [Realm.Address] to select
// a suitable region.
func (e Environment) PingRegions(ctx context.Context) ([]PingResult, error) {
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

	// This is still safe because connections would close when the context is canceled.
	wg.Wait()

	resultMu.RLock()
	defer resultMu.RUnlock()

	return results, errors.Join(append(errs, ctx.Err())...)
}

// PingRegions discovers the QoS environment from [service.Default] and pings
// all available regions concurrently using the given context. It returns a result for
// each region, including regions whose measurements failed. The returned results
// can be passed to [Client.RealmAddress] or [Realm.Address] to select a suitable region.
func PingRegions(ctx context.Context) ([]PingResult, error) {
	discovery, err := service.Default(ctx)
	if err != nil {
		return nil, fmt.Errorf("discover service endpoints: %w", err)
	}
	env := make(Environment)
	if err := discovery.Environment(&env); err != nil {
		return nil, fmt.Errorf("discover environment for %q: %w", env.ServiceName(), err)
	}
	return env.PingRegions(ctx)
}

// PingResult represents a result for a ping between the region and the caller.
type PingResult struct {
	// LatencyMS is the round-trip latency in milliseconds, measured from
	// sending a small UDP packet to a beacon in the region until receiving its response.
	// It may be set to 1500 when [PingResult.Error] is non-nil.
	LatencyMS int64 `json:"latencyMs"`
	// Region is the Azure region identifier of the beacon that was pinged.
	Region string `json:"region"`
	// Error may be non-nil if an error has occurred while measuring latency
	// between a beacon in the region.
	Error error `json:"-"`
}
