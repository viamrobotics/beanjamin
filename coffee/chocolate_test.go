package coffee

import (
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func TestChocolateLeverSideSurvivesRestart(t *testing.T) {
	t.Setenv("VIAM_MODULE_DATA", t.TempDir())
	logger := logging.NewTestLogger(t)

	lever := newPersistedUint(logger, frameChocolateLever, chocolateLeverFile)
	if got := storedLeverSide(lever.get()); got != leverLeft {
		t.Fatalf("a lever never pushed stands %v, want left", got)
	}
	lever.set(logger, leverRight.stored())

	reloaded := newPersistedUint(logger, frameChocolateLever, chocolateLeverFile)
	stands := storedLeverSide(reloaded.get())
	if stands != leverRight {
		t.Fatalf("after a restart the lever stands %v, want right", stands)
	}
	if next := stands.other(); next != leverLeft {
		t.Errorf("the next push goes %v, want left", next)
	}
}

func TestLeverSidePoses(t *testing.T) {
	for side, want := range map[leverSide][2]string{
		leverLeft:  {"chocolate_lever_left_approach", "chocolate_lever_left"},
		leverRight: {"chocolate_lever_right_approach", "chocolate_lever_right"},
	} {
		if got := side.approachPose(); got != want[0] {
			t.Errorf("%v approach = %q, want %q", side, got, want[0])
		}
		if got := side.leverPose(); got != want[1] {
			t.Errorf("%v lever = %q, want %q", side, got, want[1])
		}
		if got := storedLeverSide(side.stored()); got != side {
			t.Errorf("%v round-trips through storage as %v", side, got)
		}
	}
}

func TestCheckChocolateFrames(t *testing.T) {
	fs := referenceframe.NewEmptyFrameSystem("test")
	if err := checkChocolateFrames(fs); err == nil {
		t.Fatal("missing dispenser frames should be an error")
	}
	for _, name := range []string{frameChocolateStation, frameChocolateDispenser, frameChocolateLever} {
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

func TestComputeArcPoses(t *testing.T) {
	yawed := func(x, y, z, yawDeg float64) spatialmath.Pose {
		return spatialmath.NewPose(r3.Vector{X: x, Y: y, Z: z}, &spatialmath.OrientationVectorDegrees{OZ: -1, Theta: yawDeg})
	}
	center := r3.Vector{X: 10, Y: 20, Z: 0}

	t.Run("quarter turn stays on the circle", func(t *testing.T) {
		from, to := yawed(110, 20, 50, 0), yawed(10, 120, 50, 90)
		poses, err := computeArcPoses(from, to, center, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(poses) != 30 {
			t.Errorf("%d waypoints for 90° at 3°/step, want 30", len(poses))
		}
		for i, p := range poses {
			pt := p.Point()
			if r := math.Hypot(pt.X-center.X, pt.Y-center.Y); math.Abs(r-100) > 1e-6 {
				t.Errorf("waypoint %d is %.3f mm from the axis, want 100", i, r)
			}
			if math.Abs(pt.Z-50) > 1e-6 {
				t.Errorf("waypoint %d at z=%.3f, want 50", i, pt.Z)
			}
		}
		if !spatialmath.PoseAlmostEqual(poses[len(poses)-1], to) {
			t.Errorf("last waypoint %v, want the arc's end %v", poses[len(poses)-1], to)
		}
		mid := poses[14].Point()
		if ang := math.Atan2(mid.Y-center.Y, mid.X-center.X) * 180 / math.Pi; math.Abs(ang-45) > 1e-6 {
			t.Errorf("midway waypoint at %.2f° around the axis, want 45°", ang)
		}
	})

	t.Run("takes the shorter way across ±180°", func(t *testing.T) {
		rad := func(deg float64) (float64, float64) {
			return center.X + 100*math.Cos(deg*math.Pi/180), center.Y + 100*math.Sin(deg*math.Pi/180)
		}
		ax, ay := rad(170)
		bx, by := rad(-170)
		poses, err := computeArcPoses(yawed(ax, ay, 50, 0), yawed(bx, by, 50, 0), center, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(poses) != 7 {
			t.Errorf("%d waypoints, want 7 for the 20° way round", len(poses))
		}
		for i, p := range poses {
			if p.Point().X > center.X {
				t.Errorf("waypoint %d swung round the long way: %v", i, p.Point())
			}
		}
	})

	for name, to := range map[string]spatialmath.Pose{
		"ends at different heights": yawed(10, 120, 55, 90),
		"ends off one circle":       yawed(10, 130, 50, 90),
		"end on the axis":           yawed(10, 20, 50, 90),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := computeArcPoses(yawed(110, 20, 50, 0), to, center, 3); err == nil {
				t.Error("want an error")
			}
		})
	}
}
