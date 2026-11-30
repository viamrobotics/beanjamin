package coffee

import (
	"context"
	"fmt"
)

func (s *beanjaminCoffee) actionFuncs() map[string]func(ctx, cancelCtx context.Context) error {
	actions := map[string]func(ctx, cancelCtx context.Context) error{
		"grind_coffee":         s.grindCoffee,
		"tamp_ground":          s.tampGround,
		"lock_portafilter":     s.lockPortaFilter,
		"unlock_portafilter":   s.unlockPortaFilter,
		"release_filter":       s.releaseFilter,
		"grab_filter":          s.grabFilter,
		"brew_coffee":          s.brewCoffee,
		"set_cup_for_coffee":   s.setCupForCoffee,
		"clean_portafilter":    s.cleanPortafilter,
		"fetch_glass":          s.fetchGlass,
		"pulse_ice_pin":        s.pulseIcePin,
		"dispense_ice":         s.dispenseIce,
		"move_to_ice_dispense": s.moveToIceDispense,
		"stage_glass":          s.stageGlass,
		"grab_brewed_cup":      s.grabBrewedCupFromMachine,
		"pour_espresso":        s.pourEspresso,
		"grab_staged_glass":    s.grabStagedGlass,
		"give_full_cup_to_customer": func(ctx, cancelCtx context.Context) error {
			_, err := s.placeFullCupOnShelf(ctx, cancelCtx)
			return err
		},
		"place_held": func(ctx, cancelCtx context.Context) error {
			_, err := s.placeHeldInServingArea(ctx, cancelCtx, nil, heldFilled)
			return err
		},
		"serve_iced_coffee": func(ctx, cancelCtx context.Context) error {
			_, err := s.serveIcedCoffee(ctx, cancelCtx)
			return err
		},
		"fetch_milk": func(ctx, cancelCtx context.Context) error {
			return s.fetchMilkBottle(ctx, cancelCtx, s.firstMilk())
		},
		"pour_milk":   s.pourMilk,
		"return_milk": s.returnMilkBottle,
		"add_milk": func(ctx, cancelCtx context.Context) error {
			return s.addMilk(ctx, cancelCtx, s.firstMilk())
		},
		"serve_iced_latte": func(ctx, cancelCtx context.Context) error {
			_, err := s.serveIcedLatte(ctx, cancelCtx)
			return err
		},
		"fetch_spice": func(ctx, cancelCtx context.Context) error {
			return s.fetchSpiceShaker(ctx, cancelCtx, s.firstSpice())
		},
		"shake_spice":  s.shakeSpice,
		"return_spice": s.returnSpiceShaker,
		"add_spice": func(ctx, cancelCtx context.Context) error {
			return s.addSpice(ctx, cancelCtx, s.firstSpice())
		},
		"open_door":  s.openDoor,
		"close_door": s.closeDoor,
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
		actions["pick_mug"] = s.pickMugDynamic
		actions["set_mug_for_coffee"] = s.setMugForCoffee
		actions["grab_brewed_mug"] = s.grabBrewedMugFromMachine
		actions["slide_mug_to_water"] = s.slideMugToWater
		actions["set_mug_at_water"] = s.setMugAtWater
		actions["regrab_mug_at_water"] = s.regrabMugAtWater
		actions["place_mug_at_water"] = s.placeMugAtWater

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

	if s.cfg.CanServeIced {
		actions["check_ice_level"] = s.checkIceLevel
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

func (s *beanjaminCoffee) executeAction(ctx context.Context, name string, withGlass bool) (map[string]any, error) {
	actions := s.actionFuncs()

	action, ok := actions[name]
	if !ok {
		names := make([]string, 0, len(actions))
		for k := range actions {
			names = append(names, k)
		}
		return nil, fmt.Errorf("unknown action %q, available actions: %v", name, names)
	}

	if withGlass {
		if err := checkWithGlassAllowed(name); err != nil {
			return nil, err
		}
	}

	cancelCtx, err := s.lease.claimManual("execute_action " + name)
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "execute_action "+name)()

	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return nil, fmt.Errorf("refresh frame system before action %q: %w", name, err)
	}
	if withGlass {
		restore, err := s.swapFilterForGlass(ctx)
		if err != nil {
			return nil, err
		}
		defer restore()
	}

	s.logger.Infof("executing action %q", name)

	if err := action(ctx, cancelCtx); err != nil {
		return nil, err
	}

	s.logger.Infof("action %q complete", name)
	return map[string]any{"status": "complete", "action": name}, nil
}
