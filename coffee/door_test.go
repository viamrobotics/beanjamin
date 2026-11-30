package coffee

import (
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

func TestComputeDoorSweep_StepCountAndEndpoints(t *testing.T) {
	got := computeDoorSweep(0, 90, 10)
	if len(got) != 10 {
		t.Fatalf("len = %d, want 10", len(got))
	}
	if got[0] != 0 {
		t.Errorf("first = %v, want 0", got[0])
	}
	if math.Abs(got[len(got)-1]-90) > 1e-9 {
		t.Errorf("last = %v, want 90", got[len(got)-1])
	}
}

func TestComputeDoorSweep_Monotonic(t *testing.T) {
	got := computeDoorSweep(0, 90, 15)
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Errorf("not increasing at %d: %v then %v", i, got[i-1], got[i])
		}
	}
}

func TestComputeDoorSweep_Reverse(t *testing.T) {
	got := computeDoorSweep(90, 0, 10)
	if got[0] != 90 || math.Abs(got[len(got)-1]) > 1e-9 {
		t.Errorf("reverse sweep endpoints = (%v..%v), want (90..0)", got[0], got[len(got)-1])
	}
}

func buildTestDoorFS(t *testing.T) (*referenceframe.FrameSystem, spatialmath.Pose) {
	t.Helper()

	box, err := spatialmath.NewBox(
		spatialmath.NewPoseFromPoint(r3.Vector{X: 0, Y: -300, Z: 0}),
		r3.Vector{X: 45, Y: 600, Z: 500}, "panel")
	if err != nil {
		t.Fatal(err)
	}
	doorLink := referenceframe.NewLinkInFrame(referenceframe.World,
		spatialmath.NewPoseFromPoint(r3.Vector{X: 500, Y: 0, Z: 0}), "door", box)
	ballLink := referenceframe.NewLinkInFrame("door",
		spatialmath.NewPoseFromPoint(r3.Vector{X: 0, Y: -300, Z: 0}), "ball", nil)

	fs, err := referenceframe.NewFrameSystem("test",
		[]*referenceframe.FrameSystemPart{{FrameConfig: doorLink}, {FrameConfig: ballLink}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := fs.Frame("door_origin").Transform([]referenceframe.Input{})
	if err != nil {
		t.Fatal(err)
	}
	return fs, base
}

func panelWorldCenter(t *testing.T, fs *referenceframe.FrameSystem) r3.Vector {
	t.Helper()
	f := fs.Frame("door_origin")
	if f == nil {
		t.Fatal("door_origin not in frame system")
	}
	g, err := f.Geometries([]referenceframe.Input{})
	if err != nil {
		t.Fatal(err)
	}
	geos := g.Geometries()
	if len(geos) != 1 {
		t.Fatalf("door_origin carries %d geometries, want 1", len(geos))
	}
	tf, err := fs.Transform(referenceframe.NewZeroInputs(fs).ToLinearInputs(),
		referenceframe.NewGeometriesInFrame("door_origin", geos), referenceframe.World)
	if err != nil {
		t.Fatal(err)
	}
	return tf.(*referenceframe.GeometriesInFrame).Geometries()[0].Pose().Point()
}

func worldPoint(t *testing.T, fs *referenceframe.FrameSystem, frame string) r3.Vector {
	t.Helper()
	tf, err := fs.Transform(referenceframe.NewZeroInputs(fs).ToLinearInputs(),
		referenceframe.NewPoseInFrame(frame, spatialmath.NewZeroPose()),
		referenceframe.World)
	if err != nil {
		t.Fatal(err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose().Point()
}

func TestSetDoorTheta_BallSweepsArc(t *testing.T) {
	fs, base := buildTestDoorFS(t)

	if err := setHingeTheta(fs, "door", base, 90); err != nil {
		t.Fatal(err)
	}

	got := worldPoint(t, fs, "ball")
	want := r3.Vector{X: 800, Y: 0, Z: 0}
	if got.Sub(want).Norm() > 0.5 {
		t.Errorf("ball world = %v, want ~%v", got, want)
	}

	if origin := worldPoint(t, fs, "door"); origin.Sub(r3.Vector{X: 500}).Norm() > 0.01 {
		t.Errorf("door origin moved to %v, want (500,0,0)", origin)
	}
}

func TestSetDoorTheta_PanelGeometrySweeps(t *testing.T) {
	fs, base := buildTestDoorFS(t)

	modelGeos, err := fs.Frame("door").Geometries([]referenceframe.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(modelGeos.Geometries()); n != 0 {
		t.Errorf("model frame \"door\" carries %d geometries; the RDK should put them on door_origin", n)
	}

	if before := panelWorldCenter(t, fs); before.Sub(r3.Vector{X: 500, Y: -300, Z: 0}).Norm() > 0.5 {
		t.Fatalf("closed panel center = %v, want ~(500,-300,0)", before)
	}

	if err := setHingeTheta(fs, "door", base, 90); err != nil {
		t.Fatal(err)
	}

	if got := panelWorldCenter(t, fs); got.Sub(r3.Vector{X: 800, Y: 0, Z: 0}).Norm() > 0.5 {
		t.Errorf("panel world center = %v after 90° swing, want ~(800,0,0)", got)
	}
}

func TestSetDoorTheta_CloseSweepReturnsToClosed(t *testing.T) {
	fs, base := buildTestDoorFS(t)
	closedBall := worldPoint(t, fs, "ball")
	closedPanel := panelWorldCenter(t, fs)

	sweep := computeDoorSweep(90, 0, 10)
	for _, theta := range sweep {
		if err := setHingeTheta(fs, "door", base, theta); err != nil {
			t.Fatalf("theta %v: %v", theta, err)
		}
	}

	if closedBall.Sub(r3.Vector{X: 500, Y: -300, Z: 0}).Norm() > 0.5 {
		t.Fatalf("closed ball = %v, want ~(500,-300,0)", closedBall)
	}
	if got := worldPoint(t, fs, "ball"); got.Sub(closedBall).Norm() > 0.5 {
		t.Errorf("ball after close sweep = %v, want closed position %v", got, closedBall)
	}
	if got := panelWorldCenter(t, fs); got.Sub(closedPanel).Norm() > 0.5 {
		t.Errorf("panel after close sweep = %v, want closed position %v", got, closedPanel)
	}
}

func TestRecoverBasePoseFromSweptDoor(t *testing.T) {
	fs, base := buildTestDoorFS(t)
	closedBall := worldPoint(t, fs, "ball")
	closedPanel := panelWorldCenter(t, fs)

	const openDegs = 75
	if err := setHingeTheta(fs, "door", base, openDegs); err != nil {
		t.Fatal(err)
	}
	openBall := worldPoint(t, fs, "ball")
	if openBall.Sub(closedBall).Norm() < 1 {
		t.Fatal("door did not open; the recovery below would be vacuous")
	}

	current, err := fs.Frame("door_origin").Transform([]referenceframe.Input{})
	if err != nil {
		t.Fatal(err)
	}
	recovered := spatialmath.Compose(current, spatialmath.PoseInverse(
		spatialmath.NewPoseFromOrientation(&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: openDegs})))
	if !spatialmath.PoseAlmostEqual(recovered, base) {
		t.Errorf("recovered base = %v, want authored base %v", recovered, base)
	}

	if err := setHingeTheta(fs, "door", recovered, 0); err != nil {
		t.Fatal(err)
	}
	if got := worldPoint(t, fs, "ball"); got.Sub(closedBall).Norm() > 0.5 {
		t.Errorf("ball after close = %v, want %v", got, closedBall)
	}
	if got := panelWorldCenter(t, fs); got.Sub(closedPanel).Norm() > 0.5 {
		t.Errorf("panel after close = %v, want %v", got, closedPanel)
	}
}

func TestGraspTracksBallPointFixedOrientation(t *testing.T) {
	graspOrient := &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 45}

	ballNow := spatialmath.NewPose(
		r3.Vector{X: 100, Y: 0, Z: 0},
		&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 90})

	goalPose := spatialmath.NewPose(ballNow.Point(), graspOrient)

	if goalPose.Point().Sub(ballNow.Point()).Norm() > 0.5 {
		t.Errorf("goal point = %v, want ball point %v", goalPose.Point(), ballNow.Point())
	}
	if !spatialmath.OrientationAlmostEqual(goalPose.Orientation(), graspOrient) {
		t.Errorf("goal orientation = %v, want fixed grasp orientation %v",
			goalPose.Orientation(), graspOrient)
	}
	if spatialmath.OrientationAlmostEqual(goalPose.Orientation(), ballNow.Orientation()) {
		t.Error("goal orientation followed the ball's rotation; it must stay fixed to the grasp")
	}
}

func TestNearestTheta(t *testing.T) {
	inputs := func(v float64) []referenceframe.Input {
		return []referenceframe.Input{v, 2 * v}
	}
	positions := [][]referenceframe.Input{inputs(0), inputs(1), inputs(2), inputs(3)}
	thetaOf := []float64{10, 10, 20, 20}

	for _, tc := range []struct {
		name   string
		actual []referenceframe.Input
		want   float64
	}{
		{"stopped inside the first waypoint", inputs(0.9), 10},
		{"stopped inside the second", inputs(2.1), 20},
		{"ran to the end", inputs(3), 20},
		{"never left the start", inputs(0), 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nearestTheta(tc.actual, positions, thetaOf, -1); got != tc.want {
				t.Errorf("nearestTheta = %v, want %v", got, tc.want)
			}
		})
	}

	if got := nearestTheta(inputs(0), nil, nil, 75); got != 75 {
		t.Errorf("empty trajectory = %v, want fallback 75", got)
	}
}

func TestDoorGetters_Defaults(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}
	if got := s.doorOpenAngleDegs(); got != 90 {
		t.Errorf("doorOpenAngleDegs default = %v, want 90", got)
	}
	if got := s.doorPivotDegreesPerStep(); got != 10 {
		t.Errorf("doorPivotDegreesPerStep default = %v, want 10", got)
	}
}

