package coffee

import (
	"context"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
)

const stagingGripZ = 800.0

func stagingFS(t *testing.T, withTable bool) *referenceframe.FrameSystem {
	t.Helper()
	fs := clawsStaticFS(t, spatialmath.NewPoseFromPoint(r3.Vector{Z: stagingGripZ - gripPointOffsetMm}))
	if !withTable {
		return fs
	}
	table, err := spatialmath.NewBox(spatialmath.NewPoseFromPoint(r3.Vector{Z: 590}), r3.Vector{X: 500, Y: 500, Z: 20}, "table")
	if err != nil {
		t.Fatalf("new table box: %v", err)
	}
	frame, err := referenceframe.NewStaticFrameWithGeometry("table", spatialmath.NewZeroPose(), table)
	if err != nil {
		t.Fatalf("new table frame: %v", err)
	}
	if err := fs.AddFrame(frame, fs.World()); err != nil {
		t.Fatalf("add table frame: %v", err)
	}
	return fs
}

func stagingService(t *testing.T, fs *referenceframe.FrameSystem) *beanjaminCoffee {
	t.Helper()
	s := heldGeomService(t, fs)
	s.arm = &inject.Arm{CurrentInputsFunc: func(context.Context) ([]referenceframe.Input, error) {
		return nil, nil
	}}
	pickupGrasp := testBox(t, spatialmath.NewZeroPose())
	addHeldItem(t, s, pickupGrasp)
	s.scene().cacheHeldGeometry(pickupLabelGlass, []spatialmath.Geometry{pickupGrasp})
	return s
}

func TestStageAndRegrabGlassSeatsOnSurface(t *testing.T) {
	fs := stagingFS(t, true)
	s := stagingService(t, fs)
	inputs := referenceframe.NewZeroInputs(fs)

	if err := stageHeldGlassAt(s, inputs); err != nil {
		t.Fatalf("stageHeldGlass: %v", err)
	}
	if s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) != nil {
		t.Fatalf("the held-item frame must be gone once the glass is staged")
	}
	staged, err := s.scene().stagedGlassGeometry()
	if err != nil {
		t.Fatalf("stagedGlassGeometry: %v", err)
	}
	seatedCenter := r3.Vector{Z: 600 + surfaceRestClearanceMm + 40}
	requireVecEqual(t, staged.Pose().Point(), seatedCenter, 1e-6)

	if err := s.regrabStagedGlass(context.Background()); err != nil {
		t.Fatalf("regrabStagedGlass: %v", err)
	}
	if s.scene().stagedGlassPlaced || s.scene().fs.Frame(stagedGlassFrameName) != nil {
		t.Fatalf("the staged-glass obstacle must be gone once re-grabbed")
	}
	requireVecEqual(t, heldItemWorldCenter(t, s.scene().fs, inputs), seatedCenter, 1e-6)
	requireVecEqual(t, s.scene().cachedHeldGeometry(pickupLabelGlass)[0].Pose().Point(), r3.Vector{Z: seatedCenter.Z - stagingGripZ}, 1e-6)
}

func TestStageGlassWithoutSurfaceStaysPut(t *testing.T) {
	fs := stagingFS(t, false)
	s := stagingService(t, fs)
	if err := stageHeldGlassAt(s, referenceframe.NewZeroInputs(fs)); err != nil {
		t.Fatalf("stageHeldGlass: %v", err)
	}
	staged, err := s.scene().stagedGlassGeometry()
	if err != nil {
		t.Fatalf("stagedGlassGeometry: %v", err)
	}
	requireVecEqual(t, staged.Pose().Point(), r3.Vector{Z: stagingGripZ}, 1e-6)
}

func TestRegrabWithoutStagedGlassUsesCache(t *testing.T) {
	fs := stagingFS(t, false)
	s := stagingService(t, fs)
	s.detachHeldGeometry()
	if err := s.regrabStagedGlass(context.Background()); err != nil {
		t.Fatalf("regrabStagedGlass: %v", err)
	}
	requireVecEqual(t, heldItemWorldCenter(t, s.scene().fs, referenceframe.NewZeroInputs(fs)), r3.Vector{Z: stagingGripZ}, 1e-6)
}
