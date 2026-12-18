package coffee

import (
	"context"
	"errors"
	"fmt"
	"time"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) grindCoffee(ctx, cancelCtx context.Context) error {
	return s.grindBeans(ctx, cancelCtx, order.BeansRegular)
}

func grindActionName(beans string) string {
	if beans == order.BeansRegular {
		return "grind_coffee"
	}
	return "grind_" + beans
}

func (s *beanjaminCoffee) grindBeans(ctx, cancelCtx context.Context, beans string) error {
	poses := grinderPoses(beans)
	label := grindActionName(beans)
	for _, step := range s.grindSteps(poses, grinderButtonCollisions(beans)) {
		if step.PoseName == poses.activate {
			s.handOffEffect(func() { s.portafilterHasGrounds.Store(true) })
		}
		if err := s.executeStep(ctx, cancelCtx, step); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
	}
	return nil
}

func (s *beanjaminCoffee) grindSteps(p grinderPoseNames, buttonCollisions []AllowedCollision) []Step {
	return []Step{
		{PoseName: p.approach, PoseSwitch: s.filterSw},
		{PoseName: p.activate, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint,
			AllowedCollisions: buttonCollisions, Speed: speedSlow},
		{PoseName: p.collect, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint,
			AllowedCollisions: buttonCollisions, Speed: speedSlow},
		{PoseName: p.collect, PoseSwitch: s.filterSw,
			CircularRadiusMm: 8, CircularDurationSec: s.grindDurationSec(), CircularPointsPerRev: 8,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: buttonCollisions, Speed: speedSpillagePrevention},
		{PoseName: p.approach, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint,
			AllowedCollisions: buttonCollisions, Speed: speedSpillagePrevention},
	}
}

const tamperCarryOrientationToleranceDegs = 10.0

func (s *beanjaminCoffee) tampGround(ctx, cancelCtx context.Context) error {
	return s.runSteps(ctx, cancelCtx, "tamp_ground",
		Step{PoseName: filterPoseTamperApproach, PoseSwitch: s.filterSw, Speed: speedSpillagePrevention,
			OrientationToleranceDegs: tamperCarryOrientationToleranceDegs},
		Step{PoseName: filterPoseTamperActivate, PoseSwitch: s.filterSw, Pause: 3000 * time.Millisecond, LinearConstraint: defaultApproachConstraint,
			Speed: speedSlow},
		Step{PoseName: filterPoseTamperApproach, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint},
	)
}

const coffeeApproachOrientationToleranceDegs = 15.0

func (s *beanjaminCoffee) lockPortaFilter(ctx, cancelCtx context.Context) error {
	if err := s.runSteps(ctx, cancelCtx, "lock_portafilter",
		Step{PoseName: filterPoseCoffeeApproach, PoseSwitch: s.filterSw, OrientationToleranceDegs: coffeeApproachOrientationToleranceDegs},
		Step{PoseName: filterPoseCoffeeIn, PoseSwitch: s.filterSw, Pause: shortPause, LinearConstraint: defaultApproachConstraint, AllowedCollisions: coffeeBrewingCollisions,
			Speed: speedSlow},
		Step{PoseName: filterPoseCoffeeLockedFinal, PoseSwitch: s.filterSw, PivotFromPose: filterPoseCoffeeIn, PivotDegreesPerStep: 5,
			PivotExtraDegrees: s.cfg.LockOvershootDegs,
			LinearConstraint:  defaultApproachConstraint, AllowedCollisions: coffeeBrewingCollisions, Speed: speedSlow},
	); err != nil {
		return err
	}
	if err := s.lockFilterFrame(ctx); err != nil {
		return fmt.Errorf("lock filter frame: %w", err)
	}
	return s.setClawsClamped(true)
}

func (s *beanjaminCoffee) unlockPortaFilter(ctx, cancelCtx context.Context) error {
	// The rebuild below forgets the clamp along with the lock; keep it until
	// the portafilter is out of the group head, so a failed pivot still
	// leaves only release_filter and unlock_portafilter able to move the arm.
	clamped := s.scene().clawsClamped
	if err := s.unlockFilterFrame(ctx); err != nil {
		return fmt.Errorf("unlock filter frame: %w", err)
	}
	if clamped {
		if err := s.setClawsClamped(true); err != nil {
			return err
		}
	}
	steps := []Step{
		{PoseName: filterPoseCoffeeIn, PoseSwitch: s.filterSw, PivotFromPose: filterPoseCoffeeLockedFinal, PivotDegreesPerStep: 5,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: coffeeBrewingCollisions, Speed: speedSlow},
	}
	withdraw := Step{PoseName: filterPoseCoffeeApproach, PoseSwitch: s.filterSw,
		LinearConstraint: defaultApproachConstraint, Speed: speedSlow}
	if s.cfg.PortafilterShakeSec > 0 {
		for i, shakePose := range []string{filterPoseCoffeeShake, filterPoseCoffeeShakeLeft} {
			if i > 0 {
				steps = append(steps, Step{PoseName: filterPoseCoffeeIn, PoseSwitch: s.filterSw,
					AllowedCollisions: coffeeBrewingCollisions, LinearConstraint: defaultApproachConstraint, Speed: speedSlow})
			}
			steps = append(steps,
				Step{PoseName: shakePose, PoseSwitch: s.filterSw,
					AllowedCollisions: coffeeBrewingCollisions, LinearConstraint: defaultApproachConstraint, Speed: speedSlow},
				// Shake the filter laterally to dislodge the puck.
				Step{PoseName: shakePose, PoseSwitch: s.filterSw,
					CircularRadiusMm: 1, CircularDurationSec: s.cfg.PortafilterShakeSec, CircularPointsPerRev: 8,
					LinearConstraint: defaultApproachConstraint, AllowedCollisions: coffeeBrewingCollisions, Speed: speedSlow},
			)
		}
	} else {
		withdraw.AllowedCollisions = coffeeBrewingCollisions
	}
	if err := s.runSteps(ctx, cancelCtx, "unlock_portafilter", append(steps, withdraw)...); err != nil {
		return err
	}
	return s.setClawsClamped(false)
}

