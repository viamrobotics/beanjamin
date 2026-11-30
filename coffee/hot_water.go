package coffee

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

const (
	frameHotWaterLever  = "hot-water-lever"
	frameHotWaterCollar = "hot-water-collar"
	frameHotWaterHinge  = frameHotWaterCollar

	defaultHotWaterOpenDegs = 45

	hotWaterTurnDegsPerStep = 5

	hotWaterApproachMm = 150

	// Pour times. The machine stops a pour on its own after about 30 s, which
	// fills ~3/4 of a mug.
	defaultHotWaterPourSec          = 28
	defaultAmericanoHotWaterPourSec = 15
	maxHotWaterPourSec              = 30
)

func (s *beanjaminCoffee) openHotWater(ctx, cancelCtx context.Context) error {
	if s.hotWaterLeverAt(s.hotWaterOpenDegs()) {
		return nil
	}
	return s.hotWaterRoutine(ctx, cancelCtx, "open_hot_water", "Pouring hot water", func(l *hotWaterLever) error {
		return l.turnTo(s.hotWaterOpenDegs())
	})
}

func (s *beanjaminCoffee) closeHotWater(ctx, cancelCtx context.Context) error {
	if s.hotWaterLeverAt(0) {
		return nil
	}
	return s.hotWaterRoutine(ctx, cancelCtx, "close_hot_water", "Closing hot water", func(l *hotWaterLever) error {
		return l.turnTo(0)
	})
}

func (s *beanjaminCoffee) hotWaterLeverAt(deg float64) bool {
	if at := s.scene().hotWaterOpenDegs; math.Abs(at-deg) < 0.5 {
		s.logger.Infof("the hot water lever already stands at %.1f°; nothing to turn", at)
		return true
	}
	return false
}

func (s *beanjaminCoffee) pourHotWater(ctx, cancelCtx context.Context, pour time.Duration) error {
	return s.hotWaterRoutine(ctx, cancelCtx, "pour_hot_water", "Pouring hot water", func(l *hotWaterLever) error {
		if err := l.turnTo(s.hotWaterOpenDegs()); err != nil {
			return err
		}
		s.activeOrderLogger().Infof("pour_hot_water: pouring for %s", pour)
		pourCtx, done := mergedCancelContext(ctx, cancelCtx)
		defer done()
		if err := s.handOff(pourCtx, move{name: "pour hot water", sleep: pour}); err != nil {
			return err
		}
		return l.turnTo(0)
	})
}

func (s *beanjaminCoffee) hotWaterRoutine(ctx, cancelCtx context.Context, action, stepLabel string, turns func(*hotWaterLever) error) error {
	if s.cfg.HotWaterLeverGripRelativePose == nil {
		return fmt.Errorf("%s requires hot_water_lever_grip_relative_pose", action)
	}
	sc := s.scene()
	if !sc.filterFrameLocked {
		return fmt.Errorf("%s needs empty claws: lock the portafilter into the machine and release it first (lock_portafilter, release_filter)", action)
	}
	if sc.heldItemAttached || sc.heldMilk != "" {
		return fmt.Errorf("%s needs empty claws, but the gripper is holding something", action)
	}
	return s.inChunk(action, func() error {
		s.setStep(stepLabel)
		l, err := s.gripHotWaterLever(ctx, cancelCtx, action)
		if err != nil {
			return err
		}
		if err := turns(l); err != nil {
			return err
		}
		return l.release()
	})
}

type hotWaterLever struct {
	s              *beanjaminCoffee
	ctx, cancelCtx context.Context
	action         string
	inputs         *referenceframe.LinearInputs
	gripRel        spatialmath.Pose
	baseOriginPose spatialmath.Pose
	collisions     []AllowedCollision
}

