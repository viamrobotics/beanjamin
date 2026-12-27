package coffee

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type gripperState int

const (
	gripperClosed gripperState = iota
	gripperHolding
	gripperOpen
)

func (g gripperState) String() string {
	switch g {
	case gripperClosed:
		return "closed"
	case gripperHolding:
		return "holding"
	case gripperOpen:
		return "open"
	default:
		return "unknown"
	}
}

const (
	defaultGripperHoldMinPos = 430.0
	defaultGripperHoldMaxPos = 685.0
)

var errGripMissed = errors.New("gripper did not close on an object")

var errGripperNotOpen = errors.New("gripper did not open")

const defaultGripperOpenTimeoutSec = 3.0

func (s *beanjaminCoffee) gripperOpenTimeout() time.Duration {
	return time.Duration(orDefault(s.cfg.GripperOpenTimeoutSec, defaultGripperOpenTimeoutSec) * float64(time.Second))
}

func (s *beanjaminCoffee) gripperHoldMinPos() float64 {
	return orDefault(s.cfg.GripperHoldMinPos, defaultGripperHoldMinPos)
}

func (s *beanjaminCoffee) gripperHoldMaxPos() float64 {
	return orDefault(s.cfg.GripperHoldMaxPos, defaultGripperHoldMaxPos)
}

func (s *beanjaminCoffee) classifyGripper(pos float64) gripperState {
	switch {
	case pos < s.gripperHoldMinPos():
		return gripperClosed
	case pos > s.gripperHoldMaxPos():
		return gripperOpen
	default:
		return gripperHolding
	}
}

// gripperPos reads the current jaw position (0–850) from the uFactory gripper.
// Position is only exposed via DoCommand{"get": true}; the standard Gripper API
// (Grab/Open) does not surface it.
func (s *beanjaminCoffee) gripperPos(ctx context.Context) (float64, error) {
	resp, err := s.gripper.DoCommand(ctx, map[string]any{"get": true})
	if err != nil {
		return 0, fmt.Errorf("gripper_pos: %w", err)
	}
	pos, ok := resp["pos"].(float64)
	if !ok {
		return 0, fmt.Errorf("gripper_pos: unexpected DoCommand response %v", resp)
	}
	return pos, nil
}

func (s *beanjaminCoffee) grabAndVerifyHolding(ctx context.Context, item string) error {
	return s.handOff(ctx, move{name: "grab " + item, run: func(ctx context.Context) error {
		if err := s.grabHolding(ctx, item); err != nil {
			return fmt.Errorf("grab the %s: %w", item, err)
		}
		return nil
	}})
}

func (s *beanjaminCoffee) grabHolding(ctx context.Context, item string) error {
	if _, err := s.gripper.Grab(ctx, nil); err != nil {
		return err
	}
	if err := sleepCtx(ctx, gripperPause, "grab "+item); err != nil {
		return err
	}
	pos, err := s.gripperPos(ctx)
	if err != nil {
		return err
	}
	if state := s.classifyGripper(pos); state != gripperHolding {
		missErr := fmt.Errorf("%w (pos=%.0f, state=%s)", errGripMissed, pos, state)
		if err := s.openUntilOpen(ctx); err != nil {
			return fmt.Errorf("%v; reopen: %w", missErr, err)
		}
		return missErr
	}
	s.activeOrderLogger().Infof("grabbed %s: gripper pos=%.0f (holding band [%.0f, %.0f])",
		item, pos, s.gripperHoldMinPos(), s.gripperHoldMaxPos())
	return nil
}

// openAndVerifyOpen opens the jaws and checks that they did. purpose completes
// "open the gripper to …" in the error: an order runs the open later than it
// hands it off, so the caller's own wrapping does not reach that error.
func (s *beanjaminCoffee) openAndVerifyOpen(ctx context.Context, purpose string) error {
	return s.handOff(ctx, move{name: "open gripper", run: func(ctx context.Context) error {
		if err := s.openUntilOpen(ctx); err != nil {
			return fmt.Errorf("open the gripper to %s: %w", purpose, err)
		}
		return nil
	}})
}

