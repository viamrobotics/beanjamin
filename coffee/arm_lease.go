package coffee

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type armLease struct {
	mu         sync.Mutex
	cancelCtx  context.Context
	cancelFunc func()
	holder     string
	paused     bool
	closed     bool
}

var (
	errArmBusy       = errors.New("a sequence is already running")
	errQueuePaused   = errors.New("the queue is paused — send 'proceed' to resume")
	errServiceClosed = errors.New("service closing")
)

func (l *armLease) claimManual(who string) (context.Context, error) {
	return l.claim(who, false)
}

func (l *armLease) claimAutomated(who string) (context.Context, error) {
	return l.claim(who, true)
}

func (l *armLease) claim(who string, respectPause bool) (context.Context, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errServiceClosed
	}
	if l.holder != "" {
		return nil, fmt.Errorf("%w (%s holds the arm)", errArmBusy, l.holder)
	}
	if respectPause && l.paused {
		return nil, errQueuePaused
	}
	l.holder = who
	return l.cancelCtx, nil
}

func (l *armLease) pause() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paused = true
}

func (l *armLease) unpause() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.paused
	l.paused = false
	return was
}

func (l *armLease) shutdown() (held bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.cancelFunc != nil {
		l.cancelFunc()
	}
	return l.holder != ""
}

func (l *armLease) isPaused() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paused
}

func (l *armLease) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder = ""
}

func (l *armLease) holderName() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder
}

func (l *armLease) busy() bool {
	return l.holderName() != ""
}
