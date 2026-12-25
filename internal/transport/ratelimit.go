package transport

import (
	"context"
	"sync"

	"golang.org/x/time/rate"
)

type Limiter struct {
	mu               sync.RWMutex
	bps              uint64
	bucket           *rate.Limiter
	generation       context.Context
	cancelGeneration context.CancelFunc
}

type RateLimiter = Limiter

func NewLimiter() *Limiter { return &Limiter{} }

func NewRateLimiter() *RateLimiter { return NewLimiter() }

func (r *Limiter) SetRate(bps uint64) {
	var bucket *rate.Limiter
	if bps > 0 {
		burst := int(min(max(bps/10, 1), 64<<10))
		bucket = rate.NewLimiter(rate.Limit(bps), burst)
	}
	r.mu.Lock()
	if r.cancelGeneration != nil {
		r.cancelGeneration()
	}
	r.bps = bps
	r.bucket = bucket
	r.generation, r.cancelGeneration = context.WithCancel(context.Background())
	r.mu.Unlock()
}

func (r *Limiter) SetBytesPerSec(bps uint64) { r.SetRate(bps) }

func (r *Limiter) Rate() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.bps
}

func (r *Limiter) BytesPerSec() uint64 { return r.Rate() }

func (r *Limiter) Consume(n int) {
	_ = r.ConsumeCtx(context.Background(), n)
}

func (r *Limiter) ConsumeCtx(ctx context.Context, n int) error {
	for n > 0 {
		r.mu.RLock()
		bucket, generation := r.bucket, r.generation
		r.mu.RUnlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if bucket == nil {
			return nil
		}
		chunk := min(n, bucket.Burst())
		waitCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(generation, cancel)
		err := bucket.WaitN(waitCtx, chunk)
		stop()
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if generation.Err() != nil {
				continue
			}
			if _, ok := ctx.Deadline(); ok {
				return context.DeadlineExceeded
			}
			return err
		}
		n -= chunk
	}
	return ctx.Err()
}
