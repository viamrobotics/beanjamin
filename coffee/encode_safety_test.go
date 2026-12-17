package coffee

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/components/board"
	"go.viam.com/rdk/testutils/inject"
)

func TestFreePlannedFirstStepsAllowNoCollisions(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{ButtonPressHoldSec: 0.5}}
	for _, beans := range []string{"", "regular", "decaf", "light_roast"} {
		steps := s.grindSteps(grinderPoses(beans), grinderButtonCollisions(beans))
		if n := len(steps[0].AllowedCollisions); n != 0 {
			t.Errorf("grindSteps(%q)[0] allows %d collisions, want 0", beans, n)
		}
	}
	for _, poses := range [][2]string{
		{clawPoseEspressoButtonApproach, clawPoseEspressoButtonPress},
		{clawPoseLungoButtonApproach, clawPoseLungoButtonPress},
	} {
		steps := s.brewButtonSteps(poses[0], poses[1])
		if n := len(steps[0].AllowedCollisions); n != 0 {
			t.Errorf("brewButtonSteps(%q)[0] allows %d collisions, want 0", poses[0], n)
		}
	}
}

func TestHoldIcePinDrivesThePinLowOnPanic(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseSec: 0.01})
	var sets []bool
	pin := &inject.GPIOPin{}
	pin.SetFunc = func(_ context.Context, high bool, _ map[string]interface{}) error {
		sets = append(sets, high)
		if high {
			panic(errors.New("driver panicked"))
		}
		return nil
	}
	brd := inject.NewBoard("ice-board")
	brd.GPIOPinByNameFunc = func(string) (board.GPIOPin, error) { return pin, nil }
	s.iceBoard = brd

	func() {
		defer func() { _ = recover() }()
		_, _ = s.holdIcePin(context.Background(), context.Background())
	}()

	if len(sets) != 2 || !sets[0] || sets[1] {
		t.Errorf("pin sets = %v, want [true false]", sets)
	}
}

func TestSetHingeThetaDoesNotCompound(t *testing.T) {
	stepped, base := buildTestDoorFS(t)
	for _, theta := range []float64{30, 60} {
		if err := setHingeTheta(stepped, "door", base, theta); err != nil {
			t.Fatal(err)
		}
	}
	direct, base := buildTestDoorFS(t)
	if err := setHingeTheta(direct, "door", base, 60); err != nil {
		t.Fatal(err)
	}

	if got, want := panelWorldCenter(t, stepped), panelWorldCenter(t, direct); got.Sub(want).Norm() > 0.01 {
		t.Errorf("panel after 30° then 60° = %v, want %v as after a single 60°", got, want)
	}
	if got, want := worldPoint(t, stepped, "ball"), worldPoint(t, direct, "ball"); got.Sub(want).Norm() > 0.01 {
		t.Errorf("ball after 30° then 60° = %v, want %v as after a single 60°", got, want)
	}
}

func TestPhasePlansNumberEveryStepOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		plan  phasePlan
		total int
	}{
		"drink":         {drinkPhases, 9},
		"hot water":     {hotWaterPhases, 8},
		"hot chocolate": {hotChocolatePhases, 9},
	} {
		t.Run(name, func(t *testing.T) {
			if got := len(tc.plan.slots); got != tc.total {
				t.Errorf("%d phases, want %d", got, tc.total)
			}
			seen := map[string]bool{}
			for _, step := range tc.plan.unnumbered {
				seen[step] = true
			}
			for i, slot := range tc.plan.slots {
				if len(slot.steps) == 0 {
					t.Errorf("phase %d has no step", i+1)
				}
				for _, step := range append(append([]string(nil), slot.steps...), slot.then...) {
					if seen[step] {
						t.Errorf("step %q appears twice", step)
					}
					seen[step] = true
				}
			}
		})
	}
}

func TestPhaseProgressLines(t *testing.T) {
	for _, tc := range []struct {
		plan   phasePlan
		step   string
		detail string
		want   string
	}{
		{drinkPhases, stepGrinding, "grinding coffee", "step 1/9: grinding coffee"},
		{drinkPhases, stepPlacingMug, "placing mug", "step 5/9: placing mug"},
		{drinkPhases, stepBrewing, "brewing lungo", "step 6/9: brewing lungo"},
		{drinkPhases, stepServing, "serving cup", "step 6b/9: serving cup"},
		{drinkPhases, stepAddingHotWater, "adding hot water", "step 6c/9: adding hot water"},
		{drinkPhases, stepCleaning, "cleaning portafilter", "post: cleaning portafilter"},
		{drinkPhases, stepFinishingUp, "moving to home pose", "step 9/9: moving to home pose"},
		{hotWaterPhases, stepLockingPortafilter, "locking empty portafilter", "step 1/8: locking empty portafilter"},
		{hotWaterPhases, stepAddingHotWater, "adding hot water", "step 4/8: adding hot water"},
		{hotWaterPhases, stepFinishingUp, "moving to home pose", "step 8/8: moving to home pose"},
		{hotChocolatePhases, stepAddingChocolate, "adding chocolate", "step 4/9: adding chocolate"},
		{hotChocolatePhases, stepAddingHotWater, "adding hot water", "step 5/9: adding hot water"},
	} {
		if got := tc.plan.progress(tc.step, tc.detail); got != tc.want {
			t.Errorf("progress(%q) = %q, want %q", tc.step, got, tc.want)
		}
	}
}
