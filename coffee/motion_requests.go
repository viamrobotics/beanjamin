package coffee

import (
	"context"
	"fmt"
	"time"

	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

const pivotStartToleranceMm = 2.0

type motionRequest struct {
	name      string
	label     string
	req       *armplanning.PlanRequest
	speed     moveSpeed
	repeatFor time.Duration
	// turnLimit, when set, refuses a plan that turns a joint further than it
	// allows from the move's start (checked before the arm moves).
	turnLimit *jointTurnLimit
}

func toWorld(
	fs *referenceframe.FrameSystem, inputs referenceframe.FrameSystemInputs, frame string, pose spatialmath.Pose,
) (spatialmath.Pose, error) {
	tf, err := fs.Transform(inputs.ToLinearInputs(), referenceframe.NewPoseInFrame(frame, pose), referenceframe.World)
	if err != nil {
		return nil, err
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

func (s *beanjaminCoffee) stepMotion(ctx context.Context, step Step, start referenceframe.FrameSystemInputs) (*motionRequest, error) {
	switch {
	case step.PivotFromPose != "":
		return s.pivotMotion(ctx, step, start)
	case step.ArcFromPose != "":
		m, err := s.arcMotion(ctx, step, start)
		if err != nil {
			return nil, fmt.Errorf("arc %q → %q: %w", step.ArcFromPose, step.PoseName, err)
		}
		return m, nil
	case step.CircularRadiusMm > 0:
		m, err := s.circularMotion(ctx, step, start)
		if err != nil {
			return nil, fmt.Errorf("circular motion around %q: %w", step.PoseName, err)
		}
		return m, nil
	}
	pd, err := s.resolvePose(ctx, step.PoseSwitch, step.PoseName)
	if err != nil {
		return nil, err
	}
	if step.NoSpill {
		m, err := s.carryMotion(step.PoseName, pd, step.AllowedCollisions, step.Speed, start)
		if err != nil {
			return nil, fmt.Errorf("no-spill carry to %q failed: %w", step.PoseName, err)
		}
		return m, nil
	}
	m, err := s.rawMotion(step.PoseName, pd, step.LinearConstraint, step.OrientationToleranceDegs, step.AllowedCollisions, step.Speed, start)
	if err != nil {
		return nil, fmt.Errorf("move to %q failed: %w", step.PoseName, err)
	}
	return m, nil
}

func (s *beanjaminCoffee) rawMotion(
	name string,
	pd *poseData,
	lc *StepLinearConstraint,
	orientTolDegs float64,
	allowedCollisions []AllowedCollision,
	speed moveSpeed,
	start referenceframe.FrameSystemInputs,
) (*motionRequest, error) {
	logger := s.activeOrderLogger()
	fs := s.scene().fs

	goalPose, err := toWorld(fs, start, pd.refFrame, pd.pose)
	if err != nil {
		return nil, fmt.Errorf("transform destination to world: %w", err)
	}

	allowedCollisions = s.filterFakeModeCollisions(s.scene().appendHeldItemCollisions(allowedCollisions))
	constraints := withPathOrientationConstraint(buildConstraints(lc, allowedCollisions), orientTolDegs)
	plannerOpts := plannerOptionsForConstraint(lc)
	if lc != nil {
		logger.Infof("applying linear constraint (line=%.1fmm, orient=%.1f°)",
			lc.LineToleranceMm, lc.OrientationToleranceDegs)
	} else {
		logger.Infof("applying %.1fmm collision buffer", plannerOpts.CollisionBufferMM)
	}
	if orientTolDegs > 0 {
		logger.Infof("applying path orientation constraint (±%.1f°)", orientTolDegs)
	}
	if len(allowedCollisions) > 0 {
		logger.Infof("allowing %d collision pair(s)", len(allowedCollisions))
	}

	return &motionRequest{
		name:  name,
		label: "move",
		req: &armplanning.PlanRequest{
			FrameSystem: fs,
			Goals: []*armplanning.PlanState{
				armplanning.NewPlanState(referenceframe.FrameSystemPoses{
					pd.componentName: referenceframe.NewPoseInFrame(referenceframe.World, goalPose),
				}, nil),
			},
			StartState:     armplanning.NewPlanState(nil, start),
			Constraints:    constraints,
			PlannerOptions: plannerOpts,
		},
		speed: speed,
	}, nil
}

func worldGoals(
	fs *referenceframe.FrameSystem,
	inputs referenceframe.FrameSystemInputs,
	refFrame, componentName string,
	poses []spatialmath.Pose,
) ([]*armplanning.PlanState, error) {
	goals := make([]*armplanning.PlanState, 0, len(poses))
	for _, pose := range poses {
		world, err := toWorld(fs, inputs, refFrame, pose)
		if err != nil {
			return nil, fmt.Errorf("transform waypoint to world: %w", err)
		}
		goals = append(goals, armplanning.NewPlanState(
			referenceframe.FrameSystemPoses{componentName: referenceframe.NewPoseInFrame(referenceframe.World, world)}, nil,
		))
	}
	return goals, nil
}

func (s *beanjaminCoffee) pivotMotion(ctx context.Context, step Step, start referenceframe.FrameSystemInputs) (*motionRequest, error) {
	logger := s.activeOrderLogger()
	fs := s.scene().fs

	startPD, err := s.resolvePose(ctx, step.PoseSwitch, step.PivotFromPose)
	if err != nil {
		return nil, fmt.Errorf("pivot start: %w", err)
	}
	endPD, err := s.resolvePose(ctx, step.PoseSwitch, step.PoseName)
	if err != nil {
		return nil, fmt.Errorf("pivot end: %w", err)
	}
	if startPD.componentName != endPD.componentName {
		return nil, fmt.Errorf("pivot %q → %q: component mismatch (%q vs %q)",
			step.PivotFromPose, step.PoseName, startPD.componentName, endPD.componentName)
	}

	actual, err := s.pivotStartPose(fs, start, startPD)
	if err != nil {
		return nil, fmt.Errorf("pivot %q: current pose of %q: %w", step.PivotFromPose, startPD.componentName, err)
	}
	seed, dist := pivotSeedPoint(startPD.pose.Point(), endPD.pose.Point(), actual.Point())
	if dist > pivotStartToleranceMm {
		return nil, fmt.Errorf("pivot %q → %q: arm is %.2f mm off the pivot line (max %.1f mm) — refusing to pivot about the wrong point",
			step.PivotFromPose, step.PoseName, dist, pivotStartToleranceMm)
	}
	fromPose := spatialmath.NewPose(seed, actual.Orientation())

	targets := []spatialmath.Pose{endPD.pose}
	if step.PivotExtraDegrees != 0 {
		over, err := pivotOvershootPose(startPD.pose, endPD.pose, step.PivotExtraDegrees)
		if err != nil {
			return nil, fmt.Errorf("pivot %q → %q: %w", step.PivotFromPose, step.PoseName, err)
		}
		targets = []spatialmath.Pose{over, endPD.pose}
	}

	var poses []spatialmath.Pose
	segStart := fromPose
	for _, target := range targets {
		seg := computePivotPoses(logger, segStart, target, step.PivotDegreesPerStep)
		poses = append(poses, seg[1:]...)
		segStart = target
	}
	logger.Infof("pivot %q → %q: %d waypoints (%.1f°/step, %.1f° overshoot)",
		step.PivotFromPose, step.PoseName, len(poses), step.PivotDegreesPerStep, step.PivotExtraDegrees)

	goals, err := worldGoals(fs, start, startPD.refFrame, startPD.componentName, poses)
	if err != nil {
		return nil, err
	}

	return &motionRequest{
		name:  step.PoseName,
		label: "pivot",
		req: &armplanning.PlanRequest{
			FrameSystem: fs,
			Goals:       goals,
			StartState:  armplanning.NewPlanState(nil, start),
			Constraints: buildConstraints(step.LinearConstraint, s.filterFakeModeCollisions(s.scene().appendHeldItemCollisions(step.AllowedCollisions))),
		},
		speed: step.Speed,
	}, nil
}

func (s *beanjaminCoffee) arcMotion(ctx context.Context, step Step, start referenceframe.FrameSystemInputs) (*motionRequest, error) {
	fs := s.scene().fs
	fromPD, err := s.resolvePose(ctx, step.PoseSwitch, step.ArcFromPose)
	if err != nil {
		return nil, fmt.Errorf("arc start: %w", err)
	}
	toPD, err := s.resolvePose(ctx, step.PoseSwitch, step.PoseName)
	if err != nil {
		return nil, fmt.Errorf("arc end: %w", err)
	}
	if fromPD.componentName != toPD.componentName {
		return nil, fmt.Errorf("component mismatch (%q vs %q)", fromPD.componentName, toPD.componentName)
	}
	from, err := toWorld(fs, start, fromPD.refFrame, fromPD.pose)
	if err != nil {
		return nil, fmt.Errorf("arc start to world: %w", err)
	}
	to, err := toWorld(fs, start, toPD.refFrame, toPD.pose)
	if err != nil {
		return nil, fmt.Errorf("arc end to world: %w", err)
	}
	center, err := toWorld(fs, start, step.ArcCenterFrame, spatialmath.NewZeroPose())
	if err != nil {
		return nil, fmt.Errorf("arc center %q: %w", step.ArcCenterFrame, err)
	}
	poses, err := computeArcPoses(from, to, center.Point(), step.ArcDegreesPerStep)
	if err != nil {
		return nil, err
	}
	s.activeOrderLogger().Infof("arc %q → %q about %q: %d waypoints", step.ArcFromPose, step.PoseName, step.ArcCenterFrame, len(poses))

	goals, err := worldGoals(fs, start, referenceframe.World, toPD.componentName, poses)
	if err != nil {
		return nil, err
	}
	return &motionRequest{
		name:  step.PoseName,
		label: "arc",
		req: &armplanning.PlanRequest{
			FrameSystem: fs,
			Goals:       goals,
			StartState:  armplanning.NewPlanState(nil, start),
			Constraints: buildConstraints(step.LinearConstraint, s.filterFakeModeCollisions(s.scene().appendHeldItemCollisions(step.AllowedCollisions))),
		},
		speed: step.Speed,
	}, nil
}

func (s *beanjaminCoffee) pivotStartPose(
	fs *referenceframe.FrameSystem, start referenceframe.FrameSystemInputs, pd *poseData,
) (spatialmath.Pose, error) {
	at := placement{inputs: start}
	if _, known := start[s.cfg.ArmName]; !known {
		goalAt, ok := s.goalPlacement(start)
		if !ok {
			return nil, errUnplaceable
		}
		at = goalAt
	}
	tf, err := at.transform(fs, referenceframe.NewPoseInFrame(pd.componentName, spatialmath.NewZeroPose()), pd.refFrame)
	if err != nil {
		return nil, err
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

func (s *beanjaminCoffee) circularMotion(ctx context.Context, step Step, start referenceframe.FrameSystemInputs) (*motionRequest, error) {
	logger := s.activeOrderLogger()
	fs := s.scene().fs

	centerPD, err := s.resolvePose(ctx, step.PoseSwitch, step.PoseName)
	if err != nil {
		return nil, fmt.Errorf("circular center: %w", err)
	}

	pointsPerRev := step.CircularPointsPerRev
	if pointsPerRev < 4 {
		pointsPerRev = 8
	}

	poses := computeCircularPoses(centerPD.pose, step.CircularRadiusMm, pointsPerRev)
	logger.Infof("circular motion around %q: radius=%.1fmm, %d pts/rev",
		step.PoseName, step.CircularRadiusMm, pointsPerRev)

	goals, err := worldGoals(fs, start, centerPD.refFrame, centerPD.componentName, poses)
	if err != nil {
		return nil, err
	}

	return &motionRequest{
		name:  step.PoseName,
		label: "circular",
		req: &armplanning.PlanRequest{
			FrameSystem: fs,
			Goals:       goals,
			StartState:  armplanning.NewPlanState(nil, start),
			Constraints: buildConstraints(step.LinearConstraint, s.filterFakeModeCollisions(s.scene().appendHeldItemCollisions(step.AllowedCollisions))),
		},
		speed:     step.Speed,
		repeatFor: time.Duration(step.CircularDurationSec * float64(time.Second)),
	}, nil
}

func (s *beanjaminCoffee) carryMotion(
	name string, dest *poseData, allowedCollisions []AllowedCollision, speed moveSpeed, start referenceframe.FrameSystemInputs,
) (*motionRequest, error) {
	logger := s.activeOrderLogger()
	fs := s.scene().fs

	moveFrame := gripPoint
	if s.scene().heldItemAttached {
		moveFrame = heldItemFrameName
	}

	destPose, err := carryGoalForMoveFrame(fs, start, dest, moveFrame)
	if err != nil {
		return nil, err
	}

	logger.Infof("no-spill carry: moving %q to %q (path±%.0f°, buffer: %.1fmm)",
		moveFrame, name, noSpillOrientationToleranceDegs, freeMoveCollisionBufferMM)

	return &motionRequest{
		name:  name,
		label: "carry",
		req: &armplanning.PlanRequest{
			FrameSystem: fs,
			Goals: []*armplanning.PlanState{armplanning.NewPlanState(referenceframe.FrameSystemPoses{
				moveFrame: referenceframe.NewPoseInFrame(referenceframe.World, destPose),
			}, nil)},
			StartState: armplanning.NewPlanState(nil, start),
			Constraints: withNoSpillOrientationConstraint(
				buildConstraints(nil, s.filterFakeModeCollisions(s.scene().appendHeldItemCollisions(allowedCollisions)))),
			PlannerOptions: freeMovePlannerOptions(),
		},
		speed: speed,
	}, nil
}

func carryGoalForMoveFrame(
	fs *referenceframe.FrameSystem,
	inputs referenceframe.FrameSystemInputs,
	dest *poseData,
	moveFrame string,
) (spatialmath.Pose, error) {
	destPose, err := toWorld(fs, inputs, dest.refFrame, dest.pose)
	if err != nil {
		return nil, fmt.Errorf("transform carry destination to world: %w", err)
	}
	if moveFrame == dest.componentName {
		return destPose, nil
	}
	offTF, err := fs.Transform(referenceframe.NewZeroInputs(fs).ToLinearInputs(),
		referenceframe.NewPoseInFrame(moveFrame, spatialmath.NewZeroPose()), dest.componentName)
	if err != nil {
		return nil, fmt.Errorf("transform %q into %q: %w", moveFrame, dest.componentName, err)
	}
	return spatialmath.Compose(destPose, offTF.(*referenceframe.PoseInFrame).Pose()), nil
}

func (s *beanjaminCoffee) runMotion(ctx context.Context, m *motionRequest) error {
	positions, err := s.planTrajectory(ctx, m.req, m.label)
	if err != nil {
		return err
	}
	if m.turnLimit != nil {
		if err := m.turnLimit.check(m.name, m.req.StartState.Configuration()[s.cfg.ArmName], positions); err != nil {
			return err
		}
	}
	return s.runPositions(ctx, m.name, positions, buildMoveOptions(s.moveOptions(m.speed)), m.repeatFor)
}

func (s *beanjaminCoffee) runPositions(
	ctx context.Context, name string, positions [][]referenceframe.Input, speed *arm.MoveOptions, repeatFor time.Duration,
) error {
	if repeatFor <= 0 {
		return s.arm.MoveThroughJointPositions(ctx, positions, speed, nil)
	}
	deadline := time.Now().Add(repeatFor)
	for rev := 0; time.Now().Before(deadline); rev++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("cancelled during circular motion around %q: %w", name, ctx.Err())
		default:
		}
		s.activeOrderLogger().Debugf("circular revolution %d around %q", rev+1, name)
		if err := s.arm.MoveThroughJointPositions(ctx, positions, speed, nil); err != nil {
			return fmt.Errorf("execute circular revolution %d around %q: %w", rev+1, name, err)
		}
	}
	return nil
}
