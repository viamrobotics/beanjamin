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
	if s.iceBoard == nil {
		return fmt.Errorf("prep_iced_glass: no ice board configured (set ice_board_name)")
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
	return s.inChunk("ice and stage glass", func() error {
		if err := s.dispenseIce(ctx, cancelCtx); err != nil {
			return err
		}
		return s.stageGlass(ctx, cancelCtx)
	})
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
		if waitErr := waitOutBrew(ctx, cancelCtx, remaining); waitErr != nil {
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
		if err := waitOutBrew(ctx, cancelCtx, remaining); err != nil {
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
		MoveOptions: s.spillagePreventionMoveOptions()}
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

func (s *beanjaminCoffee) moveToIceDispense(ctx, cancelCtx context.Context) error {
	approachStep := Step{PoseName: clawPoseIceMachineApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("move_to_ice_dispense: %w", err)
	}
	dispenseStep := Step{PoseName: clawPoseIceMachineDispense, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		MoveOptions: s.slowMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, dispenseStep); err != nil {
		return fmt.Errorf("move_to_ice_dispense: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) dispenseIce(ctx, cancelCtx context.Context) error {
	if err := s.moveToIceDispense(ctx, cancelCtx); err != nil {
		return err
	}
	if err := s.handOff(ctx, move{name: "dispense ice", run: func(ctx context.Context) error {
		if err := s.pulseIcePin(ctx, cancelCtx); err != nil {
			return fmt.Errorf("dispense_ice: %w", err)
		}
		s.incrementSensorReading(ctx, s.usageSensor, "ice machine", "ice_dispenses", 1)
		return nil
	}}); err != nil {
		return fmt.Errorf("dispense_ice: %w", err)
	}

	retreatStep := Step{PoseName: clawPoseIceMachineApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, retreatStep); err != nil {
		return fmt.Errorf("dispense_ice: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) pulseIcePin(ctx, cancelCtx context.Context) error {
	res, err := s.holdIcePin(ctx, cancelCtx)
	s.reportIceDispense(ctx, res)
	if err != nil {
		return err
	}
	if res.timedOut {
		s.iceDispenseTimedOut(ctx, res)
	}
	return nil
}

func (s *beanjaminCoffee) holdIcePin(ctx, cancelCtx context.Context) (res iceDwellResult, err error) {
	if s.iceBoard == nil {
		return res, fmt.Errorf("pulse_ice_pin: no ice board configured (set ice_board_name)")
	}
	logger := s.activeOrderLogger()
	pinName := s.icePinName()
	pin, err := s.iceBoard.GPIOPinByName(pinName)
	if err != nil {
		return res, fmt.Errorf("pulse_ice_pin: get pin %q: %w", pinName, err)
	}
	defer func() {
		stopErr := pin.Set(context.Background(), false, nil)
		if stopErr == nil {
			return
		}
		if err == nil {
			err = fmt.Errorf("pulse_ice_pin: set pin %q low: %w", pinName, stopErr)
			return
		}
		logger.Errorf("pulse_ice_pin: set pin %q low failed, ice machine may still be running: %v", pinName, stopErr)
	}()
	if setErr := pin.Set(ctx, true, nil); setErr != nil {
		return res, fmt.Errorf("pulse_ice_pin: set pin %q high: %w", pinName, setErr)
	}

	if s.cfg.IceVisionEnabled {
		logger.Infof("dispensing ice: pin %q HIGH, watching for the surface to pass row %d (ceiling %.0fs)",
			pinName, s.iceVision.Params().StopRow(), s.iceDispenseMaxSec())
		return s.dwellUntilFull(ctx, cancelCtx, s.iceVision.Measure)
	}
	dwell := secondsToDuration(s.iceDispenseSec())
	logger.Infof("dispensing ice: pin %q HIGH for %s", pinName, dwell)
	return res, s.waitOrCancel(ctx, cancelCtx, dwell)
}

func (s *beanjaminCoffee) checkIceLevel(ctx, _ context.Context) error {
	return s.iceVision.CheckLevel(ctx, s.activeOrderLogger(), s.queue.CurrentID())
}

func (s *beanjaminCoffee) stageGlass(ctx, cancelCtx context.Context) error {
	approachStep := Step{PoseName: clawPoseStagingApproach, PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("stage_glass: %w", err)
	}
	placeStep := Step{PoseName: clawPoseStaging, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause, AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemStagingCollisions),
		MoveOptions: s.spillagePreventionMoveOptions()}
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
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	pourStep := Step{PoseName: clawPosePour, PoseSwitch: s.clawsSw, PivotFromPose: clawPosePourApproach, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, MoveOptions: s.pourMoveOptions(), Pause: pourPause}
	if err := s.executeStep(ctx, cancelCtx, pourStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	uprightStep := Step{PoseName: clawPosePourApproach, PoseSwitch: s.clawsSw, PivotFromPose: clawPosePour, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, Pause: shortPause, MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, uprightStep); err != nil {
		return fmt.Errorf("pour_espresso: %w", err)
	}
	return nil
}

func (s *beanjaminCoffee) iceDispenseSec() float64 {
	return orDefault(s.cfg.IceDispenseSec, defaultIceDispenseSec)
}

const defaultPourVelDegsPerSec = 60.0

func (s *beanjaminCoffee) pourMoveOptions() *StepMoveOptions {
	return &StepMoveOptions{
		MaxVelDegsPerSec:  orDefault(s.cfg.PourVelDegsPerSec, defaultPourVelDegsPerSec),
		MaxAccDegsPerSec2: s.cfg.PourAccDegsPerSec2,
	}
}

func (s *beanjaminCoffee) icePinName() string {
	return s.cfg.IceDispensePinName
}
