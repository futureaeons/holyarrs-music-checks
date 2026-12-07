// Package sched shares the one engine (the decoder: about a core while it
// runs) between the import check and the library checks. An import check
// has a clock on it (HolyArrs waits 10 minutes, then imports anyway), so it
// goes first: asking for the engine cancels a library check in progress,
// which goes back in its queue and runs again later.
package sched

import (
	"context"
	"sync"
)

// Lock is the engine. The zero value is ready to use.
type Lock struct {
	mu      sync.Mutex
	busy    bool
	low     context.CancelFunc // cancels the library check running now
	high    int                // import checks waiting
	changed chan struct{}      // closed and replaced on every change
}

// waitLocked is the channel closed at the next change. Called with mu held.
func (l *Lock) waitLocked() <-chan struct{} {
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.changed
}

// signalLocked wakes every waiter. Called with mu held.
func (l *Lock) signalLocked() {
	if l.changed != nil {
		close(l.changed)
	}
	l.changed = make(chan struct{})
}

// Low takes the engine for a library check. It waits while an import check
// runs or waits. The context it returns is cancelled when an import check
// asks for the engine: the caller stops, calls release and puts the work
// back. err is ctx's error when ctx ends while waiting.
func (l *Lock) Low(ctx context.Context) (context.Context, func(), error) {
	for {
		l.mu.Lock()
		if !l.busy && l.high == 0 {
			l.busy = true
			cctx, cancel := context.WithCancel(ctx)
			l.low = cancel
			l.mu.Unlock()
			var once sync.Once
			return cctx, func() {
				once.Do(func() {
					cancel()
					l.mu.Lock()
					l.busy, l.low = false, nil
					l.signalLocked()
					l.mu.Unlock()
				})
			}, nil
		}
		ch := l.waitLocked()
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-ch:
		}
	}
}

// High takes the engine for an import check, stopping a library check that
// holds it. err is ctx's error when ctx ends while waiting.
func (l *Lock) High(ctx context.Context) (func(), error) {
	l.mu.Lock()
	l.high++
	for {
		if !l.busy {
			l.busy = true
			l.high--
			l.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					l.mu.Lock()
					l.busy = false
					l.signalLocked()
					l.mu.Unlock()
				})
			}, nil
		}
		if l.low != nil {
			l.low() // the library check stops at its next file
		}
		ch := l.waitLocked()
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			l.mu.Lock()
			l.high--
			l.signalLocked()
			l.mu.Unlock()
			return nil, ctx.Err()
		case <-ch:
		}
		l.mu.Lock()
	}
}
