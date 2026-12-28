package coffee

import (
	"context"

	"beanjamin/coffee/order"
	"beanjamin/coffee/speech"
)

type phaseRunner func(step, spanName, detail string, fn func(ctx, cancelCtx context.Context) error) error

func (s *beanjaminCoffee) actionPhase(ctx, cancelCtx context.Context) phaseRunner {
	return func(step, _, detail string, fn func(ctx, cancelCtx context.Context) error) error {
		s.setStep(step)
		s.logger.Info(drinkPhases.progress(step, detail))
		return fn(ctx, cancelCtx)
	}
}

func (s *beanjaminCoffee) prepareHotWater(ctx, cancelCtx context.Context, o order.Order, runPhase phaseRunner) error {
	drink := o.Drink
	logger := s.activeOrderLogger()

	if err := s.inChunk("prepare portafilter", func() error {
		if err := runPhase(stepLockingPortafilter, "locking_portafilter", "locking empty portafilter", s.lockPortaFilter); err != nil {
			return err
		}
		return runPhase(stepReleasingFilter, "releasing_filter", "releasing filter", s.releaseFilter)
	}); err != nil {
		return err
	}

	firstStation := waterStation
	if drink == order.HotChocolate {
		firstStation = chocolateStation
	}
	placeMug := func(ctx, cancelCtx context.Context) error { return s.placeMugAt(ctx, cancelCtx, firstStation) }
	if err := runPhase(stepPlacingMug, "placing_mug_at_"+firstStation.name, "placing mug at the "+firstStation.name+" station", placeMug); err != nil {
		return err
	}
	mugLabel, mugKey := cupCounter(drink)
	s.countUsage(mugLabel, mugKey, 1)

	if drink == order.HotChocolate {
		if err := runPhase(stepAddingChocolate, "adding_chocolate", "adding chocolate", s.chocolateIntoMug); err != nil {
			return err
		}
	}

	addHotWater := func(ctx, cancelCtx context.Context) error { return s.dispenseHotWater(ctx, cancelCtx, drink) }
	if err := runPhase(stepAddingHotWater, "adding_hot_water", "adding hot water", addHotWater); err != nil {
		return err
	}
	s.countUsage("water", "water_used", waterDelta(drink))

	servedSlot := -1
	serve := func(ctx, cancelCtx context.Context) (err error) {
		servedSlot, err = s.grabAndShelve(ctx, cancelCtx, s.regrabAtWater)
		return err
	}
	if err := runPhase(stepServing, "serving", "serving mug", serve); err != nil {
		return err
	}
	s.handOffCall(func(ctx context.Context) {
		s.slotDisplays.show(servedSlot, o.DisplayName(), o.Label())
		if err := s.speaker.SayAlways(ctx, speech.DrinkReady(o.Label(), o.DisplayName(), o.BatchIndex, o.BatchSize)); err != nil {
			logger.Warnf("failed to say drink-ready: %v", err)
		}
	})

	if err := s.inChunk("retrieve portafilter", func() error {
		if err := runPhase(stepGrabbingFilter, "grabbing_filter", "grabbing filter", s.grabFilter); err != nil {
			return err
		}
		if err := runPhase(stepUnlockingPortafilter, "unlocking_portafilter", "unlocking portafilter", s.unlockPortaFilter); err != nil {
			return err
		}
		moveHome := func(ctx, cancelCtx context.Context) error {
			return s.executeStep(ctx, cancelCtx, Step{PoseName: filterPoseHome, PoseSwitch: s.filterSw})
		}
		return runPhase(stepFinishingUp, "moving_home", "moving to home pose", moveHome)
	}); err != nil {
		return err
	}

	logger.Infof("%s preparation complete", drink)
	return nil
}

func (s *beanjaminCoffee) regrabAtWater(ctx, cancelCtx context.Context) error {
	return s.regrabMugAt(ctx, cancelCtx, waterStation)
}

func (s *beanjaminCoffee) serveAmericano(ctx, cancelCtx context.Context, approached bool, placeDrink servePlacement, runPhase phaseRunner) (int, error) {
	if err := s.inChunk(chunkAmericanoTopUp, func() error {
		return s.topUpAmericano(ctx, cancelCtx, approached, runPhase)
	}); err != nil {
		return -1, err
	}
	s.setStep(stepServing)
	return placeDrink(ctx, cancelCtx, nil)
}

const chunkAmericanoTopUp = "top up americano"

func (s *beanjaminCoffee) topUpAmericano(ctx, cancelCtx context.Context, approached bool, runPhase phaseRunner) error {
	mug := s.mugVessel()
	if !approached {
		if err := s.approachBrewedVessel(ctx, cancelCtx, mug); err != nil {
			return err
		}
	}
	if err := s.graspBrewedInPlace(ctx, cancelCtx, mug); err != nil {
		return err
	}
	if err := s.slideMugToWater(ctx, cancelCtx); err != nil {
		return err
	}
	if err := s.setMugAt(ctx, cancelCtx, waterStation); err != nil {
		return err
	}
	addHotWater := func(ctx, cancelCtx context.Context) error { return s.dispenseHotWater(ctx, cancelCtx, "americano") }
	if err := runPhase(stepAddingHotWater, "adding_hot_water", "adding hot water", addHotWater); err != nil {
		return err
	}
	return s.regrabMugAt(ctx, cancelCtx, waterStation)
}

func (s *beanjaminCoffee) serveHotWater(ctx, cancelCtx context.Context) (int, error) {
	if err := s.placeMugAt(ctx, cancelCtx, waterStation); err != nil {
		return -1, err
	}
	if err := s.dispenseHotWater(ctx, cancelCtx, "hot_water"); err != nil {
		return -1, err
	}
	return s.grabAndShelve(ctx, cancelCtx, s.regrabAtWater)
}
