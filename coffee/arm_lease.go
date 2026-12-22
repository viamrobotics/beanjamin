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
	errIceFlapHeld   = errors.New("the claws were left holding the ice maker's flap open, and any arm or gripper move " +
		"would drag it — lift the claws off the flap by hand, then send 'proceed' (or 'reset_world')")
	errClawsClamped = errors.New("the claws are still closed on the portafilter locked in the group head: " +
		"send release_filter (or unlock_portafilter) first; if the claws were freed by hand, send 'proceed' (or 'reset_world')")
)

// claimArm claims the arm for a routine that moves the arm or the gripper:
// every execute_action (plan_only included) but the two that free the claws
// (actionsAllowedWhileClamped), the troubleshooting commands, the order queue
// and the keepalive purge. automated claims respect the pause
// (claimAutomated). Only proceed and reset_world, which forget the arm's
// leftovers, claim the lease without any check.
//
// It is refused while the settled scene has the claws holding the ice flap
// open (a cancel or fault mid-pull): the planner ignores collisions a move
// starts in, so a move from there would plan straight out of the flap's box
// and drag the flap with it.
//
// It is also refused while the claws are closed on the portafilter locked in
// the group head (after lock_portafilter or grab_filter, until release_filter
// or unlock_portafilter), for the same reason: the locked filter is a fixed
// obstacle, and a move from there would drag the espresso machine with it.
func (s *beanjaminCoffee) claimArm(who string, automated bool) (context.Context, error) {
	return s.claimChecked(who, automated, true)
}

// claimToFreeClaws claims the arm for what frees the claws from the locked
// portafilter (release_filter, unlock_portafilter, opening or closing the
// gripper): still refused while the claws hold the ice flap open.
func (s *beanjaminCoffee) claimToFreeClaws(who string) (context.Context, error) {
	return s.claimChecked(who, false, false)
}

func (s *beanjaminCoffee) claimChecked(who string, automated, refuseClamped bool) (context.Context, error) {
	claim := s.lease.claimManual
	if automated {
		claim = s.lease.claimAutomated
	}
	cancelCtx, err := claim(who)
	if err != nil {
		return nil, err
	}
	sc := s.settledScene
	if sc != nil && sc.iceFlapOpen {
		s.lease.release()
		return nil, fmt.Errorf("%s: %w", who, errIceFlapHeld)
	}
	if refuseClamped && sc != nil && sc.clawsClamped {
		s.lease.release()
		return nil, fmt.Errorf("%s: %w", who, errClawsClamped)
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
