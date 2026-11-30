package coffee

import (
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/spatialmath"
)

func TestComputePivotPoses_StepCount(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 0},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 45},
	)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, 5)

	if len(poses) != 10 {
		t.Errorf("expected 10 poses (9 steps + start), got %d", len(poses))
	}
}

func TestComputePivotPoses_TranslationDrivesStepCount(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 0},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 360},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 10},
	)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, 5)

	if len(poses) != 13 {
		t.Errorf("expected 13 poses (12 steps + start), got %d", len(poses))
	}
}

func TestComputePivotPoses_TranslatesInLockstepWithRotation(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 0, Y: 0, Z: 100},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 0, Y: 0, Z: 140},
		&spatialmath.OrientationVectorDegrees{OX: 1, OY: 0, OZ: 0},
	)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, 5)

	totalDeg := math.Abs(spatialmath.OrientationBetween(start.Orientation(), end.Orientation()).AxisAngles().Theta) * 180 / math.Pi
	for i, p := range poses {
		rotFrac := math.Abs(spatialmath.OrientationBetween(start.Orientation(), p.Orientation()).AxisAngles().Theta) * 180 / math.Pi / totalDeg
		liftFrac := (p.Point().Z - 100) / 40
		if math.Abs(rotFrac-liftFrac) > 1e-3 {
			t.Errorf("waypoint %d: %.3f of the tilt but %.3f of the lift", i, rotFrac, liftFrac)
		}
		if math.Hypot(p.Point().X, p.Point().Y) > 1e-6 {
			t.Errorf("waypoint %d left the straight line: %v", i, p.Point())
		}
	}
}

func TestPivotSeedPoint(t *testing.T) {
	start := r3.Vector{X: 0, Y: 0, Z: 100}
	end := r3.Vector{X: 0, Y: 0, Z: 140}
	tests := []struct {
		name     string
		start    r3.Vector
		end      r3.Vector
		actual   r3.Vector
		wantSeed r3.Vector
		wantDist float64
	}{
		{"on start", start, end, start, start, 0},
		{"partway along the line", end, start, r3.Vector{X: 0, Y: 0, Z: 125}, r3.Vector{X: 0, Y: 0, Z: 125}, 0},
		{"beside the line", start, end, r3.Vector{X: 1.5, Y: 0, Z: 110}, r3.Vector{X: 0, Y: 0, Z: 110}, 1.5},
		{"before start clamps to start", start, end, r3.Vector{X: 0, Y: 0, Z: 97}, start, 3},
		{"past end clamps to end", start, end, r3.Vector{X: 0, Y: 0, Z: 150}, end, 10},
		{"fixed point", start, start, r3.Vector{X: 0, Y: 1, Z: 100}, start, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seed, dist := pivotSeedPoint(tt.start, tt.end, tt.actual)
			if seed.Sub(tt.wantSeed).Norm() > 1e-9 {
				t.Errorf("seed = %v, want %v", seed, tt.wantSeed)
			}
			if math.Abs(dist-tt.wantDist) > 1e-9 {
				t.Errorf("dist = %.4f, want %.4f", dist, tt.wantDist)
			}
		})
	}
}

func TestComputePivotPoses_Endpoints(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 10, Y: 20, Z: 30},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 0},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 50, Y: 60, Z: 70},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 30},
	)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, 5)

	first := poses[0]
	if dist := first.Point().Sub(start.Point()).Norm(); dist > 0.01 {
		t.Errorf("first pose position differs from start by %.4f mm", dist)
	}

	last := poses[len(poses)-1]
	if dist := last.Point().Sub(end.Point()).Norm(); dist > 0.01 {
		t.Errorf("last pose position differs from end by %.4f mm", dist)
	}

	diff := spatialmath.OrientationBetween(last.Orientation(), end.Orientation())
	angleDeg := diff.AxisAngles().Theta * 180.0 / math.Pi
	if angleDeg > 0.1 {
		t.Errorf("last pose orientation differs from end by %.4f°", angleDeg)
	}
}

