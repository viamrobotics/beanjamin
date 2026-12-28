package coffee

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) serveIced(ctx, cancelCtx context.Context, milk, spice string, placeDrink servePlacement) (int, error) {
	if err := s.prepIcedGlass(ctx, cancelCtx, milk != ""); err != nil {
		return -1, err
	}
	return s.finishIced(ctx, cancelCtx, milk, spice, placeDrink)
}

type grabDrink func(ctx, cancelCtx context.Context) error

type servePlacement func(ctx, cancelCtx context.Context, grab grabDrink) (int, error)

func (s *beanjaminCoffee) prepIcedGlass(ctx, cancelCtx context.Context, withMilk bool) error {
	if s.gripper == nil {
		return fmt.Errorf("prep_iced_glass: no gripper configured")
	}
	if withMilk {
		if err := s.requireMilk("prep_iced_glass"); err != nil {
			return err
		}
	}

	if err := s.fetchGlass(ctx, cancelCtx); err != nil {
		return err
	}
	s.incrementSensorReading(ctx, s.usageSensor, "latte glasses", "latte_glasses_used", 1)
	if err := s.dispenseIce(ctx, cancelCtx); err != nil {
		return err
	}
	return s.stageGlass(ctx, cancelCtx)
}

func (s *beanjaminCoffee) finishIced(ctx, cancelCtx context.Context, milk, spice string, placeDrink servePlacement) (int, error) {
	if milk != "" {
		if err := s.addMilk(ctx, cancelCtx, milk); err != nil {
			return -1, err
		}
		s.setStep(stepServing)
	}
	if err := s.inChunk("collect and pour espresso", func() error {
		if err := s.grabBrewedCupFromMachine(ctx, cancelCtx); err != nil {
			return err
		}
		return s.pourEspresso(ctx, cancelCtx)
	}); err != nil {
		return -1, err
	}
	if _, err := s.placeHeldInArea(ctx, cancelCtx, s.emptyCupArea(), nil, heldEmpty); err != nil {
		return -1, err
	}
	if spice != "" {
		if err := s.addSpice(ctx, cancelCtx, spice); err != nil {
			return -1, err
		}
		s.setStep(stepServing)
	}

	return placeDrink(ctx, cancelCtx, s.grabStagedGlass)
}

func (s *beanjaminCoffee) brewAndPrep(ctx, cancelCtx context.Context, drink string, hotPrep func(ctx, cancelCtx context.Context) error) error {
	if !s.cfg.HasSeparateBrewButtons {
		return fmt.Errorf("brew_and_prep: requires has_separate_brew_buttons (the toggle machine's claw holds the switch for the whole pour)")
	}
	press := s.pressEspressoButton
	if order.IsLungo(drink) {
		press = s.pressLungoButton
	}
	if err := press(ctx, cancelCtx); err != nil {
		return fmt.Errorf("brew_and_prep: %w", err)
	}
	var brewStarted atomic.Int64
	s.handOffEffect(func() { brewStarted.Store(time.Now().UnixNano()) })

	prepErr := func() error {
		if order.IsIced(drink) {
			return s.prepIcedGlass(ctx, cancelCtx, order.IsMilk(drink))
		}
		return hotPrep(ctx, cancelCtx)
	}()

	if prepErr == nil {
		return s.handOffBrewWait(ctx, cancelCtx, drink, &brewStarted)
	}

	settleErr := s.settle()
	if started := brewStarted.Load(); started != 0 {
		remaining := s.drinkBrewTime(drink) - time.Since(time.Unix(0, started))
		s.activeOrderLogger().Infof("waiting out the remaining %s of the %s brew (prep error: %v)", remaining, drink, prepErr)
		if waitErr := s.waitOutBrew(ctx, cancelCtx, remaining); waitErr != nil {
			return fmt.Errorf("brew_and_prep: %w", errors.Join(prepErr, waitErr))
		}
	} else if settleErr != nil {
		return fmt.Errorf("brew_and_prep: %w", settleErr)
	}
	return fmt.Errorf("brew_and_prep: %w", prepErr)
}

func (s *beanjaminCoffee) handOffBrewWait(ctx, cancelCtx context.Context, drink string, brewStarted *atomic.Int64) error {
	return s.handOff(ctx, move{name: "brew wait", run: func(ctx context.Context) error {
		remaining := s.drinkBrewTime(drink) - time.Since(time.Unix(0, brewStarted.Load()))
		s.activeOrderLogger().Infof("waiting out the remaining %s of the %s brew", remaining, drink)
		if err := s.waitOutBrew(ctx, cancelCtx, remaining); err != nil {
			return fmt.Errorf("brew_and_prep: %w", err)
		}
		s.recordMachineActivity()
		return nil
	}})
}

