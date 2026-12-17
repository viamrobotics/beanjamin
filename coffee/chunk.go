package coffee

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

const (
	chunkPlanTimeout           = 60 * time.Second
	chunkBacktrackBranchFactor = 5
)

type chunkOp struct {
	motion  *motionRequest
	pause   time.Duration
	join    bool
	recover func(ctx context.Context, segments [][][]referenceframe.Input) *sceneState
	scene   *sceneState

	act move
}

type chunk struct {
	name  string
	ops   []*chunkOp
	start referenceframe.FrameSystemInputs
	begin *sceneState
	// whole counts the allOrNothing stretches being recorded into the chunk;
	// while one is, the chunk is never flushed.
	whole int
}

func (c *chunk) add(op *chunkOp, planned *sceneState) {
	if len(c.ops) == 0 {
		c.begin = planned
	}
	if op.scene == nil {
		op.scene = planned
	}
	if op.motion == nil {
		op.act.scene = op.scene
	}
	c.ops = append(c.ops, op)
}

func (c *chunk) hasMotions() bool {
	if c == nil {
		return false
	}
	for _, op := range c.ops {
		if op.motion != nil {
			return true
		}
	}
	return false
}

func (c *chunk) lastGoal() (string, *referenceframe.PoseInFrame) {
	if c == nil {
		return "", nil
	}
	for i := len(c.ops) - 1; i >= 0; i-- {
		if m := c.ops[i].motion; m != nil {
			poses := m.req.Goals[len(m.req.Goals)-1].Poses()
			if len(poses) != 1 {
				return "", nil
			}
			for frame, goal := range poses {
				return frame, goal
			}
		}
	}
	return "", nil
}

func (c *chunk) armlessStart(arm string) referenceframe.FrameSystemInputs {
	start := make(referenceframe.FrameSystemInputs, len(c.start))
	for name, in := range c.start {
		if name != arm {
			start[name] = in
		}
	}
	return start
}

func (s *beanjaminCoffee) inChunk(name string, record func() error) error {
	r := s.run
	if r == nil || r.synced || r.chunk != nil {
		return record()
	}
	r.chunk = &chunk{name: name}
	defer func() { r.chunk = nil }()
	if err := record(); err != nil {
		if c := r.chunk; len(c.ops) > 0 {
			r.planned = c.begin
		}
		return err
	}
	return s.flushChunk()
}

// allOrNothing records a stretch of moves that must run whole or not at all,
// such as the ice flap's hook, pull, hold and release. While it records, a
// motion that cannot be built without the arm's joints fails instead of
// flushing the moves recorded before it, and anything else that would flush
// the chunk fails too. If record fails, whatever it recorded is dropped from
// the chunk, so a caller that goes on to run the chunk's earlier moves
// (brewAndPrep settles after a failed prep) never runs part of the stretch.
// Outside a chunk (no run, or a sync region) the moves run as they are
// recorded, so a caller must not rely on it there.
func (s *beanjaminCoffee) allOrNothing(record func() error) error {
	r := s.run
	if r == nil || r.synced || r.chunk == nil {
		return record()
	}
	c := r.chunk
	kept, planned := len(c.ops), r.planned
	c.whole++
	err := record()
	c.whole--
	if err == nil {
		return nil
	}
	c.ops = c.ops[:kept]
	if kept == 0 {
		c.start, c.begin = nil, nil
	}
	r.planned = planned
	return err
}

func (s *beanjaminCoffee) handsOff(record func() error) (bool, error) {
	r := s.run
	if r == nil || r.synced || r.chunk == nil {
		return true, record()
	}
	flushes := r.flushes
	err := record()
	return r.flushes != flushes, err
}

type motionBuilder func(start referenceframe.FrameSystemInputs) (*motionRequest, error)

func (s *beanjaminCoffee) addMotion(ctx, cancelCtx context.Context, name string, op chunkOp, build motionBuilder) error {
	r := s.run
	if r == nil {
		return s.runMotionNow(ctx, cancelCtx, op.pause, build)
	}
	if r.synced {
		ctx, done := mergedCancelContext(ctx, r.ctx)
		defer done()
		return s.runMotionNow(ctx, cancelCtx, op.pause, build)
	}
	return s.inChunk(name, func() error { return s.recordMotion(r, &op, build) })
}

func (s *beanjaminCoffee) recordMotion(r *armRun, op *chunkOp, build motionBuilder) error {
	m, err := s.recordedMotion(r, build)
	if err != nil && r.chunk.hasMotions() && r.chunk.whole == 0 {
		if err := s.flushChunk(); err != nil {
			return err
		}
		m, err = s.recordedMotion(r, build)
	}
	if err != nil {
		return err
	}
	op.motion = m
	r.chunk.add(op, r.planned)
	return nil
}

