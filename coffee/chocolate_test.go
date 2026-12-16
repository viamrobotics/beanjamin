package coffee

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func TestChocolateLeverStands(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		readings map[string]any
		want     leverSide
	}{
		{"never pushed", map[string]any{"water_used": float64(3)}, leverLeft},
		{"pushed left", map[string]any{chocolateLeverRightKey: float64(0)}, leverLeft},
		{"pushed right", map[string]any{chocolateLeverRightKey: float64(1)}, leverRight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestCoffee(t, nil)
			s.usageSensor = newFakeUsageSensor(tc.readings)
			got, err := s.chocolateLeverStands(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("lever stands %v, want %v", got, tc.want)
			}
			if next := got.other(); next == got {
				t.Errorf("the next push goes %v, the side the lever already stands on", next)
			}
		})
	}

	s, _ := newTestCoffee(t, nil)
	s.usageSensor = newFakeUsageSensor(map[string]any{chocolateLeverRightKey: "right"})
	if _, err := s.chocolateLeverStands(ctx); err == nil {
		t.Error("a non-numeric side should be an error, not a guess")
	}
	f := newFakeUsageSensor(nil)
	f.readErr = errors.New("offline")
	s.usageSensor = f
	if _, err := s.chocolateLeverStands(ctx); err == nil {
		t.Error("an unreadable usage sensor should be an error, not a guess")
	}
}

func TestLeverSidePoses(t *testing.T) {
	for side, want := range map[leverSide][3]any{
		leverLeft:  {"chocolate_lever_left_approach", "chocolate_lever_left", float64(0)},
		leverRight: {"chocolate_lever_right_approach", "chocolate_lever_right", float64(1)},
	} {
		if got := side.approachPose(); got != want[0] {
			t.Errorf("%v approach = %q, want %q", side, got, want[0])
		}
		if got := side.pushPose(); got != want[1] {
			t.Errorf("%v push = %q, want %q", side, got, want[1])
		}
		if got := side.reading(); got != want[2] {
			t.Errorf("%v reading = %v, want %v", side, got, want[2])
		}
	}
}

func TestCheckChocolateFrames(t *testing.T) {
	fs := referenceframe.NewEmptyFrameSystem("test")
	if err := checkChocolateFrames(fs); err == nil {
		t.Fatal("missing dispenser frames should be an error")
	}
	for _, name := range []string{frameChocolateDispenser, frameChocolateLever} {
		f, err := referenceframe.NewStaticFrame(name, spatialmath.NewZeroPose())
		if err != nil {
			t.Fatal(err)
		}
		if err := fs.AddFrame(f, fs.World()); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkChocolateFrames(fs); err != nil {
		t.Errorf("both frames present: %v", err)
	}
}

func TestHotChocolateRequiredPoses(t *testing.T) {
	chocolatePoses := []string{
		clawPoseMugChocolateApproach, clawPoseMugReadyForChocolate,
		"chocolate_lever_left_approach", "chocolate_lever_left",
		"chocolate_lever_right_approach", "chocolate_lever_right",
	}
	mug := (&beanjaminCoffee{cfg: &Config{CanServeMugDrinks: true}}).requiredPoses()
	chocolate := (&beanjaminCoffee{cfg: &Config{CanServeMugDrinks: true, CanServeHotChocolate: true}}).requiredPoses()
	for _, name := range chocolatePoses {
		if hasPose(mug, name) {
			t.Errorf("mug drinks alone should not require %q", name)
		}
		if !hasPose(chocolate, name) {
			t.Errorf("can_serve_hot_chocolate should require %q", name)
		}
	}
}
