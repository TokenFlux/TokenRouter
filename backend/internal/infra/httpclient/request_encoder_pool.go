package httpclient

import (
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// request_encoder_pool.go shares a non-queuing admission budget across all
// providers. Each checked-out encoder has one exclusive caller, so EncodeAll
// never waits on another request's internal zstd worker.

const (
	// Limits cover active input bytes and estimated encoder workspaces,
	// including idle slots. Encoded HTTP bodies belong to their readers.
	maxEncodingBytes    = 64 << 20
	maxEncoderWorkspace = 128 << 20
)

// requestEncoderPool serializes only bookkeeping. Admission never waits for
// the lock, and no initialization or compression runs under the lock.
type requestEncoderPool struct {
	// Saturated bursts read a single flag instead of contending with
	// returning leases for the bookkeeping lock.
	full       atomic.Bool
	mu         sync.Mutex
	limit      int
	active     int
	inputBytes int
	workspace  int
	presets    map[int]*encoderPreset
}

// encoderPreset owns a stack of idle single-worker encoders at one level.
type encoderPreset struct {
	level     zstd.EncoderLevel
	workspace int
	idle      []*zstd.Encoder
}

// encoderLease reserves a work slot, input bytes, and one encoder workspace
// until the synchronous encoding finishes.
type encoderLease struct {
	pool    *requestEncoderPool
	preset  *encoderPreset
	encoder *zstd.Encoder
	size    int
}

// newRequestEncoderPool reserves CPU for other gateway work. Workspace charges
// round up measured low-memory encoder footprints (4.4, 9.4, 12.2, 42.2 MiB).
func newRequestEncoderPool(procs int) *requestEncoderPool {
	limit := min(8, max(1, procs/4))
	preset := func(level zstd.EncoderLevel, mib int) *encoderPreset {
		return &encoderPreset{level: level, workspace: mib << 20, idle: make([]*zstd.Encoder, 0, limit)}
	}
	return &requestEncoderPool{
		limit: limit,
		presets: map[int]*encoderPreset{
			1:  preset(zstd.SpeedFastest, 6),
			3:  preset(zstd.SpeedDefault, 12),
			6:  preset(zstd.SpeedBetterCompression, 16),
			10: preset(zstd.SpeedBestCompression, 48),
		},
	}
}

// tryAcquire returns a skip reason immediately when a limit or another
// bookkeeping operation prevents admission. No output is allocated on a miss.
func (p *requestEncoderPool) tryAcquire(level, size int) (encoderLease, telemetry.CompressionStatus) {
	preset := p.presets[level]
	if preset == nil {
		return encoderLease{}, telemetry.CompressionEncodeError
	}
	if size > maxEncodingBytes {
		return encoderLease{}, telemetry.CompressionMemoryLimit
	}
	if p.full.Load() || !p.mu.TryLock() {
		return encoderLease{}, telemetry.CompressionBusy
	}
	defer p.mu.Unlock()
	if p.active >= p.limit {
		return encoderLease{}, telemetry.CompressionBusy
	}
	if size > maxEncodingBytes-p.inputBytes {
		return encoderLease{}, telemetry.CompressionMemoryLimit
	}
	lease := encoderLease{pool: p, preset: preset, size: size}
	if len(preset.idle) > 0 {
		lease.encoder = preset.pop()
	} else {
		if !p.reserveWorkspace(preset.workspace) {
			return encoderLease{}, telemetry.CompressionMemoryLimit
		}
	}
	p.active++
	if p.active == p.limit {
		p.full.Store(true)
	}
	p.inputBytes += size
	return lease, 0
}

// reserveWorkspace reclaims idle encoders of other levels on a cold miss.
// Avoid evicting anything when active encoders alone preclude admission.
func (p *requestEncoderPool) reserveWorkspace(size int) bool {
	if p.workspace+size > maxEncoderWorkspace {
		active := p.workspace
		for _, preset := range p.presets {
			active -= len(preset.idle) * preset.workspace
		}
		if active+size > maxEncoderWorkspace {
			return false
		}
		for _, preset := range p.presets {
			for len(preset.idle) > 0 && p.workspace+size > maxEncoderWorkspace {
				preset.pop()
				p.workspace -= preset.workspace
			}
		}
	}
	p.workspace += size
	return true
}

func (p *encoderPreset) pop() *zstd.Encoder {
	last := len(p.idle) - 1
	encoder := p.idle[last]
	p.idle[last] = nil
	p.idle = p.idle[:last]
	return encoder
}

// encode lazily creates the reserved encoder. The output slice is never
// placed back into the pool because the transport can replay it via GetBody.
func (lease *encoderLease) encode(body []byte) ([]byte, error) {
	if lease.encoder == nil {
		encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(lease.preset.level), zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true))
		if err != nil {
			return nil, err
		}
		lease.encoder = encoder
	}
	return lease.encoder.EncodeAll(body, make([]byte, 0, len(body)/3)), nil
}

// release balances the reservation even if creating the encoder failed.
func (lease *encoderLease) release() {
	p := lease.pool
	p.mu.Lock()
	p.active--
	if p.active == p.limit-1 {
		p.full.Store(false)
	}
	p.inputBytes -= lease.size
	if lease.encoder != nil {
		lease.preset.idle = append(lease.preset.idle, lease.encoder)
	} else {
		p.workspace -= lease.preset.workspace
	}
	p.mu.Unlock()
}