func (s *beanjaminCoffee) recordedMotion(r *armRun, build motionBuilder) (*motionRequest, error) {
	c := r.chunk
	if c.hasMotions() {
		return build(c.armlessStart(s.cfg.ArmName))
	}
	inputs, err := s.expectedInputs(r.ctx)
	if err != nil {
		return nil, err
	}
	c.start = inputs
	return build(inputs)
}

func (s *beanjaminCoffee) runMotionNow(ctx, cancelCtx context.Context, pause time.Duration, build motionBuilder) error {
	if s.run != nil && s.run.dry != nil {
		return errors.New("plan_only: this step moves the arm before the rest can be planned, so it cannot be planned on its own")
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	_, inputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return err
	}
	m, err := build(inputs)
	if err != nil {
		return err
	}
	if err := s.runMotion(ctx, m); err != nil {
		return err
	}
	return sleepCtx(ctx, pause, m.name)
}

func sleepCtx(ctx context.Context, d time.Duration, name string) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cancelled during pause after %q: %w", name, ctx.Err())
	}
}

func (s *beanjaminCoffee) flushChunk() error {
	r := s.run
	if r == nil || r.chunk == nil || len(r.chunk.ops) == 0 {
		return nil
	}
	c := r.chunk
	if c.whole > 0 && r.err == nil && !r.failed.Load() {
		return fmt.Errorf("chunk %q: something needed the arm's joints partway through a stretch that must run whole; nothing of it ran", c.name)
	}
	ops, start, begin := c.ops, c.start, c.begin
	c.ops, c.start, c.begin = nil, nil, nil
	if r.err != nil || r.failed.Load() {
		r.planned = begin
		return nil
	}
	var motions []*motionRequest
	for _, op := range ops {
		if op.motion != nil {
			motions = append(motions, op.motion)
		}
	}
	trajectories, err := s.planChunk(c.name, motions)
	if err == nil {
		err = s.checkChunkTurns(start[s.cfg.ArmName], motions, trajectories)
	}
	if err != nil {
		r.planned = begin
		if settleErr := s.settle(); settleErr != nil {
			return settleErr
		}
		return err
	}

	r.flushes++
	from := start[s.cfg.ArmName]
	planned := 0
	var joined [][][]referenceframe.Input
	var joinedFrom []referenceframe.Input
	for _, op := range ops {
		m := op.act
		if op.motion != nil {
			positions := trajectories[planned]
			planned++
			if len(joined) == 0 {
				joinedFrom = from
			}
			joined = append(joined, positions)
			from = positions[len(positions)-1]
			if op.join {
				continue
			}
			var all [][]referenceframe.Input
			for _, seg := range joined {
				all = append(all, seg...)
			}
			m = move{
				name:      op.motion.name,
				positions: all,
				start:     joinedFrom,
				speed:     buildMoveOptions(s.moveOptions(op.motion.speed)),
				repeatFor: op.motion.repeatFor,
				sleep:     op.pause,
				scene:     op.scene,
			}
			if op.recover != nil {
				segments, recover := joined, op.recover
				m.recover = func(ctx context.Context) *sceneState { return recover(ctx, segments) }
			}
			joined = nil
		}
		if err := s.dispatch(r, m); err != nil {
			return err
		}
	}
	if planned > 0 {
		r.planned = r.planned.withArm(s.cfg.ArmName, from)
	}
	return nil
}

// checkChunkTurns holds each planned motion that carries a turnLimit to it,
// from where the previous motion ends (from, for the first).
func (s *beanjaminCoffee) checkChunkTurns(from []referenceframe.Input, motions []*motionRequest, trajectories [][][]referenceframe.Input) error {
	for i, m := range motions {
		if m.turnLimit != nil && from != nil {
			if err := m.turnLimit.check(m.name, from, trajectories[i]); err != nil {
				return err
			}
		}
		from = trajectories[i][len(trajectories[i])-1]
	}
	return nil
}

func (s *beanjaminCoffee) dispatch(r *armRun, m move) error {
	if r.dry != nil {
		r.dry.record(m)
		r.ran(m)
		return nil
	}
	if s.aheadRun() != nil {
		r.queue(s, m)
		return nil
	}
	if err := s.runMoveRecovered(r.ctx, m); err != nil {
		r.recoverFrom(r.ctx, m)
		r.planned = r.executed.Load().withInputs(nil)
		return err
	}
	r.ran(m)
	return nil
}

