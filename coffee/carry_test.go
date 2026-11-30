package coffee

import (
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func gripperFS(t *testing.T, gripperPose spatialmath.Pose) *referenceframe.FrameSystem {
	t.Helper()
	return gripperFSWithHeldItem(t, gripperPose, spatialmath.NewZeroPose())
}

func gripperFSWithHeldItem(t *testing.T, gripperPose, heldItemPose spatialmath.Pose) *referenceframe.FrameSystem {
	t.Helper()
	fs := referenceframe.NewEmptyFrameSystem("test")
	add := func(name string, pose spatialmath.Pose, parent referenceframe.Frame) referenceframe.Frame {
		f, err := referenceframe.NewStaticFrame(name, pose)
		if err != nil {
			t.Fatalf("new %s frame: %v", name, err)
		}
		if err := fs.AddFrame(f, parent); err != nil {
			t.Fatalf("add %s frame: %v", name, err)
		}
		return f
	}
	gripper := add("gripper", gripperPose, fs.World())
	add(gripPoint, spatialmath.NewPoseFromPoint(r3.Vector{Z: 115}), gripper)
	claws := add(componentClaws, spatialmath.NewPoseFromPoint(r3.Vector{Z: 90}), gripper)
	add(heldItemFrameName, heldItemPose, claws)
	return fs
}

func TestCarryGoalForMoveFrame_ShiftsByHeldItemOffset(t *testing.T) {
	gripperPose := spatialmath.NewPose(
		r3.Vector{X: 100, Y: -300, Z: 240},
		&spatialmath.OrientationVectorDegrees{OX: 1, Theta: -180},
	)
	fs := gripperFS(t, gripperPose)

	authored := spatialmath.NewPose(
		r3.Vector{X: 160, Y: -300, Z: 240},
		&spatialmath.OrientationVectorDegrees{OX: 1, Theta: -180},
	)
	dest := &poseData{pose: authored, refFrame: referenceframe.World, componentName: gripPoint}

	goal, err := carryGoalForMoveFrame(fs, referenceframe.NewZeroInputs(fs), dest, heldItemFrameName)
	if err != nil {
		t.Fatalf("carryGoalForMoveFrame: %v", err)
	}

	want := r3.Vector{X: 135, Y: -300, Z: 240}
	if got := goal.Point(); got.Sub(want).Norm() > 1e-6 {
		t.Errorf("goal = %v, want %v", got, want)
	}
}

func TestCarryGoalForMoveFrame_NoShiftWhenFrameMatches(t *testing.T) {
	fs := gripperFS(t, spatialmath.NewZeroPose())

	authored := spatialmath.NewPose(
		r3.Vector{X: 160, Y: -300, Z: 240},
		&spatialmath.OrientationVectorDegrees{OX: 1, Theta: -180},
	)
	dest := &poseData{pose: authored, refFrame: referenceframe.World, componentName: gripPoint}

	goal, err := carryGoalForMoveFrame(fs, referenceframe.NewZeroInputs(fs), dest, gripPoint)
	if err != nil {
		t.Fatalf("carryGoalForMoveFrame: %v", err)
	}
	if !spatialmath.PoseAlmostEqual(goal, authored) {
		t.Errorf("goal = %v, want the authored pose %v", goal, authored)
	}
}

func TestCarryGoalForMoveFrame_UndoesHeldItemRotation(t *testing.T) {
	heldItemPose := spatialmath.NewPoseFromOrientation(
		&spatialmath.OrientationVectorDegrees{OX: 1, Theta: 25},
	)
	gripperPose := spatialmath.NewPose(
		r3.Vector{X: 100, Y: -300, Z: 240},
		&spatialmath.OrientationVectorDegrees{OY: 1, Theta: -180},
	)
	fs := gripperFSWithHeldItem(t, gripperPose, heldItemPose)
	inputs := referenceframe.NewZeroInputs(fs).ToLinearInputs()

	authored := spatialmath.NewPose(
		r3.Vector{X: 160, Y: -120, Z: 240},
		&spatialmath.OrientationVectorDegrees{OY: 1, Theta: -180},
	)
	dest := &poseData{pose: authored, refFrame: referenceframe.World, componentName: gripPoint}

	goal, err := carryGoalForMoveFrame(fs, referenceframe.NewZeroInputs(fs), dest, heldItemFrameName)
	if err != nil {
		t.Fatalf("carryGoalForMoveFrame: %v", err)
	}

	heldInGripper, err := fs.Transform(inputs,
		referenceframe.NewPoseInFrame(heldItemFrameName, spatialmath.NewZeroPose()), "gripper")
	if err != nil {
		t.Fatalf("transform held-item into gripper: %v", err)
	}
	moved := gripperFSWithHeldItem(t,
		spatialmath.Compose(goal, spatialmath.PoseInverse(heldInGripper.(*referenceframe.PoseInFrame).Pose())),
		heldItemPose)

	gp, err := moved.Transform(referenceframe.NewZeroInputs(moved).ToLinearInputs(),
		referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewZeroPose()), referenceframe.World)
	if err != nil {
		t.Fatalf("transform grip-point to world: %v", err)
	}
	if got := gp.(*referenceframe.PoseInFrame).Pose(); !spatialmath.PoseAlmostEqual(got, authored) {
		t.Errorf("grip-point landed at %v, want the authored pose %v", got, authored)
	}
}

func TestWithNoSpillOrientationConstraint(t *testing.T) {
	got := withNoSpillOrientationConstraint(buildConstraints(nil, nil))
	if got == nil {
		t.Fatalf("expected constraints to be allocated when buildConstraints returns nil")
	}
	if len(got.OrientationConstraint) != 1 {
		t.Fatalf("got %d orientation constraints, want 1", len(got.OrientationConstraint))
	}
	if deg := got.OrientationConstraint[0].OrientationToleranceDegs; deg != noSpillOrientationToleranceDegs {
		t.Errorf("tolerance = %g, want %g", deg, noSpillOrientationToleranceDegs)
	}
	if !got.OrientationConstraint[0].IgnoreTheta {
		t.Errorf("IgnoreTheta = false, want true: spin about the container's axis must not be bounded")
	}

	acs := []AllowedCollision{{Frame1: heldItemFrameName, Frame2: componentClaws}}
	got = withNoSpillOrientationConstraint(buildConstraints(nil, acs))
	if len(got.OrientationConstraint) != 1 {
		t.Fatalf("got %d orientation constraints, want 1", len(got.OrientationConstraint))
	}
	if len(got.CollisionSpecification) != 1 || len(got.CollisionSpecification[0].Allows) != 1 {
		t.Errorf("allowed collisions were dropped: %+v", got.CollisionSpecification)
	}
}

func TestWithPathOrientationConstraint(t *testing.T) {
	if got := withPathOrientationConstraint(buildConstraints(nil, nil), 0); got != nil {
		t.Errorf("unset tolerance produced constraints %+v, want nil", got)
	}

	got := withPathOrientationConstraint(buildConstraints(defaultApproachConstraint, nil), 10)
	if len(got.OrientationConstraint) != 1 {
		t.Fatalf("got %d orientation constraints, want 1", len(got.OrientationConstraint))
	}
	if oc := got.OrientationConstraint[0]; oc.OrientationToleranceDegs != 10 || oc.IgnoreTheta {
		t.Errorf("orientation constraint = %+v, want 10° on every axis", oc)
	}
	if len(got.LinearConstraint) != 1 {
		t.Errorf("linear constraint was dropped: %+v", got.LinearConstraint)
	}
}
