package coffee

import (
	"context"
	"fmt"
	"math"

	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

const (
	frameFridgeDoor       = "fridge-door"
	frameFridgeHandleBall = "fridge-handle-ball"

	frameGripPoint = "grip-point"
)

func computeDoorSweep(closedDeg, openDeg, degPerStep float64) []float64 {
	total := math.Abs(openDeg - closedDeg)
	numSteps := max(1, int(math.Round(total/degPerStep)))
	out := make([]float64, numSteps+1)
	for i := 0; i <= numSteps; i++ {
		t := float64(i) / float64(numSteps)
		out[i] = closedDeg + (openDeg-closedDeg)*t
	}
	return out
}

// originFrameName is the frame setHingeTheta actually rotates. The RDK splits
// every frame-system part in two: "<name>_origin" carries the part's offset from
// its parent AND its collision geometry (a tailGeometryStaticFrame), while
// "<name>" is a child model frame that, for a geometry-only part like the door,
// is a zero static frame holding nothing. Rotating "<name>" therefore swings the
// handle subtree hanging off it but leaves the door panel obstacle frozen at its
// closed pose — the world model claims the fridge is shut while the arm pulls it
// open. Rotating "<name>_origin" moves the panel and the handle chain together.
// Same convention lockFilterFrame relies on (motion.go).
func originFrameName(frameName string) string { return frameName + "_origin" }

func setHingeTheta(fs *referenceframe.FrameSystem, frameName string, baseOriginPose spatialmath.Pose, thetaDeg float64) error {
	originName := originFrameName(frameName)
	origin := fs.Frame(originName)
	if origin == nil {
		return fmt.Errorf("hinged origin frame %q not found", originName)
	}
	parent, err := fs.Parent(origin)
	if err != nil {
		return fmt.Errorf("%s parent: %w", originName, err)
	}

	rz := spatialmath.NewPoseFromOrientation(&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: thetaDeg})
	rotated := spatialmath.Compose(baseOriginPose, rz)

	// Re-express the panel geometry for the rotated transform. Both frame types
	// this sees report their geometry already composed with their own transform,
	// i.e. in parent coordinates: a tailGeometryStaticFrame by definition, and the
	// plain static replacement built below because it deliberately stores geometry
	// that way (the frame system skips a frame's own transform when resolving
	// GeometriesInFrame, so parent coordinates are what land it in the right
	// world position — the pattern lockFilterFrame uses).
	var geom spatialmath.Geometry
	current, err := origin.Transform([]referenceframe.Input{})
	if err != nil {
		return fmt.Errorf("%s current transform: %w", originName, err)
	}
	if geos, gerr := origin.Geometries([]referenceframe.Input{}); gerr == nil && geos != nil && len(geos.Geometries()) > 0 {
		local := geos.Geometries()[0].Transform(spatialmath.PoseInverse(current))
		geom = local.Transform(rotated)
	}

	descendants := collectDescendants(fs, originName)
	fs.RemoveFrame(origin)

	var newOrigin referenceframe.Frame
	if geom != nil {
		newOrigin, err = referenceframe.NewStaticFrameWithGeometry(originName, rotated, geom)
	} else {
		newOrigin, err = referenceframe.NewStaticFrame(originName, rotated)
	}
	if err != nil {
		return fmt.Errorf("build rotated %s: %w", originName, err)
	}
	if err := fs.AddFrame(newOrigin, parent); err != nil {
		return fmt.Errorf("re-add %s: %w", originName, err)
	}
	for _, d := range descendants {
		p := fs.Frame(d.parentName)
		if err := fs.AddFrame(d.frame, p); err != nil {
			return fmt.Errorf("re-attach descendant %q under %q: %w", d.frame.Name(), d.parentName, err)
		}
	}
	return nil
}

func yawAboutWorldZ(p spatialmath.Pose, degs float64) spatialmath.Pose {
	rz := spatialmath.NewPoseFromOrientation(&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: degs})
	return spatialmath.Compose(rz, p)
}

