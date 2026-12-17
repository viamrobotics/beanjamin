package geom

import (
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/spatialmath"
)

func TestRackGrabsRowByRowLeftToRight(t *testing.T) {
	grip := &spatialmath.OrientationVectorDegrees{OX: 0.96, OZ: -0.28, Theta: 92.8}
	first := spatialmath.NewPose(r3.Vector{X: -95, Y: 201, Z: 75}, grip)
	got := RackGrabs(first, 2, 4, 134, 187)
	want := []r3.Vector{
		{X: -95, Y: 201, Z: 75}, {X: -95, Y: 67, Z: 75}, {X: -95, Y: -67, Z: 75}, {X: -95, Y: -201, Z: 75},
		{X: -95, Y: 201, Z: -112}, {X: -95, Y: 67, Z: -112}, {X: -95, Y: -67, Z: -112}, {X: -95, Y: -201, Z: -112},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d grabs, want %d", len(got), len(want))
	}
	for i := range want {
		if d := got[i].Point().Sub(want[i]).Norm(); d > 1e-9 {
			t.Errorf("hook %d at %+v, want %+v", i+1, got[i].Point(), want[i])
		}
		if !spatialmath.OrientationAlmostEqual(got[i].Orientation(), grip) {
			t.Errorf("hook %d turned %v, want the first grab's %v", i+1, got[i].Orientation(), grip)
		}
	}
}

func TestUnhookRetreatWaypoints(t *testing.T) {
	grab := r3.Vector{X: -95, Y: 67, Z: 75}
	got := UnhookRetreat(grab, 7, 33, 42, 120)
	want := []r3.Vector{
		{X: -95, Y: 67, Z: 82},
		{X: -119.524, Y: 67, Z: 104.081}, // 33 mm at 42°: 24.524 back, 22.081 up
		{X: -215, Y: 67, Z: 104.081},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d waypoints, want %d", len(got), len(want))
	}
	for i := range want {
		if d := got[i].Sub(want[i]).Norm(); d > 1e-3 {
			t.Errorf("waypoint %d = %+v, want %+v", i+1, got[i], want[i])
		}
	}

	if got := UnhookRetreat(grab, 7, 33, 42, 20); len(got) != 2 {
		t.Errorf("approach 20 mm in front: got %d waypoints, want 2 (no level leg)", len(got))
	}
}
