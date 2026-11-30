package coffee

import (
	"context"
	"fmt"
)

const stagedMugFrameName = "staged-mug"

func (s *beanjaminCoffee) slideMugToWater(ctx, cancelCtx context.Context) error {
	step := Step{PoseName: clawPoseMugReadyForWater, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		MoveOptions: s.spillagePreventionMoveOptions(), AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemMachineCollisions)}
	if err := s.executeStep(ctx, cancelCtx, step); err != nil {
		return fmt.Errorf("slide_mug_to_water: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) setMugAtWater(ctx, cancelCtx context.Context) error {
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("set_mug_at_water: %w", err)
	}
	if err := s.stageMugAsObstacle(ctx); err != nil {
		return fmt.Errorf("set_mug_at_water: %w", err)
	}
	exitStep := Step{PoseName: clawPoseMugWaterApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint}
	if err := s.executeStep(ctx, cancelCtx, exitStep); err != nil {
		return fmt.Errorf("set_mug_at_water: %w", err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("set_mug_at_water: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) dispenseHotWater(ctx, cancelCtx context.Context, drink string) error {
	if err := s.pourHotWater(ctx, cancelCtx, s.hotWaterPourTime(drink)); err != nil {
		return fmt.Errorf("dispense_hot_water: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) regrabMugAtWater(ctx, cancelCtx context.Context) error {
	approachStep := Step{PoseName: clawPoseMugWaterApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("regrab_mug_at_water: %w", err)
	}
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("regrab_mug_at_water: %w", err)
	}
	grabStep := Step{PoseName: clawPoseMugReadyForWater, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause,
		MoveOptions: s.slowMoveOptions(), AllowedCollisions: s.scene().stagedGrabCollisions(stagedMug)}
	if err := s.executeStep(ctx, cancelCtx, grabStep); err != nil {
		return fmt.Errorf("regrab_mug_at_water: %w", err)
	}
	if err := s.grabAndVerifyHolding(ctx, "mug at water"); err != nil {
		return fmt.Errorf("regrab_mug_at_water: grab gripper: %w", err)
	}
	if err := s.regrabStagedMug(ctx); err != nil {
		s.activeOrderLogger().Warnf("regrab_mug_at_water: reattach mug geometry failed, continuing untracked: %v", err)
	}
	retreatStep := Step{PoseName: clawPoseMugWaterApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		MoveOptions: s.spillagePreventionMoveOptions(), AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemMachineCollisions)}
	if err := s.executeStep(ctx, cancelCtx, retreatStep); err != nil {
		return fmt.Errorf("regrab_mug_at_water: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) placeMugAtWater(ctx, cancelCtx context.Context) error {
	if err := s.pickMugDynamic(ctx, cancelCtx); err != nil {
		return err
	}
	approachStep := Step{PoseName: clawPoseMugWaterApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("place_mug_at_water: %w", err)
	}
	readyStep := Step{PoseName: clawPoseMugReadyForWater, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause,
		AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemMachineCollisions)}
	if err := s.executeStep(ctx, cancelCtx, readyStep); err != nil {
		return fmt.Errorf("place_mug_at_water: %w", err)
	}
	return s.setMugAtWater(ctx, cancelCtx)
}

func (s *beanjaminCoffee) stageMugAsObstacle(ctx context.Context) error {
	return s.stageAsObstacle(ctx, stagedMug)
}

func (s *beanjaminCoffee) regrabStagedMug(ctx context.Context) error {
	return s.regrabStaged(ctx, stagedMug)
}