func TestDoorGetters_Configured(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{DoorOpenAngleDegs: 75, DoorPivotDegreesPerStep: 5}}
	if got := s.doorOpenAngleDegs(); got != 75 {
		t.Errorf("doorOpenAngleDegs = %v, want 75", got)
	}
	if got := s.doorPivotDegreesPerStep(); got != 5 {
		t.Errorf("doorPivotDegreesPerStep = %v, want 5", got)
	}
}

func TestDoorApproachFromBall(t *testing.T) {
	ballPoint := r3.Vector{X: 200, Y: 50, Z: 400}
	rel := &RelativePose{X: 0, Y: -120, Z: 0, OX: 0, OY: 0, OZ: 1, Theta: 30}
	relSpatial := relativePoseToSpatial(rel)

	grasp := spatialmath.NewPose(ballPoint, relSpatial.Orientation())
	if grasp.Point().Sub(ballPoint).Norm() > 0.01 {
		t.Errorf("grasp point = %v, want ball center %v", grasp.Point(), ballPoint)
	}

	approach := geom.PoseRelativeTo(ballPoint, relSpatial)
	wantApproach := r3.Vector{X: 200, Y: -70, Z: 400} // ball + (0,-120,0)
	if approach.Point().Sub(wantApproach).Norm() > 0.01 {
		t.Errorf("approach point = %v, want %v", approach.Point(), wantApproach)
	}
}

