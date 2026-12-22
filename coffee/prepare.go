package coffee

import (
	"context"
	"fmt"
	"strings"

	"beanjamin/coffee/order"
	"beanjamin/coffee/speech"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module/trace"
)

func (s *beanjaminCoffee) prepareDrink(ctx, cancelCtx context.Context, o order.Order) (err error) {
	drink, customerName := o.Drink, o.DisplayName()
	batchIndex, batchSize := o.BatchIndex, o.BatchSize
	logger := s.activeOrderLogger()
	ctx, span := trace.StartSpan(ctx, "beanjamin::prepareDrink["+drink+"]")
	defer span.End()

	defer func() {
		if err != nil && cancelCtx.Err() == nil {
			s.pauseOnFault(logger, err)
		}
	}()

	endRun := s.startRun(ctx, cancelCtx, "order", true)
	defer func() {
		if runErr := endRun(); err == nil {
			err = runErr
		}
		err = executionCause(err)
	}()

	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return fmt.Errorf("refresh frame system before brew: %w", err)
	}

	if order.BrewsCoffee(drink) {
		logger.Infof("starting %s preparation (pour_wait=%v)", drink, s.drinkBrewTime(drink))
	} else {
		logger.Infof("starting %s preparation", drink)
	}

	if err := s.normalizeGripperAtStart(ctx); err != nil {
		return fmt.Errorf("normalize gripper before brew: %w", err)
	}

	phasesOf := func(plan phasePlan) phaseRunner {
		return func(step, spanName, detail string, fn func(ctx, cancelCtx context.Context) error) error {
			s.setStep(step)
			logger.Info(plan.progress(step, detail))
			phaseCtx, stepSpan := trace.StartSpan(ctx, "beanjamin::step::"+spanName)
			defer stepSpan.End()
			return fn(phaseCtx, cancelCtx)
		}
	}

	if !order.BrewsCoffee(drink) {
		plan := hotWaterPhases
		if drink == order.HotChocolate {
			plan = hotChocolatePhases
		}
		return s.prepareHotWater(ctx, cancelCtx, o, phasesOf(plan))
	}
	runPhase := phasesOf(drinkPhases)

	beans := o.Beans
	if beans == "" {
		beans = order.BeansRegular
	}
	grind := func(ctx, cancelCtx context.Context) error { return s.grindBeans(ctx, cancelCtx, beans) }
	grindSpan := "grinding"
	if beans != order.BeansRegular {
		grindSpan += "_" + beans
	}
	if err := s.inChunk("prepare portafilter", func() error {
		if err := runPhase(stepGrinding, grindSpan, "grinding "+order.DrinkLabel("coffee", beans), grind); err != nil {
			return err
		}
		s.countUsage(ctx, order.DrinkLabel("grinder", beans), grindCounter(beans), 1)
		if err := runPhase(stepTamping, "tamping", "tamping ground", s.tampGround); err != nil {
			return err
		}
		if err := runPhase(stepLockingPortafilter, "locking_portafilter", "locking portafilter", s.lockPortaFilter); err != nil {
			return err
		}
		return runPhase(stepReleasingFilter, "releasing_filter", "releasing filter", s.releaseFilter)
	}); err != nil {
		return err
	}

	armFreeDuringPour := s.cfg.HasSeparateBrewButtons
	cupApproached := false

	toCart := o.Fulfillment == order.FulfillmentDelivery && s.deliverySlotsVision != nil
	var cartSlot deliverySlot
	cartSlotFound, cartLocated := false, false
	locateCart := func(ctx, cancelCtx context.Context) (err error) {
		cartSlot, cartSlotFound, err = s.locateCartSlot(ctx, cancelCtx, o.ID)
		cartLocated = true
		return err
	}
	hotPrep := s.approachBrewedCup
	switch {
	case order.IsMug(drink):
		hotPrep = func(ctx, cancelCtx context.Context) error {
			return s.approachBrewedVessel(ctx, cancelCtx, s.mugVessel())
		}
	case toCart:
		hotPrep = locateCart
	}

	brewDetail := "brewing " + drink
	brewPhase := func(ctx, cancelCtx context.Context) error { return s.brew(ctx, cancelCtx, drink) }
	if armFreeDuringPour {
		if order.IsIced(drink) {
			brewDetail += " while prepping the iced glass"
		}
		brewPhase = func(ctx, cancelCtx context.Context) error {
			if err := s.brewAndPrep(ctx, cancelCtx, drink, hotPrep); err != nil {
				return err
			}
			cupApproached = !order.IsIced(drink) && !toCart
			return nil
		}
	}
	placeStep, placeSpan, placeDetail, placeVessel := stepPlacingCup, "placing_cup", "placing cup", s.setCupForCoffee
	if order.IsMug(drink) {
		placeStep, placeSpan, placeDetail, placeVessel = stepPlacingMug, "placing_mug", "placing mug", s.setMugForCoffee
	}
	if err := s.inChunk("load cup and brew", func() error {
		if err := runPhase(placeStep, placeSpan, placeDetail, placeVessel); err != nil {
			return err
		}
		cupLabel, cupKey := cupCounter(drink)
		s.countUsage(ctx, cupLabel, cupKey, 1)
		s.handOffEffect(func() {
			if err := s.speaker.Say(ctx, speech.AlmostReady()); err != nil {
				logger.Warnf("failed to say almost-ready: %v", err)
			}
		})
		if err := runPhase(stepBrewing, "brewing", brewDetail, brewPhase); err != nil {
			return err
		}
		s.countUsage(ctx, "water", "water_used", waterDelta(drink))
		s.countUsage(ctx, "drip tray", "drip_tray_brews", 1)
		return nil
	}); err != nil {
		return err
	}

	var servedSlot int
	inCart := false
	placeDrink := func(ctx, cancelCtx context.Context, grab grabDrink) (int, error) {
		if toCart && !cartLocated {
			if err := locateCart(ctx, cancelCtx); err != nil {
				return -1, err
			}
		}
		if cartSlotFound {
			if err := grab(ctx, cancelCtx); err != nil {
				return -1, err
			}
			tagID := cartSlot.tagID
			placed, err := s.placeHeldInCart(ctx, cancelCtx, cartSlot, func() { s.delivery.markHandedOver(o.ID, tagID) })
			if placed {
				inCart = true
				return cartSlot.tagID, err
			}
			if err != nil {
				return -1, err
			}
			return s.placeHeldInServingArea(ctx, cancelCtx, nil, heldFilled)
		}
		return s.placeHeldInServingArea(ctx, cancelCtx, grab, heldFilled)
	}
	serve := func(ctx, cancelCtx context.Context) (err error) {
		switch {
		case order.IsIced(drink) && armFreeDuringPour:
			servedSlot, err = s.finishIced(ctx, cancelCtx, o.Milk, o.Spice, placeDrink)
		case order.IsIced(drink):
			servedSlot, err = s.serveIced(ctx, cancelCtx, o.Milk, o.Spice, placeDrink)
		case order.IsMug(drink):
			servedSlot, err = s.serveAmericano(ctx, cancelCtx, cupApproached, placeDrink, runPhase)
		case cupApproached:
			servedSlot, err = placeDrink(ctx, cancelCtx, s.graspBrewedCup)
		default:
			servedSlot, err = placeDrink(ctx, cancelCtx, s.grabBrewedCupFromMachine)
		}
		return err
	}
	serveDetail := "serving cup"
	if order.IsMug(drink) {
		serveDetail = "serving mug"
	}
	if err := runPhase(stepServing, "serving", serveDetail, serve); err != nil {
		return err
	}
	o.PickupPosition = servedSlot
	served, servedInCart := o, inCart
	s.handOffEffect(func() {
		if !servedInCart {
			s.slotDisplays.show(served.PickupPosition, customerName, served.Label())
		}
		if served.Fulfillment == order.FulfillmentDelivery {
			if !servedInCart {
				s.delivery.markReady(served, s.deliveryHeartbeatTimeout())
			}
			if err := s.readyForDelivery(ctx, served); err != nil {
				logger.Warnf("failed to announce ready-for-delivery: %v", err)
			}
		} else if err := s.speaker.SayAlways(ctx, speech.DrinkReady(served.Label(), customerName, batchIndex, batchSize)); err != nil {
			logger.Warnf("failed to say drink-ready: %v", err)
		}
	})

	if err := s.inChunk("retrieve and clean portafilter", func() error {
		if err := runPhase(stepGrabbingFilter, "grabbing_filter", "grabbing filter", s.grabFilter); err != nil {
			return err
		}
		if err := runPhase(stepUnlockingPortafilter, "unlocking_portafilter", "unlocking portafilter", s.unlockPortaFilter); err != nil {
			return err
		}
		if err := runPhase(stepCleaning, "cleaning", "cleaning portafilter", s.cleanPortafilter); err != nil {
			return err
		}
		s.countUsage(ctx, "cleaner", "cleaner_pucks", 1)
		s.setStep(stepFinishingUp)
		logger.Info(drinkPhases.progress(stepFinishingUp, "moving to home pose"))
		return s.executeStep(ctx, cancelCtx, Step{PoseName: filterPoseHome, PoseSwitch: s.filterSw})
	}); err != nil {
		return err
	}

	logger.Infof("%s preparation complete", drink)
	return nil
}

