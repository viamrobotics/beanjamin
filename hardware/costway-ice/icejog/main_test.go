package main

import (
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/spatialmath"
	"google.golang.org/protobuf/types/known/structpb"
)

func pointing(o spatialmath.Orientation) r3.Vector {
	ov := o.OrientationVectorDegrees()
	return r3.Vector{X: ov.OX, Y: ov.OY, Z: ov.OZ}.Normalize()
}

func TestRotateDirections(t *testing.T) {
	// Claws pointing at the ice maker (world -Y), level.
	start := &spatialmath.OrientationVectorDegrees{OY: -1}
	dir := pointing(start)
	horizontal := dir.Cross(r3.Vector{Z: 1}).Normalize()

	down := pointing(rotate(start, horizontal, -30))
	if want := -math.Sin(math.Pi / 6); math.Abs(down.Z-want) > 1e-6 {
		t.Errorf("tilt down 30: pointing z = %.3f, want %.3f", down.Z, want)
	}

	left := pointing(rotate(start, r3.Vector{Z: 1}, 90))
	if math.Abs(left.X-1) > 1e-6 {
		t.Errorf("turn left 90 from -Y: pointing %v, want +X (CCW seen from above)", left)
	}

	rolled := rotate(start, dir, 20)
	if got := pointing(rolled); got.Sub(dir).Norm() > 1e-6 {
		t.Errorf("roll changed the pointing direction: %v", got)
	}
	if d := rolled.OrientationVectorDegrees().Theta - start.Theta; math.Abs(math.Abs(d)-20) > 1e-6 {
		t.Errorf("roll 20: theta changed by %.3f", d)
	}
}

func TestPathCheck(t *testing.T) {
	deg := math.Pi / 180
	ok := [][]float64{{0, 0, 0, 0, 0, 0}, {10 * deg, 5 * deg, 0, 40 * deg, 0, -60 * deg}}
	if _, err := pathCheck(ok); err != nil {
		t.Errorf("small path refused: %v", err)
	}
	// The move that crashed: home to the ice maker in one swing.
	crash := [][]float64{
		{0.1932, -0.4387, -0.4684, 4.8315, 1.7224, 2.2429},
		{-2.6255, 0.4900, -0.8216, -3.7885, 1.3036, 3.3391},
	}
	if _, err := pathCheck(crash); err == nil {
		t.Error("the crashing base swing was allowed")
	}
	// A path that wanders out and back is judged by its furthest waypoint.
	wander := [][]float64{{0, 0, 0, 0, 0, 0}, {0, 0, 0, 100 * deg, 0, 0}, {0, 0, 0, 0, 0, 0}}
	if _, err := pathCheck(wander); err == nil {
		t.Error("a 100 degree wrist excursion was allowed")
	}
}

func TestGlassLinkIsUprightCentredOnGrip(t *testing.T) {
	grip := spatialmath.NewPose(r3.Vector{X: -507, Y: -570, Z: 120},
		&spatialmath.OrientationVectorDegrees{OX: -0.42, OY: -0.91})
	link, err := glassLink(grip, 78, 165)
	if err != nil {
		t.Fatal(err)
	}
	if link.Parent() != gripPoint {
		t.Fatalf("parent %q", link.Parent())
	}
	world := spatialmath.Compose(grip, link.Pose())
	if world.Point().Sub(grip.Point()).Norm() > 1e-6 {
		t.Errorf("glass centre %v, want the grip point %v", world.Point(), grip.Point())
	}
	up := world.Orientation().OrientationVectorRadians()
	if math.Abs(up.OZ-1) > 1e-6 {
		t.Errorf("glass axis %v, want world up", up)
	}
}

func TestToWireRoundTrip(t *testing.T) {
	traj := motionplan.Trajectory{{"arm": {0.1, 0.2}, "gripper": {}}}
	w := toWire(traj)
	m, ok := w[0].(map[string]any)
	if !ok {
		t.Fatalf("%T", w[0])
	}
	if v := m["arm"].([]any)[1].(float64); v != 0.2 {
		t.Errorf("arm[1] = %v", v)
	}
	if _, err := structpb.NewList(w); err != nil {
		t.Errorf("not wire-safe: %v", err)
	}
}

func TestPoseValueRoundTrip(t *testing.T) {
	p := spatialmath.NewPose(r3.Vector{X: -509, Y: -420, Z: 380},
		&spatialmath.OrientationVectorDegrees{OY: -0.866, OZ: -0.5, Theta: -90})
	back := fromValue(toValue(p))
	if !spatialmath.PoseAlmostEqualEps(p, back, 0.1) {
		t.Errorf("round trip: %v -> %v", p, back)
	}
}
