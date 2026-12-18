package coffee

import (
	"strings"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/spatialmath"
)

func hasPose(poses []requiredPose, name string) bool {
	for _, p := range poses {
		if p.poseName == name {
			return true
		}
	}
	return false
}

func TestRequiredPosesConditional(t *testing.T) {
	base := (&beanjaminCoffee{cfg: &Config{}}).requiredPoses()
	for _, name := range []string{
		filterPoseGrinderApproach, filterPoseHome, camPoseCupObserve,
	} {
		if !hasPose(base, name) {
			t.Errorf("base requiredPoses missing always-on pose %q", name)
		}
	}
	if !hasPose(base, clawPoseCoffeeButtonOn) || !hasPose(base, clawPoseCoffeeButtonOff) {
		t.Error("base config should require the toggle-machine button poses")
	}
	if hasPose(base, clawPoseEspressoButtonPress) {
		t.Error("base config should not require the separate-button poses")
	}
	if hasPose(base, "decaf_grinder_approach") {
		t.Error("base config should not require decaf grinder poses")
	}
	if hasPose(base, glassPoseObserve) {
		t.Error("base config should not require iced/glass poses")
	}
	mugPoses := []string{
		clawPoseMugUnderMachineApproach, clawPoseMugReadyForCoffee,
		clawPoseMugWaterApproach, clawPoseMugReadyForWater, clawPoseMugRackWait,
	}
	for _, name := range mugPoses {
		if hasPose(base, name) {
			t.Errorf("base config should not require mug pose %q", name)
		}
	}
	mug := (&beanjaminCoffee{cfg: &Config{CanServeMugDrinks: true}}).requiredPoses()
	for _, name := range mugPoses {
		if !hasPose(mug, name) {
			t.Errorf("can_serve_mug_drinks should require %q", name)
		}
	}

	beans := (&beanjaminCoffee{cfg: &Config{BeanOptions: []BeanOption{{Name: "decaf"}, {Name: "light_roast"}}}}).requiredPoses()
	for _, name := range []string{
		"decaf_grinder_approach", "decaf_grinder_activate", "decaf_grinder_collect",
		"light_roast_grinder_approach", "light_roast_grinder_activate", "light_roast_grinder_collect",
	} {
		if !hasPose(beans, name) {
			t.Errorf("bean_options should require %q", name)
		}
	}
	legacy := (&beanjaminCoffee{cfg: &Config{CanServeDecaf: true}}).requiredPoses()
	for _, name := range []string{"grinder_collect", "decaf_grinder_activate", "decaf_grinder_collect"} {
		if !hasPose(legacy, name) {
			t.Errorf("should require %q", name)
		}
	}

	buttons := (&beanjaminCoffee{cfg: &Config{HasSeparateBrewButtons: true}}).requiredPoses()
	for _, name := range []string{
		clawPoseEspressoButtonApproach, clawPoseEspressoButtonPress,
		clawPoseLungoButtonApproach, clawPoseLungoButtonPress,
	} {
		if !hasPose(buttons, name) {
			t.Errorf("has_separate_brew_buttons should require %q", name)
		}
	}
	for _, name := range []string{
		clawPoseCoffeeButtonApproach, clawPoseCoffeeButtonOn, clawPoseCoffeeButtonOff,
	} {
		if hasPose(buttons, name) {
			t.Errorf("has_separate_brew_buttons should not require toggle pose %q", name)
		}
	}

	arc := &JointLimitDegs{MinDegs: -230, MaxDegs: -60}
	iced := (&beanjaminCoffee{cfg: &Config{CanServeIced: true, IceStationBaseJointRangeDegs: arc}}).requiredPoses()
	if !hasPose(iced, glassPoseObserve) {
		t.Error("can_serve_iced should require the glass observe pose")
	}
	station := (&beanjaminCoffee{cfg: &Config{IceStationBaseJointRangeDegs: arc}}).requiredPoses()
	for _, name := range []string{clawPoseIceDepositApproach, clawPoseIceDepositPlace, clawPoseIceLeverHover, clawPoseIceLeverEngage, clawPoseIceLeverPulled} {
		if !hasPose(iced, name) {
			t.Errorf("can_serve_iced should require the ice maker pose %q", name)
		}
		if !hasPose(station, name) {
			t.Errorf("ice_station_base_joint_range_degs should require the ice maker pose %q", name)
		}
	}
	if hasPose(station, glassPoseObserve) || hasPose(station, clawPoseStaging) {
		t.Error("the ice station alone should not require the iced drink's glass poses")
	}
	if hasPose((&beanjaminCoffee{cfg: &Config{}}).requiredPoses(), clawPoseIceLeverPulled) {
		t.Error("a machine without the ice station should not require the ice maker poses")
	}
	if hasPose(iced, milkApproachPose("left")) {
		t.Error("can_serve_iced alone should not require the milk poses")
	}

	latte := (&beanjaminCoffee{cfg: &Config{CanServeIced: true, CanServeIcedLatte: true, MilkOptions: testMilks}}).requiredPoses()
	for _, name := range []string{"milk_left_approach", "milk_left_grab", "milk_right_approach", "milk_right_grab"} {
		if !hasPose(latte, name) {
			t.Errorf("can_serve_iced_latte should require %q", name)
		}
	}
	for _, name := range []string{clawPosePourApproach, clawPosePour, clawPoseMilkPourApproach, clawPoseMilkPour} {
		if hasPose(latte, name) {
			t.Errorf("%q is resolved against the staged glass and must not be required on a switch", name)
		}
	}
	if !hasPose(latte, glassPoseObserve) {
		t.Error("can_serve_iced_latte should still require the iced poses it builds on")
	}
}

func TestMugPosesLevel(t *testing.T) {
	at := func(z float64, frame string) *poseData {
		return &poseData{pose: spatialmath.NewPoseFromPoint(r3.Vector{X: 100, Y: 50, Z: z}), refFrame: frame}
	}
	if err := mugPosesLevel(clawPoseMugWaterApproach, at(200.8, "world"), clawPoseMugReadyForWater, at(200, "world")); err != nil {
		t.Errorf("within 1 mm: %v", err)
	}
	err := mugPosesLevel(clawPoseMugUnderMachineApproach, at(221, "world"), clawPoseMugReadyForCoffee, at(200, "world"))
	if err == nil {
		t.Fatal("21 mm apart: want an error")
	}
	for _, want := range []string{clawPoseMugUnderMachineApproach, clawPoseMugReadyForCoffee, "21.0 mm"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %q", err, want)
		}
	}
	if err := mugPosesLevel(clawPoseMugWaterApproach, at(200, "a"), clawPoseMugReadyForWater, at(200, "b")); err == nil {
		t.Error("different frames: want an error")
	}
}