func (s *beanjaminCoffee) gripHotWaterLever(ctx, cancelCtx context.Context, action string) (*hotWaterLever, error) {
	sc := s.scene()
	fs := sc.fs
	l := &hotWaterLever{
		s: s, ctx: ctx, cancelCtx: cancelCtx, action: action,
		inputs:     placement{inputs: sc.inputs}.fullInputs(fs).ToLinearInputs(),
		gripRel:    relativePoseToSpatial(s.cfg.HotWaterLeverGripRelativePose),
		collisions: s.filterFakeModeCollisions(hotWaterLeverCollisions()),
	}
	var err error
	if l.baseOriginPose, err = hingeClosedOrigin(fs, frameHotWaterHinge, sc.hotWaterOpenDegs); err != nil {
		return nil, err
	}
	grip, err := hotWaterGripWorld(fs, l.inputs, l.gripRel)
	if err != nil {
		return nil, err
	}
	if err := s.executeStep(ctx, cancelCtx, Step{PoseName: clawPoseHotWaterApproach, PoseSwitch: s.clawsSw}); err != nil {
		return nil, fmt.Errorf("move to %s: %w", clawPoseHotWaterApproach, err)
	}
	if err := s.moveToRawPose(ctx,
		&poseData{pose: hotWaterStandoff(grip), refFrame: referenceframe.World, componentName: frameGripPoint},
		nil, nil, speedArmDefault); err != nil {
		return nil, fmt.Errorf("approach the hot water lever: %w", err)
	}
	if s.gripper != nil {
		if err := s.openGripper(ctx); err != nil {
			return nil, fmt.Errorf("open gripper for the hot water lever: %w", err)
		}
	}
	if err := s.moveToRawPose(ctx,
		&poseData{pose: grip, refFrame: referenceframe.World, componentName: frameGripPoint},
		defaultApproachConstraint, l.collisions, speedSlow); err != nil {
		return nil, fmt.Errorf("slide onto the hot water lever: %w", err)
	}
	if s.gripper != nil {
		if err := s.closeGripper(ctx); err != nil {
			return nil, fmt.Errorf("grip the hot water lever: %w", err)
		}
	}
	return l, nil
}

func (l *hotWaterLever) turnTo(toDeg float64) error {
	s := l.s
	before := s.scene()
	fromDeg := before.hotWaterOpenDegs
	if math.Abs(toDeg-fromDeg) < 0.5 {
		return nil
	}
	sweep := computeDoorSweep(fromDeg, toDeg, hotWaterTurnDegsPerStep)
	s.activeOrderLogger().Infof("%s: turning the lever %.1f°→%.1f° in %d steps", l.action, fromDeg, toDeg, len(sweep)-1)
	thetas := sweep[1:]
	for i, theta := range thetas {
		turned, err := copyFrameSystem(before.fs)
		if err != nil {
			return err
		}
		if err := setHingeTheta(turned, frameHotWaterHinge, l.baseOriginPose, theta); err != nil {
			return err
		}
		gripNow, err := hotWaterGripWorld(turned, l.inputs, l.gripRel)
		if err != nil {
			return err
		}
		goal := armplanning.NewPlanState(referenceframe.FrameSystemPoses{
			frameGripPoint: referenceframe.NewPoseInFrame(referenceframe.World, gripNow),
		}, nil)
		op := chunkOp{join: i < len(thetas)-1}
		if !op.join {
			op.recover = func(ctx context.Context, segments [][][]referenceframe.Input) *sceneState {
				return s.hotWaterTurnedTo(ctx, before, l.baseOriginPose, fromDeg, thetas, segments)
			}
		}
		if err := s.addMotion(l.ctx, l.cancelCtx, l.action, op, func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			return &motionRequest{
				name:  l.action,
				label: l.action,
				req: &armplanning.PlanRequest{
					FrameSystem: turned,
					Goals:       []*armplanning.PlanState{goal},
					StartState:  armplanning.NewPlanState(nil, start),
					Constraints: buildConstraints(doorSweepConstraint, l.collisions),
				},
				speed: speedSlow,
			}, nil
		}); err != nil {
			return fmt.Errorf("%s step θ=%.1f: %w", l.action, theta, err)
		}
	}
	return s.editScene(func(sc *sceneState) error {
		sc.hotWaterOpenDegs = toDeg
		return setHingeTheta(sc.fs, frameHotWaterHinge, l.baseOriginPose, toDeg)
	})
}

