package coffee

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/module/trace"
	"go.viam.com/rdk/referenceframe"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	planAheadStartToleranceRad = 0.01
	runQueueSize               = 64
)

type gripperAction int

const (
	noGripperAction gripperAction = iota
	openGripperAction
	closeGripperAction
)

type move struct {
	name     string
	bookkeep func()

	positions [][]referenceframe.Input
	start     []referenceframe.Input
	speed     *arm.MoveOptions
	repeatFor time.Duration

	gripper gripperAction
	run     func(ctx context.Context) error
	sleep   time.Duration

	recover func(ctx context.Context) *sceneState

	scene *sceneState
}

type armRun struct {
	name      string
	planAhead bool
	ctx       context.Context

	planned  *sceneState
	executed atomic.Pointer[sceneState]
	chunk    *chunk
	flushes  int

	moves  chan move
	done   chan error
	failed atomic.Bool
	err    error
	synced bool

	// dry, when set, makes the run plan only: every move it would hand to the
	// arm or gripper is recorded instead (plan_only).
	dry *dryRun
}

func (s *beanjaminCoffee) startRun(ctx, cancelCtx context.Context, name string, planAhead bool) (end func() error) {
	if s.run != nil {
		s.activeOrderLogger().Warnf("run %q started while %q is open; it joins that run", name, s.run.name)
		return func() error { return nil }
	}
	merged, cancel := mergedCancelContext(ctx, cancelCtx)
	r := &armRun{name: name, planAhead: planAhead, ctx: merged, planned: s.settledScene.withInputs(nil)}
	r.executed.Store(r.planned)
	s.run = r
	return func() error {
		defer cancel()
		err := s.settle()
		s.settledScene = r.executed.Load().withInputs(nil)
		s.run = nil
		return err
	}
}

func (s *beanjaminCoffee) startDirectRun(ctx, cancelCtx context.Context, name string) (end func()) {
	endRun := s.startRun(ctx, cancelCtx, name, false)
	return func() {
		if err := endRun(); err != nil {
			s.activeOrderLogger().Errorf("run %q: %v", name, err)
		}
	}
}

func (s *beanjaminCoffee) aheadRun() *armRun {
	if s.run == nil || !s.run.planAhead || s.run.synced {
		return nil
	}
	return s.run
}

func (s *beanjaminCoffee) settle() error {
	r := s.run
	if r == nil {
		s.activeOrderLogger().Warn("settle: no arm run, nothing to wait for")
		return nil
	}
	flushErr := s.flushChunk()
	if r.moves != nil {
		close(r.moves)
		if err := <-r.done; r.err == nil {
			r.err = err
		}
		r.moves = nil
	}
	if r.err != nil {
		r.planned = r.executed.Load()
	}
	r.planned = r.planned.withInputs(nil)
	if r.err != nil {
		return r.err
	}
	return flushErr
}

func (s *beanjaminCoffee) handOff(ctx context.Context, m move) error {
	r := s.run
	if r == nil {
		s.activeOrderLogger().Warnf("handOff: no arm run, running %q directly", m.name)
		return s.runMove(ctx, m)
	}
	m.scene = r.planned
	if s.aheadRun() != nil && (r.err != nil || r.failed.Load()) {
		return s.settle()
	}
	if r.chunk != nil && !r.synced {
		r.chunk.add(&chunkOp{act: m}, r.planned)
		return nil
	}
	if r.dry != nil {
		r.dry.record(m)
		r.ran(m)
		return nil
	}
	if s.aheadRun() == nil {
		ctx, done := mergedCancelContext(ctx, r.ctx)
		defer done()
		if err := s.runMove(ctx, m); err != nil {
			r.recoverFrom(ctx, m)
			return err
		}
		r.ran(m)
		return nil
	}
	r.queue(s, m)
	return nil
}

func (r *armRun) queue(s *beanjaminCoffee, m move) {
	if r.moves == nil {
		r.startExecution(s)
	}
	r.moves <- m
}

func (s *beanjaminCoffee) handOffEffect(effect func()) {
	if err := s.handOff(context.Background(), move{bookkeep: effect}); err != nil {
		s.activeOrderLogger().Debugf("effect skipped after an earlier failure: %v", err)
	}
}