func TestComputePivotPoses_MonotonicRotation(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 0},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 45},
	)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, 5)

	prevAngle := 0.0
	for i := 1; i < len(poses); i++ {
		diff := spatialmath.OrientationBetween(start.Orientation(), poses[i].Orientation())
		angle := diff.AxisAngles().Theta * 180.0 / math.Pi
		if angle < prevAngle-0.01 {
			t.Errorf("rotation not monotonic at step %d: %.4f° < previous %.4f°", i, angle, prevAngle)
		}
		prevAngle = angle
	}

	if math.Abs(prevAngle-45.0) > 0.1 {
		t.Errorf("final rotation angle %.4f° differs from expected 45°", prevAngle)
	}
}

func TestComputePivotPoses_OrientationVectorChange(t *testing.T) {
	start := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 20},
	)
	end := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 200, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 1, OZ: 0, Theta: 20},
	)

	diff := spatialmath.OrientationBetween(start.Orientation(), end.Orientation())
	totalDeg := diff.AxisAngles().Theta * 180.0 / math.Pi
	degreesPerStep := 5.0
	expectedSteps := int(math.Round(totalDeg / degreesPerStep))
	t.Logf("OV change with fixed Theta=20°: total rotation = %.2f°, expected %d steps", totalDeg, expectedSteps)

	poses := computePivotPoses(logging.NewTestLogger(t), start, end, degreesPerStep)

	if len(poses) != expectedSteps+1 {
		t.Errorf("expected %d poses (%d steps + start), got %d", expectedSteps+1, expectedSteps, len(poses))
	}

	if dist := poses[0].Point().Sub(start.Point()).Norm(); dist > 0.01 {
		t.Errorf("first pose position differs from start by %.4f mm", dist)
	}

	lastDiff := spatialmath.OrientationBetween(poses[len(poses)-1].Orientation(), end.Orientation())
	lastAngle := lastDiff.AxisAngles().Theta * 180.0 / math.Pi
	if lastAngle > 0.1 {
		t.Errorf("last pose orientation differs from end by %.4f°", lastAngle)
	}

	prevAngle := 0.0
	for i := 1; i < len(poses); i++ {
		d := spatialmath.OrientationBetween(start.Orientation(), poses[i].Orientation())
		angle := d.AxisAngles().Theta * 180.0 / math.Pi
		if angle < prevAngle-0.01 {
			t.Errorf("rotation not monotonic at step %d: %.4f° < previous %.4f°", i, angle, prevAngle)
		}
		prevAngle = angle
	}

	if math.Abs(prevAngle-totalDeg) > 0.1 {
		t.Errorf("final rotation angle %.4f° differs from expected %.4f°", prevAngle, totalDeg)
	}
}

func TestComputePivotPoses_NegativeAxisAngle(t *testing.T) {
	start := spatialmath.NewPoseFromOrientation(
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 1, OZ: 0, Theta: -180},
	)
	end := spatialmath.NewPoseFromOrientation(
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: -0.3, OZ: -1, Theta: 0},
	)

	rawTheta := spatialmath.OrientationBetween(start.Orientation(), end.Orientation()).AxisAngles().Theta
	if rawTheta >= 0 {
		t.Fatalf("test premise broken: expected a negative raw AxisAngles().Theta, got %.4f rad", rawTheta)
	}

	const degreesPerStep = 5.0
	expectedSteps := int(math.Round(math.Abs(rawTheta) * 180.0 / math.Pi / degreesPerStep))

	for _, tc := range []struct {
		name       string
		start, end spatialmath.Pose
	}{
		{"pour", start, end},
		{"upright-return", end, start},
	} {
		poses := computePivotPoses(logging.NewTestLogger(t), tc.start, tc.end, degreesPerStep)
		if len(poses) < 3 {
			t.Errorf("%s: pivot degenerated to %d poses (%d waypoints); expected ~%d steps",
				tc.name, len(poses), len(poses)-1, expectedSteps)
		}
		if len(poses) != expectedSteps+1 {
			t.Errorf("%s: expected %d poses (%d steps + start), got %d", tc.name, expectedSteps+1, expectedSteps, len(poses))
		}
	}
}

