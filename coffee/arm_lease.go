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
	// runningOrder describes the order on the arm, empty between orders.
	runningOrder string

	pauseSaveMu sync.Mutex
	pauseFile   string
}

var (
	errArmBusy       = errors.New("a sequence is already running")
	errQueuePaused   = errors.New("the queue is paused — send 'proceed' to resume")
	errServiceClosed = errors.New("service closing")
	errCancelled     = errors.New("cancelled before it finished — the queue stays paused")
	errIceFlapHeld   = errors.New("the claws were left holding the ice maker's flap open, and any arm or gripper move " +
		"would drag it — lift the claws off the flap by hand, then send 'proceed' (or 'reset_world')")
)

// claimArm claims the arm for a routine that moves the arm or the gripper:
// every execute_action (plan_only included), the troubleshooting commands, the
// order queue and the keepalive purge. automated claims respect the pause
// (claimAutomated). Only proceed and reset_world, which forget the arm's
// leftovers, claim the lease without it.
//
// It is refused while the settled scene has the claws holding the ice flap
// open (a cancel or fault mid-pull): the planner ignores collisions a move
// starts in, so a move from there would plan straight out of the flap's box
// and drag the flap with it.
func (s *beanjaminCoffee) claimArm(who string, automated bool) (context.Context, error) {
	claim := s.lease.claimManual
	if automated {
		claim = s.lease.claimAutomated
	}
	cancelCtx, err := claim(who)
	if err != nil {
		return nil, err
	}
	if sc := s.settledScene; sc != nil && sc.iceFlapOpen {
		s.lease.release()
		return nil, fmt.Errorf("%s: %w", who, errIceFlapHeld)
	}
	return cancelCtx, nil
}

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

// releaseAndUnpause gives the arm back and lifts the pause in one step. It
// leaves the pause alone when claimCtx, from the holder's claim, was cancelled:
// that cancel is newer than the request to resume.
func (l *armLease) releaseAndUnpause(claimCtx context.Context) (wasPaused bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder = ""
	if claimCtx.Err() != nil {
		return false, errCancelled
	}
	wasPaused = l.paused
	l.paused = false
	return wasPaused, nil
}

func (l *armLease) setRunningOrder(order string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.runningOrder = order
}

// clearRunningOrder forgets the order on the arm, reporting whether it did. It
// keeps it once the service is closing: that shutdown may be what ended the
// order, and the next instance may already own the pause file.
func (l *armLease) clearRunningOrder() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.runningOrder = ""
	return true
}

func (l *armLease) savedPause() (paused bool, runningOrder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paused || l.runningOrder != "", l.runningOrder
}

// savePause brings the pause file in line with savedPause. It reads that itself,
// under its own lock, so that of two racing saves the last one writes the
// latest state. It never holds mu while on the disk: a slow disk must not hold
// up a cancel.
func (l *armLease) savePause() error {
	l.pauseSaveMu.Lock()
	defer l.pauseSaveMu.Unlock()
	if l.pauseFile == "" {
		return nil
	}
	paused, runningOrder := l.savedPause()
	return writePause(l.pauseFile, paused, runningOrder)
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