func (s *beanjaminCoffee) syncRegion() (release func(), err error) {
	r := s.run
	if r == nil {
		s.activeOrderLogger().Warn("syncRegion: no arm run, moves already run directly")
		return func() {}, nil
	}
	if err := s.settle(); err != nil {
		return nil, err
	}
	r.synced = true
	return func() { r.synced = false }, nil
}

func (r *armRun) ran(m move) {
	if m.scene != nil {
		r.executed.Store(m.scene)
	}
}

const recoverTimeout = 5 * time.Second

func (r *armRun) recoverFrom(ctx context.Context, m move) {
	if m.recover == nil {
		return
	}
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoverTimeout)
	defer cancel()
	if sc := m.recover(recoverCtx); sc != nil {
		r.executed.Store(sc)
	}
}

func (r *armRun) startExecution(s *beanjaminCoffee) {
	moves := make(chan move, runQueueSize)
	done := make(chan error, 1)
	r.moves, r.done = moves, done
	go func() {
		var first error
		for m := range moves {
			if first != nil {
				continue
			}
			if err := s.runMoveRecovered(r.ctx, m); err != nil {
				first = &executionError{err: err}
				r.recoverFrom(r.ctx, m)
				r.failed.Store(true)
				continue
			}
			r.ran(m)
		}
		done <- first
	}()
}

type executionError struct{ err error }

func (e *executionError) Error() string { return e.err.Error() }
func (e *executionError) Unwrap() error { return e.err }

func executionCause(err error) error {
	var ee *executionError
	if errors.As(err, &ee) {
		return ee.err
	}
	return err
}

func (s *beanjaminCoffee) runMoveRecovered(ctx context.Context, m move) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during %q: %v", m.name, r)
		}
	}()
	return s.runMove(ctx, m)
}

func (s *beanjaminCoffee) runMove(ctx context.Context, m move) error {
	if m.bookkeep != nil {
		m.bookkeep()
	}
	if m.positions != nil {
		if err := s.runTrajectory(ctx, m); err != nil {
			return fmt.Errorf("move to %q failed: %w", m.name, stoppedFromOutside(ctx, err))
		}
	}
	switch m.gripper {
	case openGripperAction:
		if err := s.gripper.Open(ctx, nil); err != nil {
			return fmt.Errorf("open gripper: %w", err)
		}
	case closeGripperAction:
		if _, err := s.gripper.Grab(ctx, nil); err != nil {
			return fmt.Errorf("close gripper: %w", err)
		}
	case noGripperAction:
	}
	if m.run != nil {
		if err := m.run(ctx); err != nil {
			return err
		}
	}
	return sleepCtx(ctx, m.sleep, m.name)
}

func (s *beanjaminCoffee) runTrajectory(ctx context.Context, m move) error {
	ctx, span := trace.StartSpan(ctx, "beanjamin::executeStep::"+m.name)
	defer span.End()

	now, err := s.arm.CurrentInputs(ctx)
	if err != nil {
		return fmt.Errorf("get current inputs: %w", err)
	}
	if err := awayFromStart(now, m.start); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("moving to %q", m.name)
	return s.runPositions(ctx, m.name, m.positions, m.speed, m.repeatFor)
}

func awayFromStart(now, start []referenceframe.Input) error {
	if len(now) != len(start) {
		return fmt.Errorf("arm reports %d joints, the plan starts with %d", len(now), len(start))
	}
	var off []string
	for i := range now {
		if d := now[i] - start[i]; math.Abs(d) > planAheadStartToleranceRad {
			off = append(off, fmt.Sprintf("joint %d is %+.1f° off", i+1, radToDeg(d)))
		}
	}
	if len(off) == 0 {
		return nil
	}
	return fmt.Errorf("arm is not where the plan starts: %s; the move before it stopped short, or something else moved the arm",
		strings.Join(off, ", "))
}

// stoppedFromOutside rewords an arm call that was cancelled while ctx was not:
// neither this order nor its operator asked for that stop.
func stoppedFromOutside(ctx context.Context, err error) error {
	if ctx.Err() != nil || status.Code(err) != codes.Canceled {
		return err
	}
	return fmt.Errorf("stopped by something outside this run, such as another command to the arm or its connection closing: %w", err)
}