func (s *beanjaminCoffee) moveGripperToPoseWithVerify(ctx, cancelCtx context.Context, poseName string) error {
	if err := s.openAndVerifyOpen(ctx); err != nil {
		return fmt.Errorf("open gripper: %w", err)
	}
	step := Step{PoseName: poseName, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: filterGrabCollisions,
		Speed: speedSlow}
	if err := s.executeStep(ctx, cancelCtx, step); err != nil {
		return err
	}
	if err := s.closeGripper(ctx); err != nil {
		return err
	}
	return nil
}

func (s *beanjaminCoffee) releaseFilter(ctx, cancelCtx context.Context) error {
	if s.gripper == nil {
		return fmt.Errorf("release_filter: no gripper configured")
	}
	s.handOffEffect(func() { s.portafilterInMachine.Store(true) })
	if err := s.moveGripperToPoseWithVerify(ctx, cancelCtx, clawPoseFilterReleased); err != nil {
		return fmt.Errorf("release_filter: %w", err)
	}
	return s.setClawsClamped(false)
}

func (s *beanjaminCoffee) grabFilter(ctx, cancelCtx context.Context) error {
	if s.gripper == nil {
		return fmt.Errorf("grab_filter: no gripper configured")
	}
	if err := s.checkFilterReleased(); err != nil {
		return fmt.Errorf("grab_filter: %w", err)
	}

	approachStep := Step{PoseName: clawPoseFilterReleased, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("grab_filter: %w", err)
	}

	if err := s.moveGripperToPoseWithVerify(ctx, cancelCtx, clawPoseCoffeeLockedFinal); err != nil {
		return fmt.Errorf("grab_filter: %w", err)
	}
	s.handOffEffect(func() { s.portafilterInMachine.Store(false) })
	return s.setClawsClamped(true)
}

// checkFilterReleased refuses grab_filter unless the portafilter was locked
// into the group head and the claws let go of it: its first move takes the
// open claws to filter_released, which drags the machine if they are still
// closed on the handle. It reads the planned scene, not portafilterInMachine,
// because an order plans grab_filter before its arm may have reached the
// release.
func (s *beanjaminCoffee) checkFilterReleased() error {
	sc := s.scene()
	if sc.clawsClamped {
		return errClawsClamped
	}
	if !sc.filterFrameLocked {
		return errors.New("the portafilter is not locked in the group head with the claws released: " +
			"send lock_portafilter, then release_filter")
	}
	return nil
}

func (s *beanjaminCoffee) turnCoffeeButtonOn(ctx, cancelCtx context.Context) error {
	return s.runSteps(ctx, cancelCtx, "turn_coffee_button_on",
		Step{PoseName: clawPoseCoffeeButtonApproach, PoseSwitch: s.clawsSw},
		Step{PoseName: clawPoseCoffeeButtonOn, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: clawCoffeeButtonCollisions,
			Speed: speedSlow},
	)
}

func (s *beanjaminCoffee) turnCoffeeButtonOff(ctx, cancelCtx context.Context) error {
	return s.runSteps(ctx, cancelCtx, "turn_coffee_button_off",
		Step{PoseName: clawPoseCoffeeButtonOff, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: clawCoffeeButtonCollisions,
			Speed: speedSlow},
		Step{PoseName: clawPoseCoffeeButtonApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: clawCoffeeButtonCollisions,
			Speed: speedSlow},
	)
}

func (s *beanjaminCoffee) pressEspressoButton(ctx, cancelCtx context.Context) error {
	return s.pressBrewButton(ctx, cancelCtx, clawPoseEspressoButtonApproach, clawPoseEspressoButtonPress, "press_espresso_button")
}

func (s *beanjaminCoffee) pressLungoButton(ctx, cancelCtx context.Context) error {
	return s.pressBrewButton(ctx, cancelCtx, clawPoseLungoButtonApproach, clawPoseLungoButtonPress, "press_lungo_button")
}

