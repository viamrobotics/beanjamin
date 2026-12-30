package coffee

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"

	"beanjamin/coffee/order"
)

func smallBall(t *testing.T, label string) spatialmath.Geometry {
	t.Helper()
	g, err := spatialmath.NewSphere(spatialmath.NewZeroPose(), 1, label)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// giveClawsAShape replaces the claws with ones that have a geometry, which a
// frame named in an allowed collision must have.
func giveClawsAShape(t *testing.T, fs *referenceframe.FrameSystem) {
	t.Helper()
	parent, err := fs.Parent(fs.Frame(componentClaws))
	if err != nil {
		t.Fatal(err)
	}
	fs.RemoveFrame(fs.Frame(componentClaws))
	claws, err := referenceframe.NewStaticFrameWithGeometry(componentClaws, spatialmath.NewZeroPose(), smallBall(t, componentClaws))
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.AddFrame(claws, parent); err != nil {
		t.Fatal(err)
	}
	addGripPoint(t, fs)
}

// addDoorAt hangs a door with its handle ball at the given world point.
func addDoorAt(t *testing.T, fs *referenceframe.FrameSystem, ball r3.Vector) {
	t.Helper()
	arm := r3.Vector{Y: -300}
	parent := fs.World()
	for _, f := range []struct {
		name  string
		at    r3.Vector
		shape spatialmath.Geometry
	}{
		{name: originFrameName(frameFridgeDoor), at: ball.Sub(arm)},
		{name: frameFridgeDoor},
		{name: frameFridgeHandleBall, at: arm, shape: smallBall(t, frameFridgeHandleBall)},
	} {
		frame, err := referenceframe.NewStaticFrameWithGeometry(f.name, spatialmath.NewPoseFromPoint(f.at), f.shape)
		if err != nil {
			t.Fatal(err)
		}
		if err := fs.AddFrame(frame, parent); err != nil {
			t.Fatal(err)
		}
		parent = frame
	}
}

func TestDoorSweepNeedsAGripOnTheHandle(t *testing.T) {
	const openDegs = 10.0
	for _, tc := range []struct {
		name      string
		closedPos float64
		wantErr   error
		wantDegs  float64
	}{
		{name: "handle gripped", closedPos: 510, wantDegs: openDegs},
		{name: "handle missed", closedPos: 357, wantErr: errGripMissed, wantDegs: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, end := chunkCoffee(t)
			s.queue = order.NewQueue()
			s.cfg.FakeMode = true
			fs := s.scene().fs
			giveClawsAShape(t, fs)
			grip, err := toWorld(fs, referenceframe.FrameSystemInputs{"arm": chunkArmA}, gripPoint, spatialmath.NewZeroPose())
			if err != nil {
				t.Fatal(err)
			}
			addDoorAt(t, fs, grip.Point())
			ov := grip.Orientation().OrientationVectorDegrees()
			back := spatialmath.Compose(grip, spatialmath.NewPoseFromPoint(r3.Vector{Z: -10})).Point().Sub(grip.Point())
			s.cfg.DoorOpenAngleDegs = openDegs
			s.cfg.DoorApproachRelativePose = &RelativePose{
				X: back.X, Y: back.Y, Z: back.Z, OX: ov.OX, OY: ov.OY, OZ: ov.OZ, Theta: ov.Theta,
			}

			pos := gripperPositionModeOpenPos
			movesAtGrab := -1
			g := inject.NewGripper("g")
			g.OpenFunc = func(context.Context, map[string]any) error { pos = gripperPositionModeOpenPos; return nil }
			g.GrabFunc = func(context.Context, map[string]any) (bool, error) {
				pos = tc.closedPos
				if movesAtGrab < 0 {
					movesAtGrab = len(f.moves)
				}
				return true, nil
			}
			g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
				return map[string]any{"pos": pos}, nil
			}
			s.gripper = g

			err = s.openDoor(context.Background(), context.Background())
			if endErr := end(); err == nil {
				err = endErr
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("open_door err = %v, want %v", err, tc.wantErr)
			}
			if got := s.settledScene.doorOpenDegs; got != tc.wantDegs {
				t.Errorf("door modeled at %.0f°, want %.0f°", got, tc.wantDegs)
			}
			if moved := len(f.moves) > movesAtGrab; moved != (tc.wantErr == nil) {
				t.Errorf("%d moves by the grab and %d in all", movesAtGrab, len(f.moves))
			}
			if tc.wantErr != nil && pos != gripperPositionModeOpenPos {
				t.Error("a missed grab must leave the jaws open")
			}
		})
	}
}
