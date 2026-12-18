package coffee

import (
	"context"
	"fmt"
)

const stagedMugFrameName = "staged-mug"

func (s *beanjaminCoffee) slideMugToWater(ctx, cancelCtx context.Context) error {
	step := Step{PoseName: waterStation.ready, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		Speed: speedSpillagePrevention, AllowedCollisions: s.scene().heldItemSurfaceCollisions(waterStation.surface)}
	if err := s.executeStep(ctx, cancelCtx, step); err != nil {
		return fmt.Errorf("slide_mug_to_water: %w", err)
	}
	return nil
}

// mugStation is a spot where the arm sets the mug down to fill it and grabs it
// again: approach and ready are claw poses at the same height, the jaws
// clear of the mug and closed on it; arrival is where a carried mug comes in
// from, a little above approach so the mug comes down onto the station rather
// than bumping into it; and surface is what the held mug may touch as it is set
// down there and lifted off.
type mugStation struct {
	name                     string
	arrival, approach, ready string
	surface                  []AllowedCollision
}

var (
	waterStation = mugStation{
		name:    "water",
		arrival: clawPoseMugWaterArrival, approach: clawPoseMugWaterApproach, ready: clawPoseMugReadyForWater,
		surface: heldItemMachineCollisions,
	}
	chocolateStation = mugStation{
		name:    "chocolate",
		arrival: clawPoseMugChocolateArrival, approach: clawPoseMugChocolateApproach, ready: clawPoseMugReadyForChocolate,
		surface: heldItemChocolateStationCollisions,
	}
)

func (s *beanjaminCoffee) setMugAt(ctx, cancelCtx context.Context, st mugStation) error {
	label := "set_mug_at_" + st.name
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := s.stageMugAsObstacle(ctx); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	exitStep := Step{PoseName: st.approach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint}
	if err := s.executeStep(ctx, cancelCtx, exitStep); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func (s *beanjaminCoffee) dispenseHotWater(ctx, cancelCtx context.Context, drink string) error {
	if err := s.pourHotWater(ctx, cancelCtx, s.hotWaterPourTime(drink)); err != nil {
		return fmt.Errorf("dispense_hot_water: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) regrabMugAt(ctx, cancelCtx context.Context, st mugStation) error {
	label := "regrab_mug_at_" + st.name
	approachStep := Step{PoseName: st.approach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	grabStep := Step{PoseName: st.ready, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause,
		Speed: speedSlow, AllowedCollisions: s.scene().stagedGrabCollisions(stagedMug)}
	if err := s.executeStep(ctx, cancelCtx, grabStep); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := s.grabAndVerifyHolding(ctx, "mug at "+st.name); err != nil {
		return fmt.Errorf("%s: grab gripper: %w", label, err)
	}
	if err := s.regrabStagedMug(ctx); err != nil {
		s.activeOrderLogger().Warnf("%s: reattach mug geometry failed, continuing untracked: %v", label, err)
	}
	retreatStep := Step{PoseName: st.approach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		Speed: speedSpillagePrevention, AllowedCollisions: s.scene().heldItemSurfaceCollisions(st.surface)}
	if err := s.executeStep(ctx, cancelCtx, retreatStep); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func (s *beanjaminCoffee) carryMugTo(ctx, cancelCtx context.Context, st mugStation) error {
	label := "carry_mug_to_" + st.name
	if err := s.executeStep(ctx, cancelCtx, Step{PoseName: st.arrival, PoseSwitch: s.clawsSw}); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	readyStep := Step{PoseName: st.ready, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause,
		AllowedCollisions: s.scene().heldItemSurfaceCollisions(st.surface)}
	if err := s.executeStep(ctx, cancelCtx, readyStep); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return s.setMugAt(ctx, cancelCtx, st)
}

func (s *beanjaminCoffee) placeMugAt(ctx, cancelCtx context.Context, st mugStation) error {
	if err := s.pickMugFromRack(ctx, cancelCtx); err != nil {
		return err
	}
	return s.carryMugTo(ctx, cancelCtx, st)
}

func (s *beanjaminCoffee) stageMugAsObstacle(ctx context.Context) error {
	return s.stageAsObstacle(ctx, stagedMug)
}

func (s *beanjaminCoffee) regrabStagedMug(ctx context.Context) error {
	return s.regrabStaged(ctx, stagedMug)
}