func angleBetweenDegs(a, b spatialmath.Orientation) float64 {
	return math.Abs(spatialmath.OrientationBetween(a, b).AxisAngles().Theta) * 180 / math.Pi
}

func TestPivotOvershootPose_ContinuesPastEnd(t *testing.T) {
	pt := r3.Vector{X: 100, Y: 200, Z: 300}
	start := spatialmath.NewPose(pt, &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 0})
	end := spatialmath.NewPose(pt, &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 30})

	over, err := pivotOvershootPose(start, end, 8)
	if err != nil {
		t.Fatalf("pivotOvershootPose: %v", err)
	}

	if got := angleBetweenDegs(start.Orientation(), over.Orientation()); math.Abs(got-38) > 0.01 {
		t.Errorf("start→overshoot = %.3f°, want 38", got)
	}
	if got := angleBetweenDegs(end.Orientation(), over.Orientation()); math.Abs(got-8) > 0.01 {
		t.Errorf("end→overshoot = %.3f°, want 8", got)
	}
	if d := over.Point().Sub(pt).Norm(); d > 1e-9 {
		t.Errorf("overshoot moved the pivot point by %.6f mm, want 0", d)
	}
}

func TestPivotOvershootPose_NegativeAxisAngle(t *testing.T) {
	start := spatialmath.NewPoseFromOrientation(
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 1, OZ: 0, Theta: -180},
	)
	end := spatialmath.NewPoseFromOrientation(
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: -0.3, OZ: -1, Theta: 0},
	)

	rawTheta := spatialmath.OrientationBetween(start.Orientation(), end.Orientation()).AxisAngles().Theta
	if rawTheta >= 0 {
		t.Fatalf("test premise broken: expected a negative raw AxisAngles().Theta, got %.4f rad", rawTheta)
	}
	totalDegs := math.Abs(rawTheta) * 180 / math.Pi

	over, err := pivotOvershootPose(start, end, 8)
	if err != nil {
		t.Fatalf("pivotOvershootPose: %v", err)
	}

	if got := angleBetweenDegs(start.Orientation(), over.Orientation()); math.Abs(got-(totalDegs+8)) > 0.01 {
		t.Errorf("start→overshoot = %.3f°, want %.3f (overshoot rotated back toward the start)", got, totalDegs+8)
	}
	if got := angleBetweenDegs(end.Orientation(), over.Orientation()); math.Abs(got-8) > 0.01 {
		t.Errorf("end→overshoot = %.3f°, want 8", got)
	}
}

func TestPivotOvershootPose_DegenerateRotation(t *testing.T) {
	pt := r3.Vector{X: 100, Y: 200, Z: 300}
	pose := spatialmath.NewPose(pt, &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 0})

	if _, err := pivotOvershootPose(pose, pose, 8); err == nil {
		t.Error("expected an error for a zero-rotation pivot, got nil")
	}
}

func TestPivotOvershootPose_ArcGoesPastAndBack(t *testing.T) {
	pt := r3.Vector{X: 100, Y: 200, Z: 300}
	start := spatialmath.NewPose(pt, &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 0})
	end := spatialmath.NewPose(pt, &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 30})

	over, err := pivotOvershootPose(start, end, 8)
	if err != nil {
		t.Fatalf("pivotOvershootPose: %v", err)
	}

	logger := logging.NewTestLogger(t)
	var poses []spatialmath.Pose
	segStart := start
	for _, target := range []spatialmath.Pose{over, end} {
		seg := computePivotPoses(logger, segStart, target, 5)
		poses = append(poses, seg[1:]...)
		segStart = target
	}

	var maxDegs float64
	for _, p := range poses {
		if d := angleBetweenDegs(start.Orientation(), p.Orientation()); d > maxDegs {
			maxDegs = d
		}
	}
	if math.Abs(maxDegs-38) > 0.01 {
		t.Errorf("arc peaked at %.3f° from start, want 38", maxDegs)
	}
	last := poses[len(poses)-1]
	if d := angleBetweenDegs(end.Orientation(), last.Orientation()); d > 0.01 {
		t.Errorf("arc ended %.3f° off the goal, want 0", d)
	}
}
