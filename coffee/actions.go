package coffee

import (
	"context"
	"fmt"
	"time"
)

func (s *beanjaminCoffee) actionFuncs() map[string]func(ctx, cancelCtx context.Context) error {
	actions := map[string]func(ctx, cancelCtx context.Context) error{
		"grind_coffee":       s.grindCoffee,
		"tamp_ground":        s.tampGround,
		"lock_portafilter":   s.lockPortaFilter,
		"unlock_portafilter": s.unlockPortaFilter,
		"release_filter":     s.releaseFilter,
		"grab_filter":        s.grabFilter,
		"brew_coffee":        s.brewCoffee,
		"set_cup_for_coffee": s.setCupForCoffee,
		"clean_portafilter":  s.cleanPortafilter,
		"fetch_glass":        s.fetchGlass,               // vision-grab a glass off the shelf
		"stage_glass":        s.stageGlass,               // set held glass down, release
		"grab_brewed_cup":    s.grabBrewedCupFromMachine, // retrieve cup from under machine
		"pour_espresso":      s.pourEspresso,             // pour held cup over staged glass
		"grab_staged_glass":  s.grabStagedGlass,          // re-grab the staged glass
		"give_full_cup_to_customer": func(ctx, cancelCtx context.Context) error {
			_, err := s.placeFullCupOnShelf(ctx, cancelCtx)
			return err
		},
		"place_held": func(ctx, cancelCtx context.Context) error { // place held vessel in serving area
			_, err := s.placeHeldInServingArea(ctx, cancelCtx, nil, heldFilled)
			return err
		},
		"serve_iced_coffee": func(ctx, cancelCtx context.Context) error { // full sequence end-to-end
			_, err := s.serveIcedCoffee(ctx, cancelCtx)
			return err
		},
		"fetch_milk": func(ctx, cancelCtx context.Context) error { // take the bottle off its spot in the open fridge
			return s.fetchMilkBottle(ctx, cancelCtx, s.firstMilk())
		},
		"pour_milk":   s.pourMilk,         // pour held bottle into the staged glass
		"return_milk": s.returnMilkBottle, // set the bottle back on its spot
		"add_milk": func(ctx, cancelCtx context.Context) error { // open fridge + fetch + pour + return + close
			return s.addMilk(ctx, cancelCtx, s.firstMilk())
		},
		"serve_iced_latte": func(ctx, cancelCtx context.Context) error { // iced coffee + milk, end-to-end
			_, err := s.serveIcedLatte(ctx, cancelCtx)
			return err
		},
		"fetch_spice": func(ctx, cancelCtx context.Context) error { // take the shaker off its rack spot
			return s.fetchSpiceShaker(ctx, cancelCtx, s.firstSpice())
		},
		"shake_spice":  s.shakeSpice,        // shake the held shaker over the staged glass
		"return_spice": s.returnSpiceShaker, // set the shaker back on its rack spot
		"add_spice": func(ctx, cancelCtx context.Context) error { // fetch + shake + return
			return s.addSpice(ctx, cancelCtx, s.firstSpice())
		},
		"open_door":  s.openDoor,  // grip the fridge handle and swing it open
		"close_door": s.closeDoor, // grip the open door's handle and swing it shut
	}

	if s.cfg.HotWaterLeverGripRelativePose != nil {
		actions["open_hot_water"] = s.openHotWater
		actions["close_hot_water"] = s.closeHotWater
	}

	for _, beans := range s.cfg.beanNames() {
		actions[grindActionName(beans)] = func(ctx, cancelCtx context.Context) error {
			return s.grindBeans(ctx, cancelCtx, beans)
		}
	}

	if s.cfg.CanServeMugDrinks {
		actions["pick_mug"] = s.pickMugFromRack
		actions["cycle_mugs"] = s.cycleMugs // pick_mug then serve it, repeated until cancel
		actions["set_mug_for_coffee"] = s.setMugForCoffee
		actions["grab_brewed_mug"] = s.grabBrewedMugFromMachine
		actions["slide_mug_to_water"] = s.slideMugToWater
		stations := []mugStation{waterStation}
		if s.cfg.CanServeHotChocolate {
			stations = append(stations, chocolateStation)
		}
		for _, st := range stations {
			actions["set_mug_at_"+st.name] = func(ctx, cancelCtx context.Context) error { return s.setMugAt(ctx, cancelCtx, st) }
			actions["regrab_mug_at_"+st.name] = func(ctx, cancelCtx context.Context) error { return s.regrabMugAt(ctx, cancelCtx, st) }
			actions["place_mug_at_"+st.name] = func(ctx, cancelCtx context.Context) error { return s.placeMugAt(ctx, cancelCtx, st) }
		}

		actions["dispense_hot_water"] = func(ctx, cancelCtx context.Context) error {
			return s.dispenseHotWater(ctx, cancelCtx, "americano")
		}
		actions["serve_americano"] = func(ctx, cancelCtx context.Context) error {
			_, err := s.serveAmericano(ctx, cancelCtx, false, s.grabAndShelve, s.actionPhase(ctx, cancelCtx))
			return err
		}
		actions["serve_hot_water"] = func(ctx, cancelCtx context.Context) error {
			_, err := s.serveHotWater(ctx, cancelCtx)
			return err
		}
	}

	if s.cfg.CanServeHotChocolate {
		actions["add_chocolate"] = s.addChocolate // push the lever away from the side it stands on: one dose
		for _, side := range []leverSide{leverLeft, leverRight} {
			actions["push_chocolate_lever_"+side.String()] = func(ctx, cancelCtx context.Context) error {
				return s.pushChocolateLever(ctx, cancelCtx, side)
			}
		}
	}

	for name, action := range s.iceActions() {
		actions[name] = action
	}

	if s.cfg.HasSeparateBrewButtons {
		actions["press_espresso_button"] = s.pressEspressoButton
		actions["press_lungo_button"] = s.pressLungoButton
		actions["brew_lungo"] = s.brewLungo
		actions["keepalive_purge"] = s.purge
	} else {
		actions["turn_coffee_button_on"] = s.turnCoffeeButtonOn
		actions["turn_coffee_button_off"] = s.turnCoffeeButtonOff
	}

	return actions
}