// gripperPositionModeOpenPos is the uFactory driver's own fully-open target.
const gripperPositionModeOpenPos = 840.0

type openAttempt struct {
	name string
	run  func(ctx context.Context) error
}

// The G2 sometimes reports an open as started and then stops with the jaws still
// shut, or fails the Open outright. The position-mode move re-enables the gripper
// first and has recovered it on the machine, though not every time; closing the
// jaws before opening again has reset it when that did not.
func (s *beanjaminCoffee) openAttempts() []openAttempt {
	return []openAttempt{
		{name: "open", run: func(ctx context.Context) error {
			if err := s.gripper.Open(ctx, nil); err != nil {
				return fmt.Errorf("open: %w", err)
			}
			return nil
		}},
		{name: "position-mode retry", run: func(ctx context.Context) error {
			_, err := s.gripper.DoCommand(ctx, map[string]any{"set": gripperPositionModeOpenPos})
			return err
		}},
		{name: "grab-then-open retry", run: func(ctx context.Context) error {
			if _, err := s.gripper.Grab(ctx, nil); err != nil {
				return fmt.Errorf("grab: %w", err)
			}
			return s.gripper.Open(ctx, nil)
		}},
	}
}

func (s *beanjaminCoffee) openUntilOpen(ctx context.Context) error {
	var failed error
	for _, attempt := range s.openAttempts() {
		if failed != nil {
			s.activeOrderLogger().Warnf("%v; trying a %s", failed, attempt.name)
		}
		err := attempt.run(ctx)
		if err == nil {
			err = s.waitUntilOpen(ctx)
			if !errors.Is(err, errGripperNotOpen) {
				return err
			}
		} else if ctx.Err() != nil {
			return err
		}
		if failed == nil {
			failed = err
		} else {
			failed = fmt.Errorf("%w; after a %s: %w", failed, attempt.name, err)
		}
	}
	return failed
}

func (s *beanjaminCoffee) waitUntilOpen(ctx context.Context) error {
	deadline := time.Now().Add(s.gripperOpenTimeout())
	for {
		select {
		case <-time.After(gripperPause):
		case <-ctx.Done():
			return ctx.Err()
		}
		pos, err := s.gripperPos(ctx)
		if err != nil {
			return err
		}
		if s.classifyGripper(pos) == gripperOpen {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w within %s (pos=%.0f, state=%s)",
				errGripperNotOpen, s.gripperOpenTimeout(), pos, s.classifyGripper(pos))
		}
	}
}

func (s *beanjaminCoffee) normalizeGripperAtStart(ctx context.Context) error {
	if s.gripper == nil {
		return nil
	}
	pos, err := s.gripperPos(ctx)
	if err != nil {
		return err
	}
	if s.classifyGripper(pos) == gripperClosed {
		return nil
	}
	s.activeOrderLogger().Infof("gripper not closed at cycle start (pos=%.0f); closing", pos)
	if _, err := s.gripper.Grab(ctx, nil); err != nil {
		return fmt.Errorf("normalize gripper: close: %w", err)
	}
	time.Sleep(gripperPause)
	if pos, err = s.gripperPos(ctx); err != nil {
		return err
	}
	if s.classifyGripper(pos) != gripperClosed {
		return fmt.Errorf("gripper won't close at cycle start (pos=%.0f); item jammed between claws?", pos)
	}
	return nil
}

func (s *beanjaminCoffee) openGripper(ctx context.Context) error {
	return s.handOff(ctx, move{name: "open gripper", gripper: openGripperAction, sleep: gripperPause})
}

func (s *beanjaminCoffee) closeGripper(ctx context.Context) error {
	return s.handOff(ctx, move{name: "close gripper", gripper: closeGripperAction, sleep: gripperPause})
}