func (s *beanjaminCoffee) serveIcedCoffee(ctx, cancelCtx context.Context) (int, error) {
	return s.serveIced(ctx, cancelCtx, "", "", s.grabAndShelve)
}

func (s *beanjaminCoffee) serveIcedLatte(ctx, cancelCtx context.Context) (int, error) {
	return s.serveIced(ctx, cancelCtx, s.firstMilk(), "", s.grabAndShelve)
}

func (s *beanjaminCoffee) approachBrewedCup(ctx, cancelCtx context.Context) error {
	return s.approachBrewedVessel(ctx, cancelCtx, s.cupVessel())
}

func (s *beanjaminCoffee) graspBrewedCup(ctx, cancelCtx context.Context) error {
	v := s.cupVessel()
	if err := s.graspBrewedInPlace(ctx, cancelCtx, v); err != nil {
		return err
	}
	return s.retreatBrewedVessel(ctx, cancelCtx, v)
}

func (s *beanjaminCoffee) grabBrewedCupFromMachine(ctx, cancelCtx context.Context) error {
	if err := s.approachBrewedCup(ctx, cancelCtx); err != nil {
		return err
	}
	return s.graspBrewedCup(ctx, cancelCtx)
}

func (s *beanjaminCoffee) grabStagedGlass(ctx, cancelCtx context.Context) error {
	if s.gripper == nil {
		return fmt.Errorf("grab_staged_glass: no gripper configured")
	}
	approachStep := Step{PoseName: clawPoseStagingApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("grab_staged_glass: %w", err)
	}
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("grab_staged_glass: %w", err)
	}
	grabStep := Step{PoseName: clawPoseStaging, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause, AllowedCollisions: s.scene().stagedGlassGrabCollisions()}
	if err := s.executeStep(ctx, cancelCtx, grabStep); err != nil {
		return fmt.Errorf("grab_staged_glass: %w", err)
	}
	if err := s.grabAndVerifyHolding(ctx, "staged glass"); err != nil {
		return fmt.Errorf("grab_staged_glass: grab gripper: %w", err)
	}
	if err := s.regrabStagedGlass(ctx); err != nil {
		s.activeOrderLogger().Warnf("grab_staged_glass: reattach glass geometry failed, continuing untracked: %v", err)
	}
	retreatStep := Step{PoseName: clawPoseStagingApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		Speed: speedSpillagePrevention}
	if err := s.executeStep(ctx, cancelCtx, retreatStep); err != nil {
		return fmt.Errorf("grab_staged_glass: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) fetchGlass(ctx, cancelCtx context.Context) error {
	if err := s.pickGlassDynamic(ctx, cancelCtx); err != nil {
		return fmt.Errorf("fetch_glass: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) stageGlass(ctx, cancelCtx context.Context) error {
	approachStep := Step{PoseName: clawPoseStagingApproach, PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		Speed: speedSpillagePrevention}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	placeStep := Step{PoseName: clawPoseStaging, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause, AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemStagingCollisions),
		Speed: speedSpillagePrevention}
	if err := s.executeStep(ctx, cancelCtx, placeStep); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	if err := s.stageGlassAsObstacle(ctx); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	exitStep := Step{PoseName: clawPoseStagingApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint}
	if err := s.executeStep(ctx, cancelCtx, exitStep); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) pourEspresso(ctx, cancelCtx context.Context) error {
	approachStep := Step{PoseName: clawPosePourApproach, PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		Speed: speedSpillagePrevention}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	pourStep := Step{PoseName: clawPosePour, PoseSwitch: s.clawsSw, PivotFromPose: clawPosePourApproach, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, Speed: speedPour, Pause: pourPause}
	if err := s.executeStep(ctx, cancelCtx, pourStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	uprightStep := Step{PoseName: clawPosePourApproach, PoseSwitch: s.clawsSw, PivotFromPose: clawPosePour, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, Pause: shortPause, Speed: speedSpillagePrevention}
	if err := s.executeStep(ctx, cancelCtx, uprightStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	return nil
}

const defaultPourVelDegsPerSec = 60.0

func (s *beanjaminCoffee) pourMoveOptions() *StepMoveOptions {
	return &StepMoveOptions{
		MaxVelDegsPerSec:  orDefault(s.cfg.PourVelDegsPerSec, defaultPourVelDegsPerSec),
		MaxAccDegsPerSec2: s.cfg.PourAccDegsPerSec2,
	}
}
