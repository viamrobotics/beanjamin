package coffee

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/golang/geo/r3"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/referenceframe"

	"beanjamin/coffee/order"
)

const (
	filterPoseGrinderApproach            = "grinder_approach"
	filterPoseGrinderActivate            = "grinder_activate"
	filterPoseGrinderCollect             = "grinder_collect"
	filterPoseTamperApproach             = "tamper_approach"
	filterPoseTamperActivate             = "tamper_activate"
	filterPoseCoffeeApproach             = "coffee_approach"
	filterPoseCoffeeIn                   = "coffee_in"
	filterPoseCoffeeLockedFinal          = "coffee_locked_final"
	filterPoseHome                       = "home"
	filterPoseCloseToCleaning            = "close_to_cleaning"
	filterPoseApproachToCleaningScrapper = "approach_to_cleaning_scrapper"
	filterPoseCleaningScrapperActive     = "cleaning_scrapper_active"
	filterPoseApproachToCleaningBrush    = "approach_to_cleaning_brush"
	filterPoseCleaningBrushActive        = "cleaning_brush_active"
	filterPoseCoffeeShake                = "coffee_shake"
	filterPoseCoffeeShakeLeft            = "coffee_shake_left"

	filterPosePurgeApproach = "purge_approach"
	filterPosePurgePress    = "purge_press"

	clawPoseCoffeeButtonApproach    = "coffee_button_approach"
	clawPoseCoffeeButtonOn          = "coffee_button_on"
	clawPoseCoffeeButtonOff         = "coffee_button_off"
	clawPoseFilterReleased          = "filter_released"
	clawPoseCoffeeLockedFinal       = "coffee_locked_final"
	clawPoseCupReadyForCoffee       = "cup_ready_for_coffee"
	clawPoseCupUnderMachineApproach = "cup_under_machine_approach"

	clawPoseEspressoButtonApproach = "espresso_button_approach"
	clawPoseEspressoButtonPress    = "espresso_button_press"
	clawPoseLungoButtonApproach    = "lungo_button_approach"
	clawPoseLungoButtonPress       = "lungo_button_press"

	clawPoseStagingApproach = "staging_approach"
	clawPoseStaging         = "staging"
	clawPosePourApproach    = "pour_approach"
	clawPosePour            = "pour"

	clawPoseIceDepositApproach = "ice_deposit_approach"
	clawPoseIceDepositPlace    = "ice_deposit_place"
	clawPoseIceLeverHover      = "ice_lever_hover"
	clawPoseIceLeverEngage     = "ice_lever_engage"
	clawPoseIceLeverPulled     = "ice_lever_pulled"

	clawPoseMilkPourApproach = "milk_pour_approach"
	clawPoseMilkPour         = "milk_pour"

	clawPoseMugUnderMachineApproach = "mug_under_machine_approach"
	clawPoseMugReadyForCoffee       = "mug_ready_for_coffee"
	clawPoseMugWaterApproach        = "mug_water_approach"
	clawPoseMugWaterArrival         = "mug_water_arrival"
	clawPoseMugReadyForWater        = "mug_ready_for_water"

	clawPoseMugRackWait = "mug_rack_wait"

	clawPoseMugChocolateApproach = "mug_chocolate_approach"
	clawPoseMugChocolateArrival  = "mug_chocolate_arrival"
	clawPoseMugReadyForChocolate = "mug_ready_for_chocolate"

	clawPoseHotWaterApproach = "hot_water_approach"

	clawPoseSpiceShakeApproach = "spice_shake_approach"
	clawPoseSpiceShake         = "spice_shake"

	camPoseCupObserve = "cup_observe"
)

const (
	componentFilter = "filter"
	componentClaws  = "coffee-claws-middle"
	gripPoint       = "grip-point"
)

const glassPoseObserve = "glass_observe"

func milkApproachPose(spot string) string { return "milk_" + spot + "_approach" }

func milkGrabPose(spot string) string { return "milk_" + spot + "_grab" }

func spiceApproachPose(spot string) string { return "spice_" + spot + "_approach" }

func spiceGrabPose(spot string) string { return "spice_" + spot + "_grab" }

type requiredPose struct {
	sw       toggleswitch.Switch
	poseName string
}

