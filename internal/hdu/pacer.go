package hdu

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"hdu-library-sniper/internal/core"
)

// ErrWriteDeadlineExceeded indicates the next safe write slot falls past the caller's deadline,
// so no write request was sent.
var ErrWriteDeadlineExceeded = errors.New("已超出预约重试窗口")

const (
	// DefaultWriteInterval enforces the empirically measured safe gap between consecutive
	// write requests (lockSeats / bookSeats / checkIn / cancel) against HDU's cumulative bucket.
	DefaultWriteInterval = 10 * time.Second
	// ThrottleCooldown is applied whenever HDU responds with "请求太频繁了" to back off
	// before hitting the 10-minute ban threshold.
	ThrottleCooldown = 25 * time.Second
	// AccountBanCooldown matches HDU's 10-minute write ban duration ("请求过于频繁，请10分钟后再试").
	AccountBanCooldown = 10 * time.Minute
)

// WriteGate is a monotonic, non-reversible global pacer shared across all HDU write paths
// (prelock, burst booking, auto check-in, and manual booking actions).
//
// Its next-allowed timestamp can only advance forward — never rolled back — so transient
// read errors (such as HTTP 404 or timeouts on searchSeats) can never erase an active cooldown.
type WriteGate struct {
	interval atomic.Int64 // nanoseconds
	clock    core.Clock
	sleepFn  func(context.Context, time.Duration)

	mu     sync.Mutex
	nextAt time.Time
}

func NewWriteGate(interval time.Duration, clock core.Clock, sleepFn func(context.Context, time.Duration)) *WriteGate {
	if clock == nil {
		clock = core.RealClock{}
	}
	if sleepFn == nil {
		sleepFn = sleepContext
	}
	g := &WriteGate{
		clock:   clock,
		sleepFn: sleepFn,
		nextAt:  clock.Now(),
	}
	g.interval.Store(int64(max(0, interval)))
	return g
}

func (g *WriteGate) SetInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	g.interval.Store(int64(d))
}

func (g *WriteGate) Interval() time.Duration {
	return time.Duration(g.interval.Load())
}

// Remaining reports how long callers must wait before the next write slot opens.
func (g *WriteGate) Remaining() time.Duration {
	g.mu.Lock()
	rem := g.nextAt.Sub(g.clock.Now())
	g.mu.Unlock()
	if rem < 0 {
		return 0
	}
	return rem
}

// Defer monotonically pushes the next write slot to at least now+d. It never moves nextAt earlier.
func (g *WriteGate) Defer(d time.Duration) {
	if d <= 0 {
		return
	}
	until := g.clock.Now().Add(d)
	g.mu.Lock()
	if until.After(g.nextAt) {
		g.nextAt = until
	}
	g.mu.Unlock()
}

// Wait blocks until the next write slot opens and reserves the following interval.
func (g *WriteGate) Wait(ctx context.Context) error {
	return g.WaitBefore(ctx, time.Time{})
}

// WaitBefore reserves the next write slot unless it would fall after deadline (when non-zero),
// in which case it returns context.DeadlineExceeded without sleeping or advancing the slot.
func (g *WriteGate) WaitBefore(ctx context.Context, deadline time.Time) error {
	now := g.clock.Now()
	interval := g.Interval()

	g.mu.Lock()
	target := g.nextAt
	if now.After(target) {
		target = now
	}
	if !deadline.IsZero() && target.After(deadline) {
		g.mu.Unlock()
		return ErrWriteDeadlineExceeded
	}
	g.nextAt = target.Add(interval)
	g.mu.Unlock()

	if wait := target.Sub(now); wait > 0 {
		g.sleepFn(ctx, wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// Complete advances the cooldown relative to completion time so slow writes never
// allow an immediate back-to-back follow-up write.
func (g *WriteGate) Complete() {
	g.Defer(g.Interval())
}

// NoteError records a completed write (including external/manual actions) and applies
// stronger cooldowns when HDU reports throttling or a 10-minute ban.
func (g *WriteGate) NoteError(err error) {
	g.Complete()
	if err == nil {
		return
	}
	switch {
	case IsBanned(err):
		g.Defer(AccountBanCooldown)
	case IsThrottled(err):
		g.Defer(ThrottleCooldown)
	}
}

func sleepContext(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