func (s *beanjaminCoffee) brewButtonSteps(approachPose, pressPose string) []Step {
	return []Step{
		{PoseName: approachPose, PoseSwitch: s.clawsSw},
		{PoseName: pressPose, PoseSwitch: s.clawsSw, Pause: s.buttonPressHold(),
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: clawCoffeeButtonCollisions},
		{PoseName: approachPose, PoseSwitch: s.clawsSw,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: clawCoffeeButtonCollisions},
	}
}

func (s *beanjaminCoffee) pressBrewButton(ctx, cancelCtx context.Context, approachPose, pressPose, label string) error {
	return s.runSteps(ctx, cancelCtx, label, s.brewButtonSteps(approachPose, pressPose)...)
}

func (s *beanjaminCoffee) brewCoffee(ctx, cancelCtx context.Context) error {
	return s.brew(ctx, cancelCtx, "espresso")
}

func (s *beanjaminCoffee) brewLungo(ctx, cancelCtx context.Context) error {
	return s.brew(ctx, cancelCtx, "lungo")
}

func (s *beanjaminCoffee) brew(ctx, cancelCtx context.Context, drink string) error {
	logger := s.activeOrderLogger()
	buttons := s.cfg.HasSeparateBrewButtons

	if buttons {
		press := s.pressEspressoButton
		if order.IsLungo(drink) {
			press = s.pressLungoButton
		}
		if err := press(ctx, cancelCtx); err != nil {
			return fmt.Errorf("brew_coffee: %w", err)
		}
	} else if err := s.turnCoffeeButtonOn(ctx, cancelCtx); err != nil {
		return fmt.Errorf("brew_coffee: %w", err)
	}

	brewTime := s.drinkBrewTime(drink)
	logger.Infof("waiting %s for the %s brew to finish", brewTime, drink)
	brewCtx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	if err := s.handOff(brewCtx, move{name: "brew", sleep: brewTime}); err != nil {
		return fmt.Errorf("brew_coffee: %w", err)
	}

	if !buttons {
		if err := s.turnCoffeeButtonOff(ctx, cancelCtx); err != nil {
			return fmt.Errorf("brew_coffee: %w", err)
		}
	}

	s.recordMachineActivity()
	return nil
}

func waitOutBrew(ctx, cancelCtx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("cancelled during brew wait: %w", ctx.Err())
	case <-cancelCtx.Done():
		return fmt.Errorf("cancelled during brew wait")
	}
}

func (s *beanjaminCoffee) grindDurationSec() float64 {
	return orDefault(s.cfg.GrindTimeSec, defaultGrindTimeSec)
}

func (s *beanjaminCoffee) buttonPressHold() time.Duration {
	return time.Duration(s.cfg.ButtonPressHoldSec * float64(time.Second))
}

func (s *beanjaminCoffee) drinkBrewTime(drink string) time.Duration {
	configured, def := s.cfg.BrewTimeSec, defaultEspressoBrewTime
	if order.IsLungo(drink) {
		configured, def = s.cfg.LungoBrewTimeSec, defaultLungoBrewTime
	}
	return time.Duration(orDefault(configured, def.Seconds()) * float64(time.Second))
}

func (s *beanjaminCoffee) cleanPortafilter(ctx, cancelCtx context.Context) error {
	if err := s.runSteps(ctx, cancelCtx, "clean_portafilter",
		Step{PoseName: filterPoseCloseToCleaning, PoseSwitch: s.filterSw},
		Step{PoseName: filterPoseApproachToCleaningScrapper, PoseSwitch: s.filterSw, AllowedCollisions: cleaningCollisions},
		Step{PoseName: filterPoseCleaningScrapperActive, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, Speed: speedSlow},
		Step{PoseName: filterPoseCleaningScrapperActive, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, CircularRadiusMm: 3, CircularDurationSec: 2.5, CircularPointsPerRev: 8, Speed: speedSlow},
		Step{PoseName: filterPoseApproachToCleaningScrapper, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, Speed: speedSlow},
		Step{PoseName: filterPoseApproachToCleaningBrush, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions},
		Step{PoseName: filterPoseCleaningBrushActive, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, Speed: speedSlow},
		Step{PoseName: filterPoseCleaningBrushActive, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, CircularRadiusMm: 3, CircularDurationSec: 2.5, CircularPointsPerRev: 8, Speed: speedSlow},
		Step{PoseName: filterPoseApproachToCleaningBrush, PoseSwitch: s.filterSw, LinearConstraint: defaultApproachConstraint, AllowedCollisions: cleaningCollisions, Speed: speedSlow},
		Step{PoseName: filterPoseCloseToCleaning, PoseSwitch: s.filterSw, AllowedCollisions: cleaningCollisions},
	); err != nil {
		return err
	}
	s.handOffEffect(func() { s.portafilterHasGrounds.Store(false) })
	return nil
}

const (
	defaultEspressoBrewTime = 8 * time.Second
	defaultLungoBrewTime    = 15 * time.Second
	defaultGrindTimeSec     = 7.5
	defaultIceDispenseSec   = 5.0
)
