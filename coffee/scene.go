package coffee

import (
	"fmt"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

type sceneState struct {
	fs     *referenceframe.FrameSystem
	inputs referenceframe.FrameSystemInputs

	heldCupGeom      []spatialmath.Geometry
	heldGlassGeom    []spatialmath.Geometry
	heldMugGeom      []spatialmath.Geometry
	heldMilkGeom     []spatialmath.Geometry
	heldSpiceGeom    []spatialmath.Geometry
	heldItemAttached bool

	heldMilk string

	heldSpice string

	filterFrameLocked bool
	// clawsClamped: the claws are closed on the portafilter handle while the
	// portafilter is locked in the group head (set by lock_portafilter and
	// grab_filter, cleared by release_filter and unlock_portafilter). While
	// it holds, claimArm refuses every arm move but those two.
	clawsClamped bool

	stagedGlassPlaced bool
	stagedMugPlaced   bool

	doorOpenDegs float64

	hotWaterOpenDegs float64

	// iceFlapOpen is set while the claws hold the ice maker's flap pulled
	// open (ice pouring); only proceed and reset_world clear it.
	iceFlapOpen bool
}

func (sc *sceneState) clone() (*sceneState, error) {
	fs, err := copyFrameSystem(sc.fs)
	if err != nil {
		return nil, err
	}
	next := *sc
	next.fs = fs
	return &next, nil
}

func (sc *sceneState) withInputs(inputs referenceframe.FrameSystemInputs) *sceneState {
	next := *sc
	next.inputs = inputs
	return &next
}

func (sc *sceneState) withArm(arm string, joints []referenceframe.Input) *sceneState {
	inputs := referenceframe.NewZeroInputs(sc.fs)
	for name, in := range sc.inputs {
		inputs[name] = in
	}
	inputs[arm] = joints
	return sc.withInputs(inputs)
}

func (sc *sceneState) armInputs(arm string) []referenceframe.Input {
	if sc.inputs == nil {
		return nil
	}
	return sc.inputs[arm]
}

func copyFrameSystem(fs *referenceframe.FrameSystem) (*referenceframe.FrameSystem, error) {
	out := referenceframe.NewEmptyFrameSystem(fs.Name())
	if err := out.MergeFrameSystem(fs, out.World()); err != nil {
		return nil, fmt.Errorf("copy frame system: %w", err)
	}
	return out, nil
}

func (s *beanjaminCoffee) setClawsClamped(clamped bool) error {
	return s.editScene(func(sc *sceneState) error {
		sc.clawsClamped = clamped
		return nil
	})
}

func (s *beanjaminCoffee) scene() *sceneState {
	if s.run != nil {
		return s.run.planned
	}
	return s.settledScene
}

func (s *beanjaminCoffee) editScene(edit func(sc *sceneState) error) error {
	next, err := s.scene().clone()
	if err != nil {
		return err
	}
	if err := edit(next); err != nil {
		return err
	}
	s.publishScene(next)
	return nil
}

func (s *beanjaminCoffee) publishScene(next *sceneState) {
	r := s.run
	if r == nil {
		s.settledScene = next
		return
	}
	if c := r.chunk; c != nil && len(c.ops) > 0 {
		c.add(&chunkOp{act: move{name: "scene"}, scene: next}, r.planned)
		r.planned = next
		return
	}
	r.planned = next
	if r.moves != nil {
		r.moves <- move{name: "scene", scene: next}
		return
	}
	r.executed.Store(next)
}