func (s *beanjaminCoffee) pauseOnFault(logger logging.Logger, fault error) {
	s.lease.pause()
	left := "no mid-cycle state recorded"
	if stranded := s.strandedState(); len(stranded) > 0 {
		left = "state left behind: " + strings.Join(stranded, ", ")
	}
	logger.Errorf("order faulted (%v), %s — queue paused; %s", fault, left, recoverByHand)
}

func (s *beanjaminCoffee) strandedState() []string {
	var stranded []string
	sc := s.scene()
	if s.portafilterInMachine.Load() {
		stranded = append(stranded, "portafilter in machine")
	}
	if s.portafilterHasGrounds.Load() {
		stranded = append(stranded, "grounds in portafilter")
	}
	if sc.filterFrameLocked {
		stranded = append(stranded, "filter frame locked")
	}
	if sc.clawsClamped {
		stranded = append(stranded, "claws closed on the locked portafilter")
	}
	if sc.heldItemAttached {
		stranded = append(stranded, "item in gripper")
	}
	if sc.heldMilk != "" {
		stranded = append(stranded, fmt.Sprintf("%s milk out of the fridge", sc.heldMilk))
	}
	if sc.heldSpice != "" {
		stranded = append(stranded, fmt.Sprintf("%s shaker off the rack", sc.heldSpice))
	}
	if sc.stagedGlassPlaced {
		stranded = append(stranded, "glass staged")
	}
	if sc.stagedMugPlaced {
		stranded = append(stranded, "mug at the hot water dispenser")
	}
	if sc.doorOpenDegs != 0 {
		stranded = append(stranded, fmt.Sprintf("fridge door open %.0f°", sc.doorOpenDegs))
	}
	if sc.hotWaterOpenDegs != 0 {
		stranded = append(stranded, fmt.Sprintf("hot water lever open %.0f°", sc.hotWaterOpenDegs))
	}
	if sc.iceFlapOpen {
		stranded = append(stranded, "ice flap held open")
	}
	return stranded
}