func (s *beanjaminCoffee) requiredPoses() []requiredPose {
	poses := []requiredPose{
		// step 1: grind (regular)
		{s.filterSw, filterPoseGrinderApproach},
		{s.filterSw, filterPoseGrinderActivate},
		{s.filterSw, filterPoseGrinderCollect},
		// step 2: tamp
		{s.filterSw, filterPoseTamperApproach},
		{s.filterSw, filterPoseTamperActivate},
		// step 3: lock portafilter
		{s.filterSw, filterPoseCoffeeApproach},
		{s.filterSw, filterPoseCoffeeIn},
		{s.filterSw, filterPoseCoffeeLockedFinal},
		// step 9: home
		{s.filterSw, filterPoseHome},
		// cleaning (post-brew)
		{s.filterSw, filterPoseCloseToCleaning},
		{s.filterSw, filterPoseApproachToCleaningScrapper},
		{s.filterSw, filterPoseCleaningScrapperActive},
		{s.filterSw, filterPoseApproachToCleaningBrush},
		{s.filterSw, filterPoseCleaningBrushActive},
	}

	if s.cfg.HasSeparateBrewButtons {
		poses = append(poses,
			requiredPose{s.clawsSw, clawPoseEspressoButtonApproach},
			requiredPose{s.clawsSw, clawPoseEspressoButtonPress},
			requiredPose{s.clawsSw, clawPoseLungoButtonApproach},
			requiredPose{s.clawsSw, clawPoseLungoButtonPress},
		)
	} else {
		poses = append(poses,
			requiredPose{s.clawsSw, clawPoseCoffeeButtonApproach},
			requiredPose{s.clawsSw, clawPoseCoffeeButtonOn},
			requiredPose{s.clawsSw, clawPoseCoffeeButtonOff},
		)
	}

	if s.cfg.PortafilterShakeSec > 0 {
		poses = append(poses,
			requiredPose{s.filterSw, filterPoseCoffeeShake},
			requiredPose{s.filterSw, filterPoseCoffeeShakeLeft},
		)
	}

	for _, beans := range s.cfg.beanNames() {
		p := grinderPoses(beans)
		poses = append(poses,
			requiredPose{s.filterSw, p.approach},
			requiredPose{s.filterSw, p.activate},
			requiredPose{s.filterSw, p.collect},
		)
	}

	if s.cfg.KeepAlive != nil {
		poses = append(poses,
			requiredPose{s.filterSw, filterPosePurgeApproach},
			requiredPose{s.filterSw, filterPosePurgePress},
		)
	}

	poses = append(poses,
		requiredPose{s.clawsSw, clawPoseCupUnderMachineApproach},
		requiredPose{s.clawsSw, clawPoseCupReadyForCoffee},
		requiredPose{s.cameraObserveSw, camPoseCupObserve},
	)

	// The ice station's poses come with its actions (actionFuncs), which
	// can_serve_iced requires.
	if s.cfg.IceStationBaseJointRangeDegs != nil {
		poses = append(poses,
			requiredPose{s.clawsSw, clawPoseIceDepositApproach},
			requiredPose{s.clawsSw, clawPoseIceDepositPlace},
			requiredPose{s.clawsSw, clawPoseIceLeverHover},
			requiredPose{s.clawsSw, clawPoseIceLeverEngage},
			requiredPose{s.clawsSw, clawPoseIceLeverPulled},
		)
	}

	if s.cfg.CanServeIced {
		poses = append(poses,
			requiredPose{s.clawsSw, clawPoseStagingApproach},
			requiredPose{s.clawsSw, clawPoseStaging},
			requiredPose{s.glassObserveSw, glassPoseObserve},
		)
	}

	if s.cfg.CanServeMugDrinks {
		poses = append(poses,
			requiredPose{s.clawsSw, clawPoseMugUnderMachineApproach},
			requiredPose{s.clawsSw, clawPoseMugReadyForCoffee},
			requiredPose{s.clawsSw, clawPoseMugWaterApproach},
			requiredPose{s.clawsSw, clawPoseMugWaterArrival},
			requiredPose{s.clawsSw, clawPoseMugReadyForWater},
			requiredPose{s.clawsSw, clawPoseMugRackWait},
		)
	}

	if s.cfg.CanServeHotChocolate {
		poses = append(poses,
			requiredPose{s.clawsSw, chocolateStation.approach},
			requiredPose{s.clawsSw, chocolateStation.arrival},
			requiredPose{s.clawsSw, chocolateStation.ready},
		)
		for _, side := range []leverSide{leverLeft, leverRight} {
			poses = append(poses,
				requiredPose{s.clawsSw, side.approachPose()},
				requiredPose{s.clawsSw, side.leverPose()},
			)
		}
	}

	if s.cfg.HotWaterLeverGripRelativePose != nil {
		poses = append(poses, requiredPose{s.clawsSw, clawPoseHotWaterApproach})
	}

	if s.cfg.CanServeIcedLatte {
		for _, m := range s.cfg.MilkOptions {
			poses = append(poses,
				requiredPose{s.clawsSw, milkApproachPose(m.Spot)},
				requiredPose{s.clawsSw, milkGrabPose(m.Spot)},
			)
		}
	}

	for _, sp := range s.cfg.SpiceOptions {
		poses = append(poses,
			requiredPose{s.clawsSw, spiceApproachPose(sp.Spot)},
			requiredPose{s.clawsSw, spiceGrabPose(sp.Spot)},
		)
	}

	return poses
}