func (s *beanjaminCoffee) ballWorldPose(fs *referenceframe.FrameSystem, inputs *referenceframe.LinearInputs) (spatialmath.Pose, error) {
	tf, err := fs.Transform(inputs,
		referenceframe.NewPoseInFrame(s.doorGraspFrameName(), spatialmath.NewZeroPose()),
		referenceframe.World)
	if err != nil {
		return nil, fmt.Errorf("grasp frame %q to world: %w", s.doorGraspFrameName(), err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

func doorBasePose(fs *referenceframe.FrameSystem) (spatialmath.Pose, error) {
	return hingeBasePose(fs, frameFridgeDoor)
}

func hingeClosedOrigin(fs *referenceframe.FrameSystem, frameName string, atDeg float64) (spatialmath.Pose, error) {
	current, err := hingeBasePose(fs, frameName)
	if err != nil {
		return nil, err
	}
	return spatialmath.Compose(current,
		spatialmath.PoseInverse(spatialmath.NewPoseFromOrientation(
			&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: atDeg}))), nil
}

func hingeBasePose(fs *referenceframe.FrameSystem, frameName string) (spatialmath.Pose, error) {
	name := originFrameName(frameName)
	f := fs.Frame(name)
	if f == nil {
		return nil, fmt.Errorf("hinged origin frame %q not found", name)
	}
	return f.Transform([]referenceframe.Input{})
}

func (s *beanjaminCoffee) openDoor(ctx, cancelCtx context.Context) error {
	return s.sweepDoor(ctx, cancelCtx, "open_door", "Opening fridge", s.doorOpenAngleDegs())
}

func (s *beanjaminCoffee) closeDoor(ctx, cancelCtx context.Context) error {
	return s.sweepDoor(ctx, cancelCtx, "close_door", "Closing fridge", 0)
}

func (s *beanjaminCoffee) doorThetaFromArm(ctx context.Context, positions [][]referenceframe.Input, thetaOf []float64, fallbackDeg float64) float64 {
	actual, err := s.arm.CurrentInputs(ctx)
	if err != nil {
		s.logger.Warnf("could not read arm to locate the door after a failed sweep, assuming θ=%.0f: %v", fallbackDeg, err)
		return fallbackDeg
	}
	return nearestTheta(actual, positions, thetaOf, fallbackDeg)
}

func nearestTheta(actual []referenceframe.Input, positions [][]referenceframe.Input, thetaOf []float64, fallbackDeg float64) float64 {
	best, bestDist := fallbackDeg, math.Inf(1)
	for i, p := range positions {
		if d := referenceframe.InputsL2Distance(actual, p); d < bestDist {
			best, bestDist = thetaOf[i], d
		}
	}
	return best
}

func (s *beanjaminCoffee) sweepDoor(ctx, cancelCtx context.Context, action, stepLabel string, toDeg float64) error {
	if s.cfg.DoorApproachRelativePose == nil {
		return fmt.Errorf("%s requires door_approach_relative_pose", action)
	}
	return s.inChunk(action, func() error { return s.recordDoorSweep(ctx, cancelCtx, action, stepLabel, toDeg) })
}

func (s *beanjaminCoffee) recordDoorSweep(ctx, cancelCtx context.Context, action, stepLabel string, toDeg float64) error {
	logger := s.logger
	s.setStep(stepLabel)

	before := s.scene()
	fs := before.fs
	doorInputs := placement{inputs: before.inputs}.fullInputs(fs).ToLinearInputs()
	fromDeg := before.doorOpenDegs
	baseOriginPose, err := hingeClosedOrigin(fs, frameFridgeDoor, fromDeg)
	if err != nil {
		return err
	}

	ballBase, err := s.ballWorldPose(fs, doorInputs)
	if err != nil {
		return err
	}
	yawRatio := s.doorGraspYawRatio()
	approachRel := yawAboutWorldZ(relativePoseToSpatial(s.cfg.DoorApproachRelativePose), yawRatio*fromDeg)
	approachWorld := geom.PoseRelativeTo(ballBase.Point(), approachRel)
	graspOrient := approachRel.Orientation()
	graspWorld := spatialmath.NewPose(ballBase.Point(), graspOrient)
	collisions := s.filterFakeModeCollisions(doorOpenCollisions(s.doorGraspFrameName()))

	if err := s.moveToRawPose(ctx,
		&poseData{pose: approachWorld, refFrame: referenceframe.World, componentName: frameGripPoint},
		nil, nil, speedArmDefault); err != nil {
		return fmt.Errorf("approach handle: %w", err)
	}
	if s.gripper != nil {
		if err := s.openGripper(ctx); err != nil {
			return fmt.Errorf("open gripper for handle grab: %w", err)
		}
	}
	if err := s.moveToRawPose(ctx,
		&poseData{pose: graspWorld, refFrame: referenceframe.World, componentName: frameGripPoint},
		defaultApproachConstraint, collisions, speedSlow); err != nil {
		return fmt.Errorf("move to grasp (ball center): %w", err)
	}
	if s.gripper != nil {
		if err := s.grabAndVerifyHolding(ctx, "fridge handle"); err != nil {
			return fmt.Errorf("grab handle: %w", err)
		}
	}

	sweep := computeDoorSweep(fromDeg, toDeg, s.doorPivotDegreesPerStep())
	logger.Infof("%s: recording %.0f°→%.0f° in %d steps", action, fromDeg, toDeg, len(sweep)-1)
	thetas := sweep[1:]
	for i, theta := range thetas {
		swung, err := copyFrameSystem(fs)
		if err != nil {
			return err
		}
		if err := setHingeTheta(swung, frameFridgeDoor, baseOriginPose, theta); err != nil {
			return err
		}
		ballNow, err := s.ballWorldPose(swung, doorInputs)
		if err != nil {
			return err
		}
		goalPose := spatialmath.NewPose(ballNow.Point(),
			yawAboutWorldZ(spatialmath.NewPoseFromOrientation(graspOrient),
				yawRatio*(theta-fromDeg)).Orientation())
		goal := armplanning.NewPlanState(referenceframe.FrameSystemPoses{
			frameGripPoint: referenceframe.NewPoseInFrame(referenceframe.World, goalPose),
		}, nil)

		op := chunkOp{join: i < len(thetas)-1}
		if !op.join {
			op.recover = func(ctx context.Context, segments [][][]referenceframe.Input) *sceneState {
				return s.doorSweptTo(ctx, before, baseOriginPose, fromDeg, thetas, segments)
			}
		}
		if err := s.addMotion(ctx, cancelCtx, action, op, func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			return &motionRequest{
				name:  action,
				label: action,
				req: &armplanning.PlanRequest{
					FrameSystem: swung,
					Goals:       []*armplanning.PlanState{goal},
					StartState:  armplanning.NewPlanState(nil, start),
					Constraints: buildConstraints(doorSweepConstraint, collisions),
				},
				speed: speedSlow,
			}, nil
		}); err != nil {
			return fmt.Errorf("%s step θ=%.0f: %w", action, theta, err)
		}
	}
	if err := s.editScene(func(sc *sceneState) error {
		sc.doorOpenDegs = toDeg
		return setHingeTheta(sc.fs, frameFridgeDoor, baseOriginPose, toDeg)
	}); err != nil {
		return err
	}

	if s.gripper != nil {
		if err := s.openGripper(ctx); err != nil {
			return fmt.Errorf("release handle: %w", err)
		}
	}
	ballEnd, err := s.ballWorldPose(s.scene().fs, doorInputs)
	if err != nil {
		return err
	}
	retractWorld := geom.PoseRelativeTo(ballEnd.Point(), yawAboutWorldZ(approachRel, yawRatio*(toDeg-fromDeg)))
	if err := s.moveToRawPose(ctx,
		&poseData{pose: retractWorld, refFrame: referenceframe.World, componentName: frameGripPoint},
		defaultApproachConstraint, collisions, speedArmDefault); err != nil {
		return fmt.Errorf("retract: %w", err)
	}
	if s.gripper != nil {
		if err := s.closeGripper(ctx); err != nil {
			return fmt.Errorf("close gripper after releasing handle: %w", err)
		}
	}
	return nil
}

func (s *beanjaminCoffee) doorSweptTo(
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
	reached := s.doorThetaFromArm(ctx, positions, thetaOf, fromDeg)
	swept, err := before.clone()
	if err != nil {
		s.logger.Errorf("could not copy the scene to re-place the door at θ=%.0f after a failed sweep; run reset_world before moving again: %v", reached, err)
		return nil
	}
	swept.doorOpenDegs = reached
	if err := setHingeTheta(swept.fs, frameFridgeDoor, baseOriginPose, reached); err != nil {
		s.logger.Errorf("could not re-place the door model at θ=%.0f after a failed sweep; "+
			"run reset_world before moving again: %v", reached, err)
	}
	return swept
}

// doorSweepConstraint keeps each hop of the door sweep within 9mm/9° of the
// straight line between consecutive waypoints. Being under armplanning's
// 10mm/10° threshold is what matters: it stops the planner from falling back to
// cBiRTT between waypoints, whose free-form detours break the gripper's
// continuity with the handle it is holding — the door cannot follow, and the
// arm wrenches the handle or the hinge. The handle really travels an arc, so a
// hop's chord sags off it by r·(1−cos(step/2)): about 2mm for a 500mm handle
// radius at the default 10° step, comfortably inside the tolerance.
var doorSweepConstraint = &StepLinearConstraint{
	LineToleranceMm:          9,
	OrientationToleranceDegs: 9,
}

const defaultDoorOpenAngleDegs = 90

const defaultDoorPivotDegreesPerStep = 10

func (s *beanjaminCoffee) doorOpenAngleDegs() float64 {
	return orDefault(s.cfg.DoorOpenAngleDegs, defaultDoorOpenAngleDegs)
}

func (s *beanjaminCoffee) doorPivotDegreesPerStep() float64 {
	return orDefault(s.cfg.DoorPivotDegreesPerStep, defaultDoorPivotDegreesPerStep)
}

const defaultDoorGraspYawRatio = -1

func (s *beanjaminCoffee) doorGraspYawRatio() float64 {
	if s.cfg.DoorGraspYawRatio != nil {
		return *s.cfg.DoorGraspYawRatio
	}
	return defaultDoorGraspYawRatio
}

func (s *beanjaminCoffee) doorGraspFrameName() string {
	if s.cfg.DoorGraspFrameName != "" {
		return s.cfg.DoorGraspFrameName
	}
	return frameFridgeHandleBall
}