func TestDoorGraspFrameName(t *testing.T) {
	if got := (&beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}).doorGraspFrameName(); got != frameFridgeHandleBall {
		t.Errorf("default grasp frame = %q, want %q", got, frameFridgeHandleBall)
	}
	if got := (&beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{DoorGraspFrameName: "custom-knob"}}).doorGraspFrameName(); got != "custom-knob" {
		t.Errorf("configured grasp frame = %q, want custom-knob", got)
	}
}

func TestDoorGraspYawRatio(t *testing.T) {
	if got := (&beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}).doorGraspYawRatio(); got != defaultDoorGraspYawRatio {
		t.Errorf("default yaw ratio = %v, want %v", got, defaultDoorGraspYawRatio)
	}
	for _, want := range []float64{0, -1, 0.5} {
		if got := (&beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{DoorGraspYawRatio: &want}}).doorGraspYawRatio(); got != want {
			t.Errorf("configured yaw ratio = %v, want %v", got, want)
		}
	}
}

func TestYawAboutWorldZ(t *testing.T) {
	base := spatialmath.NewPose(r3.Vector{X: 100}, &spatialmath.OrientationVectorDegrees{OZ: -1})

	if got := yawAboutWorldZ(base, 0); got.Point().Sub(base.Point()).Norm() > 1e-6 {
		t.Errorf("yaw of 0 moved the point to %v", got.Point())
	}

	got := yawAboutWorldZ(base, 90)
	if got.Point().Sub(r3.Vector{Y: 100}).Norm() > 1e-6 {
		t.Errorf("yawed point = %v, want (0,100,0)", got.Point())
	}
	if ov := got.Orientation().OrientationVectorDegrees(); math.Abs(ov.OZ+1) > 1e-6 {
		t.Errorf("yawed OZ = %v, want -1 (still pointing down)", ov.OZ)
	}

	if back := yawAboutWorldZ(base, -90); back.Point().Sub(r3.Vector{Y: -100}).Norm() > 1e-6 {
		t.Errorf("counter-yawed point = %v, want (0,-100,0)", back.Point())
	}
}
