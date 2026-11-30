package coffee

import (
	"context"
	"errors"
	"fmt"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

type placement struct {
	inputs referenceframe.FrameSystemInputs

	arm       string
	goalFrame string
	goal      *referenceframe.PoseInFrame
}

var errUnplaceable = errors.New("the recorded motions do not say where the arm will be")

func (s *beanjaminCoffee) expectedPlacement(ctx context.Context) (placement, error) {
	if r := s.run; r != nil && r.chunk.hasMotions() {
		if at, ok := s.goalPlacement(r.chunk.armlessStart(s.cfg.ArmName)); ok {
			return at, nil
		}
	}
	inputs, err := s.expectedInputs(ctx)
	if err != nil {
		return placement{}, err
	}
	return placement{inputs: inputs}, nil
}

func (s *beanjaminCoffee) goalPlacement(inputs referenceframe.FrameSystemInputs) (placement, bool) {
	if s.run == nil {
		return placement{}, false
	}
	frame, goal := s.run.chunk.lastGoal()
	if goal == nil {
		return placement{}, false
	}
	fs, arm := s.scene().fs, s.cfg.ArmName
	if !onArm(fs, arm, frame) || onArm(fs, arm, goal.Parent()) {
		return placement{}, false
	}
	return placement{inputs: inputs, arm: arm, goalFrame: frame, goal: goal}, true
}

func (p placement) fullInputs(fs *referenceframe.FrameSystem) referenceframe.FrameSystemInputs {
	inputs := referenceframe.NewZeroInputs(fs)
	for name, in := range p.inputs {
		inputs[name] = in
	}
	return inputs
}

func (p placement) transform(
	fs *referenceframe.FrameSystem, tf referenceframe.Transformable, dst string,
) (referenceframe.Transformable, error) {
	if p.goal == nil {
		return fs.Transform(p.inputs.ToLinearInputs(), tf, dst)
	}
	in := p.fullInputs(fs).ToLinearInputs()
	srcOnArm, dstOnArm := onArm(fs, p.arm, tf.Parent()), onArm(fs, p.arm, dst)
	if srcOnArm == dstOnArm {
		return fs.Transform(in, tf, dst)
	}
	goalTF, err := fs.Transform(in, p.goal, referenceframe.World)
	if err != nil {
		return nil, fmt.Errorf("locate the goal for %q: %w", p.goalFrame, err)
	}
	goalWorld := goalTF.(*referenceframe.PoseInFrame).Pose()

	if srcOnArm {
		rel, err := fs.Transform(in, tf, p.goalFrame)
		if err != nil {
			return nil, err
		}
		return fs.Transform(in, inFrame(moved(rel, goalWorld), referenceframe.World), dst)
	}
	// Geometries can't be handed to fs.Transform from a frame on the arm: it
	// would skip that frame's own transform. Move them into dst by hand.
	world, err := fs.Transform(in, tf, referenceframe.World)
	if err != nil {
		return nil, err
	}
	dstRel, err := fs.Transform(in, referenceframe.NewPoseInFrame(dst, spatialmath.NewZeroPose()), p.goalFrame)
	if err != nil {
		return nil, err
	}
	dstWorld := spatialmath.Compose(goalWorld, dstRel.(*referenceframe.PoseInFrame).Pose())
	return inFrame(moved(world, spatialmath.PoseInverse(dstWorld)), dst), nil
}

func inFrame(tf referenceframe.Transformable, frame string) referenceframe.Transformable {
	switch t := tf.(type) {
	case *referenceframe.PoseInFrame:
		return referenceframe.NewPoseInFrame(frame, t.Pose())
	case *referenceframe.GeometriesInFrame:
		return referenceframe.NewGeometriesInFrame(frame, t.Geometries())
	}
	return tf
}

func (p placement) worldPose(fs *referenceframe.FrameSystem, frame string) (spatialmath.Pose, error) {
	tf, err := p.transform(fs, referenceframe.NewPoseInFrame(frame, spatialmath.NewZeroPose()), referenceframe.World)
	if err != nil {
		return nil, err
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

func moved(tf referenceframe.Transformable, by spatialmath.Pose) referenceframe.Transformable {
	switch t := tf.(type) {
	case *referenceframe.PoseInFrame:
		return referenceframe.NewPoseInFrame(t.Parent(), spatialmath.Compose(by, t.Pose()))
	case *referenceframe.GeometriesInFrame:
		geos := make([]spatialmath.Geometry, 0, len(t.Geometries()))
		for _, g := range t.Geometries() {
			geos = append(geos, g.Transform(by))
		}
		return referenceframe.NewGeometriesInFrame(t.Parent(), geos)
	}
	return tf
}

func onArm(fs *referenceframe.FrameSystem, arm, frame string) bool {
	f := fs.Frame(frame)
	for f != nil {
		if f.Name() == arm {
			return true
		}
		parent, err := fs.Parent(f)
		if err != nil {
			return false
		}
		f = parent
	}
	return false
}