func (l *hotWaterLever) release() error {
	s := l.s
	if s.gripper != nil {
		if err := s.openGripper(l.ctx); err != nil {
			return fmt.Errorf("release the hot water lever: %w", err)
		}
	}
	grip, err := hotWaterGripWorld(s.scene().fs, l.inputs, l.gripRel)
	if err != nil {
		return err
	}
	if err := s.moveToRawPose(l.ctx,
		&poseData{pose: hotWaterStandoff(grip), refFrame: referenceframe.World, componentName: frameGripPoint},
		defaultApproachConstraint, l.collisions, speedArmDefault); err != nil {
		return fmt.Errorf("back off the hot water lever: %w", err)
	}
	if s.gripper != nil {
		if err := s.closeGripper(l.ctx); err != nil {
			return fmt.Errorf("close gripper after releasing the hot water lever: %w", err)
		}
	}
	return nil
}

func hotWaterGripWorld(fs *referenceframe.FrameSystem, inputs *referenceframe.LinearInputs, gripRel spatialmath.Pose) (spatialmath.Pose, error) {
	tf, err := fs.Transform(inputs, referenceframe.NewPoseInFrame(frameHotWaterHinge, gripRel), referenceframe.World)
	if err != nil {
		return nil, fmt.Errorf("hot water lever grip to world: %w", err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

func hotWaterStandoff(grip spatialmath.Pose) spatialmath.Pose {
	return spatialmath.Compose(grip, spatialmath.NewPoseFromPoint(r3.Vector{Z: -hotWaterApproachMm}))
}

func (s *beanjaminCoffee) hotWaterTurnedTo(
	ctx context.Context, before *sceneState, baseOriginPose spatialmath.Pose, fromDeg float64, thetas []float64, segments [][][]referenceframe.Input,
) *sceneState {
	var positions [][]referenceframe.Input
	var thetaOf []float64
	for i, seg := range segments {
		positions = append(positions, seg...)
		for range seg {
			thetaOf = append(thetaOf, thetas[i])
		}
	}
	reached := fromDeg
	if actual, err := s.arm.CurrentInputs(ctx); err != nil {
		s.logger.Warnf("could not read the arm to locate the hot water lever after a failed turn, assuming %.1f°: %v", fromDeg, err)
	} else {
		reached = nearestTheta(actual, positions, thetaOf, fromDeg)
	}
	turned, err := before.clone()
	if err != nil {
		s.logger.Errorf("could not copy the scene to re-place the hot water lever at %.1f° after a failed turn; "+
			"run reset_world before moving again: %v", reached, err)
		return nil
	}
	turned.hotWaterOpenDegs = reached
	if err := setHingeTheta(turned.fs, frameHotWaterHinge, baseOriginPose, reached); err != nil {
		s.logger.Errorf("could not re-place the hot water lever model at %.1f° after a failed turn; "+
			"run reset_world before moving again: %v", reached, err)
	}
	return turned
}

func (s *beanjaminCoffee) hotWaterOpenDegs() float64 {
	return orDefault(s.cfg.HotWaterOpenDegs, defaultHotWaterOpenDegs)
}

func (s *beanjaminCoffee) hotWaterPourTime(drink string) time.Duration {
	sec := orDefault(s.cfg.HotWaterPourSec, defaultHotWaterPourSec)
	if drink == "americano" {
		sec = orDefault(s.cfg.AmericanoHotWaterPourSec, defaultAmericanoHotWaterPourSec)
	}
	return time.Duration(sec * float64(time.Second))
}