func (s *beanjaminCoffee) validateConfiguredPoses(ctx context.Context) error {
	poses := s.requiredPoses()
	for _, rp := range poses {
		pd, err := s.fetchPose(ctx, rp.sw, rp.poseName)
		if err != nil {
			return fmt.Errorf("pose validation: required pose %q on %q switch: %w", rp.poseName, rp.sw.Name().ShortName(), err)
		}
		if pd.pose.Point() == (r3.Vector{}) {
			return fmt.Errorf("pose validation: required pose %q on %q switch resolves to a zero position — is it configured?", rp.poseName, rp.sw.Name().ShortName())
		}
	}
	for _, poseName := range handleRelativePoses {
		if _, err := s.handleRelativeGripPoseData(ctx, poseName); err != nil {
			return fmt.Errorf("pose validation: %w", err)
		}
	}
	if s.cfg.CanServeMugDrinks {
		if err := s.validateMugPosesLevel(ctx); err != nil {
			return fmt.Errorf("pose validation: %w", err)
		}
	}
	s.logger.Infof("pose validation: %d configured pose(s) resolved and non-zero", len(poses))
	return nil
}

const mugPoseZToleranceMm = 1.0

func (s *beanjaminCoffee) mugLevelPairs() [][2]string {
	pairs := [][2]string{
		{clawPoseMugUnderMachineApproach, clawPoseMugReadyForCoffee},
		{waterStation.approach, waterStation.ready},
	}
	if s.cfg.CanServeHotChocolate {
		pairs = append(pairs, [2]string{chocolateStation.approach, chocolateStation.ready})
	}
	return pairs
}

func (s *beanjaminCoffee) validateMugPosesLevel(ctx context.Context) error {
	for _, pair := range s.mugLevelPairs() {
		approach, err := s.fetchPose(ctx, s.clawsSw, pair[0])
		if err != nil {
			return fmt.Errorf("required pose %q: %w", pair[0], err)
		}
		ready, err := s.fetchPose(ctx, s.clawsSw, pair[1])
		if err != nil {
			return fmt.Errorf("required pose %q: %w", pair[1], err)
		}
		if err := mugPosesLevel(pair[0], approach, pair[1], ready); err != nil {
			return err
		}
	}
	return nil
}

func mugPosesLevel(approachName string, approach *poseData, readyName string, ready *poseData) error {
	if approach.refFrame != ready.refFrame {
		return fmt.Errorf("%q is in frame %q but %q is in %q; they must share a frame to be checked level",
			approachName, approach.refFrame, readyName, ready.refFrame)
	}
	az, rz := approach.pose.Point().Z, ready.pose.Point().Z
	if d := math.Abs(az - rz); d > mugPoseZToleranceMm {
		return fmt.Errorf("%q (z=%.1f) and %q (z=%.1f) differ in height by %.1f mm (tolerance %.0f); the open jaws move straight between them and must stay level so they cannot catch the mug's handle",
			approachName, az, readyName, rz, d, mugPoseZToleranceMm)
	}
	return nil
}

type grinderPoseNames struct {
	approach, activate, collect string
}

func grinderPoses(beans string) grinderPoseNames {
	p := grinderPoseNames{filterPoseGrinderApproach, filterPoseGrinderActivate, filterPoseGrinderCollect}
	if beans == "" || beans == order.BeansRegular {
		return p
	}
	return grinderPoseNames{beans + "_" + p.approach, beans + "_" + p.activate, beans + "_" + p.collect}
}

func grinderShieldFrame(beans string) string {
	if beans == "" || beans == order.BeansRegular {
		return "grinder-button-shield"
	}
	return strings.ReplaceAll(beans, "_", "-") + "-grinder-button-shield"
}

func checkGrinderShields(fs *referenceframe.FrameSystem, beans []string) error {
	for _, b := range beans {
		if name := grinderShieldFrame(b); fs.Frame(name) == nil {
			return fmt.Errorf("bean_options %q: grinder button shield %q is not in the frame system — "+
				"it is either disabled (check fragment_mods) or missing (apply the grinder fragment with prefix %q)",
				b, name, strings.TrimSuffix(name, "-grinder-button-shield"))
		}
	}
	return nil
}