func (s *beanjaminCoffee) planChunk(name string, motions []*motionRequest) ([][][]referenceframe.Input, error) {
	if len(motions) == 0 {
		return nil, nil
	}
	logger := s.activeOrderLogger()
	reqs := make([]*armplanning.PlanRequest, len(motions))
	for i, m := range motions {
		m.req.PlannerOptions = withPlanTimeout(m.req.PlannerOptions)
		reqs[i] = m.req
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(s.run.ctx, chunkPlanTimeout)
	plans, metas, planErr := armplanning.PlanMotionSequence(ctx, logger, reqs,
		&armplanning.SequenceOptions{BacktrackBranchFactor: chunkBacktrackBranchFactor})
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	cancel()
	took := time.Since(began).Round(time.Millisecond)

	sequenceFailed := planErr != nil
	solved := 0
	if !sequenceFailed {
		for ; solved < len(reqs); solved++ {
			if planErr = planShortOfGoal(reqs[solved], plans[solved]); planErr != nil {
				break
			}
		}
	}
	if planErr != nil {
		at, err := solved, planErr
		switch {
		case timedOut:
			at = stuckMotion(metas, solved)
			err = fmt.Errorf("ran out of planning time (%d backtracks)", totalBacktracks(metas))
			if at > 0 && metas[at-1] != nil && metas[at-1].BacktrackCounter > 0 {
				err = fmt.Errorf("ran out of planning time: it could not be planned from where %q ended (%d backtracks)",
					motions[at-1].name, totalBacktracks(metas))
			}
		case sequenceFailed:
			at = stuckMotion(metas, solved)
		}
		s.saveChunkPlans(name, began, motions, plans, solved, err)
		return nil, fmt.Errorf("%w (chunk %q, at %q, motion %d of %d, after %s): %w",
			errMotionPlanning, name, motions[at].name, at+1, len(motions), took, err)
	}
	s.saveChunkPlans(name, began, motions, plans, solved, nil)

	trajectories := make([][][]referenceframe.Input, len(plans))
	for i, plan := range plans {
		positions, err := s.armInputs(plan, motions[i].label)
		if err != nil {
			return nil, err
		}
		if len(positions) == 0 {
			return nil, fmt.Errorf("plan for %q has an empty trajectory", motions[i].name)
		}
		trajectories[i] = positions
	}
	logger.Infof("planned %q: %d motion(s) in %s (%d backtracks)", name, len(motions), took, totalBacktracks(metas))
	return trajectories, nil
}

const (
	planGoalTolMm   = 1.0
	planGoalTolDegs = 1.0
)

// planShortOfGoal reports a plan that does not end within planGoalTolMm and
// planGoalTolDegs of req's final goal. It looks at where the plan ends rather
// than at its meta, whose counts PlanMotionSequence sums over every attempt at
// the request.
func planShortOfGoal(req *armplanning.PlanRequest, plan motionplan.Plan) error {
	if plan == nil {
		return errors.New("no plan")
	}
	traj := plan.Trajectory()
	if len(traj) == 0 {
		return errors.New("empty trajectory")
	}
	last := traj[len(traj)-1].ToLinearInputs()
	for frame, goal := range req.Goals[len(req.Goals)-1].Poses() {
		tf, err := req.FrameSystem.Transform(last, referenceframe.NewPoseInFrame(frame, spatialmath.NewZeroPose()), goal.Parent())
		if err != nil {
			return fmt.Errorf("locate %q at the end of the plan: %w", frame, err)
		}
		reached := tf.(*referenceframe.PoseInFrame).Pose()
		if d := reached.Point().Sub(goal.Pose().Point()).Norm(); d > planGoalTolMm {
			return fmt.Errorf("plan ends %.1fmm from the goal for %q", d, frame)
		}
		between := spatialmath.OrientationBetween(reached.Orientation(), goal.Pose().Orientation())
		if degs := math.Abs(spatialmath.QuatToR4AA(between.Quaternion()).Theta) * 180 / math.Pi; degs > planGoalTolDegs {
			return fmt.Errorf("plan ends %.1f° from the goal for %q", degs, frame)
		}
	}
	return nil
}

func (s *beanjaminCoffee) saveChunkPlans(
	name string, began time.Time, motions []*motionRequest, plans []motionplan.Plan, solved int, planErr error,
) {
	for i, m := range motions {
		plan, err := motionplan.Plan(nil), planErr
		if i < solved {
			plan, err = plans[i], nil
		}
		s.savePlanFile(m.req, plan, m.label, err, chunkPlanFileName(began, name, i, len(motions), m.label))
	}
}

func chunkPlanFileName(began time.Time, chunk string, i, n int, label string) string {
	width := len(strconv.Itoa(n))
	return fmt.Sprintf("%s_chunk_%s_%0*dof%d_%s", began.Format(planStampLayout), slugify(chunk), width, i+1, n, label)
}

func stuckMotion(metas []*armplanning.PlanMeta, solved int) int {
	most, at := 0, -1
	for i, m := range metas {
		if m != nil && m.BacktrackCounter > most {
			most, at = m.BacktrackCounter, i
		}
	}
	if at >= 0 && at+1 < len(metas) {
		return at + 1
	}
	return max(min(solved, len(metas)-1), 0)
}

func totalBacktracks(metas []*armplanning.PlanMeta) int {
	n := 0
	for _, m := range metas {
		if m != nil {
			n += m.BacktrackCounter
		}
	}
	return n
}
