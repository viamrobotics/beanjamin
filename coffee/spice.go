package coffee

import (
	"context"
	"fmt"
)

const spiceAreaShieldFrameName = "spice-rack"

const defaultSpicePourCount = 3

func (s *beanjaminCoffee) spicePourCount() int {
	return orDefault(s.cfg.SpicePourCount, defaultSpicePourCount)
}

func (s *beanjaminCoffee) requireSpice(action string) error {
	if len(s.cfg.SpiceOptions) == 0 {
		return fmt.Errorf("%s: no spice is configured on this machine (set spice_options)", action)
	}
	return nil
}

func (s *beanjaminCoffee) firstSpice() string {
	if len(s.cfg.SpiceOptions) == 0 {
		return ""
	}
	return s.cfg.SpiceOptions[0].Name
}

func (s *beanjaminCoffee) spiceSpot(spice string) (string, error) {
	for _, sp := range s.cfg.SpiceOptions {
		if sp.Name == spice {
			return sp.Spot, nil
		}
	}
	return "", fmt.Errorf("unknown spice %q", spice)
}

func (s *beanjaminCoffee) addSpice(ctx, cancelCtx context.Context, spice string) error {
	if err := s.requireSpice("add_spice"); err != nil {
		return err
	}
	s.setStep(stepAddingSpice)
	if err := s.inChunk("fetch, shake and return spice", func() error {
		if err := s.fetchSpiceShaker(ctx, cancelCtx, spice); err != nil {
			return err
		}
		if err := s.shakeSpice(ctx, cancelCtx); err != nil {
			return err
		}
		return s.returnSpiceShaker(ctx, cancelCtx)
	}); err != nil {
		if s.scene().heldSpice != "" {
			return fmt.Errorf("add_spice: %w (%s)", err, s.spicePutBackHint(spice))
		}
		return fmt.Errorf("add_spice: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) rackLinearStep(pose string, moveOpts *StepMoveOptions) Step {
	return Step{PoseName: pose, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		Pause: shortPause, AllowedCollisions: s.areaShieldCollisions(spiceAreaShieldFrameName),
		MoveOptions: moveOpts}
}

func (s *beanjaminCoffee) setHeldSpice(spice string) {
	if err := s.editScene(func(sc *sceneState) error {
		sc.heldSpice = spice
		return nil
	}); err != nil {
		s.activeOrderLogger().Errorf("record the spice off the rack as %q: %v", spice, err)
	}
}

func (s *beanjaminCoffee) spicePutBackHint(spice string) string {
	spot, err := s.spiceSpot(spice)
	if err != nil {
		return "if the gripper is holding a spice shaker, take it out and stand it back on its own spot on the rack"
	}
	return fmt.Sprintf("if the gripper is holding the %s shaker, take it out and stand it back on its %s spot on the rack, where the arm reaches for it next time", spice, spot)
}

func (s *beanjaminCoffee) attachSpiceShakerGeometry(ctx context.Context) error {
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	dims := s.cfg.SpiceShakerDimensions
	var baseBelowGripMm float64
	if err := s.editScene(func(sc *sceneState) error {
		var err error
		baseBelowGripMm, err = sc.attachSeatedContainer(at, pickupLabelSpice, "spice shaker", "spice_shaker_dimensions", dims)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("attached the held spice shaker (%.0f×%.0f mm) on the surface beneath it: base %.1fmm below the grip point",
		dims.DiameterMm, dims.HeightMm, baseBelowGripMm)
	return nil
}

func (s *beanjaminCoffee) fetchSpiceShaker(ctx, cancelCtx context.Context, spice string) error {
	if err := s.requireSpice("fetch_spice"); err != nil {
		return err
	}
	if s.gripper == nil {
		return fmt.Errorf("fetch_spice: no gripper configured")
	}
	if s.scene().heldSpice != "" {
		return fmt.Errorf("fetch_spice: the %s shaker is already off the rack — run return_spice first", s.scene().heldSpice)
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	spot, err := s.spiceSpot(spice)
	if err != nil {
		return fmt.Errorf("fetch_spice: %w", err)
	}
	approachStep := Step{PoseName: spiceApproachPose(spot), PoseSwitch: s.clawsSw, Pause: shortPause}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("fetch_spice: %w", err)
	}
	if err := s.openAndVerifyOpen(ctx); err != nil {
		return fmt.Errorf("fetch_spice: open gripper: %w", err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.rackLinearStep(spiceGrabPose(spot), nil)); err != nil {
		return fmt.Errorf("fetch_spice: %w", err)
	}
	if err := s.grabAndVerifyHolding(ctx, spice+" shaker"); err != nil {
		return fmt.Errorf("fetch_spice: grab the %s shaker: %w", spice, err)
	}
	s.setHeldSpice(spice)
	if err := s.attachSpiceShakerGeometry(ctx); err != nil {
		return fmt.Errorf("fetch_spice: model the %s shaker: %w", spice, err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.rackLinearStep(spiceApproachPose(spot), s.slowMoveOptions())); err != nil {
		return fmt.Errorf("fetch_spice: retreat with the %s shaker: %w", spice, err)
	}
	s.activeOrderLogger().Infof("fetch_spice: %s shaker in hand", spice)
	return nil
}

func (s *beanjaminCoffee) shakeSpice(ctx, cancelCtx context.Context) error {
	if err := s.requireSpice("shake_spice"); err != nil {
		return err
	}
	approachStep := Step{PoseName: clawPoseSpiceShakeApproach, PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		MoveOptions: s.slowMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("shake_spice: %w", err)
	}
	tiltStep := Step{PoseName: clawPoseSpiceShake, PoseSwitch: s.clawsSw, PivotFromPose: clawPoseSpiceShakeApproach, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, MoveOptions: s.pourMoveOptions()}
	uprightStep := Step{PoseName: clawPoseSpiceShakeApproach, PoseSwitch: s.clawsSw, PivotFromPose: clawPoseSpiceShake, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, Pause: shortPause, MoveOptions: s.slowMoveOptions()}
	for i := range s.spicePourCount() {
		for _, st := range []Step{tiltStep, uprightStep} {
			if err := s.executeStep(ctx, cancelCtx, st); err != nil {
				return fmt.Errorf("shake_spice: pour %d: %w", i+1, err)
			}
		}
	}
	if spice := s.scene().heldSpice; spice != "" {
		s.countUsage(ctx, spice+" dashes", spiceDashCounter(spice), 1)
	}
	return nil
}

func (s *beanjaminCoffee) returnSpiceShaker(ctx, cancelCtx context.Context) error {
	if err := s.requireSpice("return_spice"); err != nil {
		return err
	}
	if s.gripper == nil {
		return fmt.Errorf("return_spice: no gripper configured")
	}
	spice := s.scene().heldSpice
	if spice == "" {
		return fmt.Errorf("return_spice: no spice shaker is off the rack — run fetch_spice first")
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	spot, err := s.spiceSpot(spice)
	if err != nil {
		return fmt.Errorf("return_spice: %w", err)
	}
	s.activeOrderLogger().Infof("return_spice: putting the %s shaker back at the %s spot", spice, spot)

	approachStep := Step{PoseName: spiceApproachPose(spot), PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		MoveOptions: s.slowMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("return_spice: approach the rack: %w", err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.rackLinearStep(spiceGrabPose(spot), s.slowMoveOptions())); err != nil {
		return fmt.Errorf("return_spice: set the shaker on the rack: %w", err)
	}
	if err := s.openAndVerifyOpen(ctx); err != nil {
		return fmt.Errorf("return_spice: release the shaker: %w", err)
	}
	s.detachHeldGeometry()
	s.setHeldSpice("")

	if err := s.executeStep(ctx, cancelCtx, s.rackLinearStep(spiceApproachPose(spot), nil)); err != nil {
		return fmt.Errorf("return_spice: retreat after releasing the shaker: %w", err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("return_spice: %w", err)
	}
	return nil
}