// actionsAllowedWhileClamped are the actions claimArm lets run while the
// claws are closed on the locked portafilter: the two that free them.
var actionsAllowedWhileClamped = map[string]bool{
	"release_filter":     true,
	"unlock_portafilter": true,
}

// iceActions are the ice maker's steps (coffee/ice_station.go), each of
// which accepts plan_only.
func (s *beanjaminCoffee) iceActions() map[string]func(ctx, cancelCtx context.Context) error {
	return map[string]func(ctx, cancelCtx context.Context) error{
		"ice_place_glass":  s.icePlaceGlass,  // set the held glass down on the ice maker's tray
		"ice_pull_flap":    s.icePullFlap,    // empty claws: hold the flap open for the dwell
		"ice_regrab_glass": s.iceRegrabGlass, // pick the glass back up off the tray
		"dispense_ice":     s.dispenseIce,    // all three, glass in the claws before and after
	}
}

// iceDwellActions accept ice_dwell_sec.
var iceDwellActions = map[string]bool{"ice_pull_flap": true, "dispense_ice": true}

// actionOptions are execute_action's optional fields.
type actionOptions struct {
	// withGlass models a glass loaded into the claws by hand (swapFilterForGlass).
	withGlass bool
	// planOnly plans the whole action without moving anything and reports each
	// move (coffee/plan_only.go).
	planOnly bool
	// iceDwell, when positive, overrides ice_dwell_sec for this call.
	iceDwell time.Duration
}

func (s *beanjaminCoffee) checkActionOptions(name string, opts actionOptions) error {
	if opts.withGlass {
		if err := checkWithGlassAllowed(name); err != nil {
			return err
		}
	}
	_, isIce := s.iceActions()[name]
	if opts.planOnly && !isIce {
		return fmt.Errorf("plan_only is only accepted by the ice actions (ice_place_glass, ice_pull_flap, ice_regrab_glass, dispense_ice), not %q", name)
	}
	if opts.iceDwell != 0 && !iceDwellActions[name] {
		return fmt.Errorf("ice_dwell_sec is only accepted by ice_pull_flap and dispense_ice, not %q", name)
	}
	if opts.iceDwell < 0 || opts.iceDwell > secondsToDuration(maxIceDwellSec) {
		return fmt.Errorf("ice_dwell_sec must be between 0 and %v", maxIceDwellSec)
	}
	return nil
}

func (s *beanjaminCoffee) executeAction(ctx context.Context, name string, opts actionOptions) (map[string]any, error) {
	actions := s.actionFuncs()

	action, ok := actions[name]
	if !ok {
		names := make([]string, 0, len(actions))
		for k := range actions {
			names = append(names, k)
		}
		return nil, fmt.Errorf("unknown action %q, available actions: %v", name, names)
	}

	if err := s.checkActionOptions(name, opts); err != nil {
		return nil, err
	}
	if opts.iceDwell > 0 {
		ctx = withIceDwell(ctx, opts.iceDwell)
	}

	who := "execute_action " + name
	claim := s.claimArm
	if actionsAllowedWhileClamped[name] {
		claim = func(who string, _ bool) (context.Context, error) { return s.claimToFreeClaws(who) }
	}
	cancelCtx, err := claim(who, false)
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	settled := s.settledScene
	endRun := s.startDirectRun(ctx, cancelCtx, "execute_action "+name)
	var dry *dryRun
	if opts.planOnly && s.run != nil {
		dry = &dryRun{arm: s.cfg.ArmName}
		s.run.dry = dry
	}
	defer func() {
		endRun()
		if dry != nil {
			// Nothing moved: the scene the plan left behind is not the world's.
			s.settledScene = settled
		}
	}()

	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return nil, fmt.Errorf("refresh frame system before action %q: %w", name, err)
	}
	if opts.withGlass {
		restore, err := s.swapFilterForGlass(ctx)
		if err != nil {
			return nil, err
		}
		defer restore()
	}

	s.logger.Infof("executing action %q (plan_only=%v)", name, opts.planOnly)

	if err := action(ctx, cancelCtx); err != nil {
		return nil, err
	}
	if dry != nil {
		if err := s.settle(); err != nil {
			return nil, err
		}
		s.logger.Infof("action %q planned without moving", name)
		return map[string]any{"status": "planned", "action": name, "plan_only": true, "steps": dry.steps}, nil
	}

	s.logger.Infof("action %q complete", name)
	return map[string]any{"status": "complete", "action": name}, nil
}
