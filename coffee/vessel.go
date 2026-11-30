package coffee

import (
	"context"
	"fmt"
)

type vessel struct {
	label            string
	pick             func(ctx, cancelCtx context.Context) error
	underApproach    string
	readyForCoffee   string
	attachConfigured func(ctx context.Context) error
	dimsField        string
}

func (s *beanjaminCoffee) cupVessel() vessel {
	return vessel{
		label:            pickupLabelCup,
		pick:             s.pickCupDynamic,
		underApproach:    clawPoseCupUnderMachineApproach,
		readyForCoffee:   clawPoseCupReadyForCoffee,
		attachConfigured: s.attachConfiguredCupGeometry,
		dimsField:        "cup_dimensions",
	}
}

func (s *beanjaminCoffee) mugVessel() vessel {
	return vessel{
		label:            pickupLabelMug,
		pick:             s.pickMugDynamic,
		underApproach:    clawPoseMugUnderMachineApproach,
		readyForCoffee:   clawPoseMugReadyForCoffee,
		attachConfigured: s.attachConfiguredMugGeometry,
		dimsField:        "mug_dimensions",
	}
}

func (s *beanjaminCoffee) approachBrewedVessel(ctx, cancelCtx context.Context, v vessel) error {
	name := "approach_brewed_" + v.label
	approachStep := Step{PoseName: v.underApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *beanjaminCoffee) graspBrewedInPlace(ctx, cancelCtx context.Context, v vessel) error {
	name := "grasp_brewed_" + v.label
	grabStep := Step{PoseName: v.readyForCoffee, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause,
		MoveOptions: s.slowMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, grabStep); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := s.grabAndVerifyHolding(ctx, "brewed "+v.label); err != nil {
		return fmt.Errorf("%s: grab gripper: %w", name, err)
	}
	if err := s.reattachGeometry(v.label); err != nil {
		s.activeOrderLogger().Warnf("%s: reattach %s geometry failed, continuing untracked: %v", name, v.label, err)
	}
	if !s.scene().heldItemAttached {
		if err := v.attachConfigured(ctx); err != nil {
			s.activeOrderLogger().Warnf("%s: model %s from %s failed, continuing untracked: %v", name, v.label, v.dimsField, err)
		}
	}
	return nil
}

func (s *beanjaminCoffee) retreatBrewedVessel(ctx, cancelCtx context.Context, v vessel) error {
	retreatStep := Step{PoseName: v.underApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemMachineCollisions),
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, retreatStep); err != nil {
		return fmt.Errorf("grasp_brewed_%s: %w", v.label, err)
	}
	return nil
}

func (s *beanjaminCoffee) grabBrewedMugFromMachine(ctx, cancelCtx context.Context) error {
	v := s.mugVessel()
	if err := s.approachBrewedVessel(ctx, cancelCtx, v); err != nil {
		return err
	}
	if err := s.graspBrewedInPlace(ctx, cancelCtx, v); err != nil {
		return err
	}
	return s.retreatBrewedVessel(ctx, cancelCtx, v)
}
