package coffee

import (
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func TestEmptyCupAreaPrefersDirtyContainerArea(t *testing.T) {
	s := sceneCoffee(t)
	s.servingSlot = &persistedUint{}
	s.dirtyContainerSlot = &persistedUint{}

	if got := s.emptyCupArea(); got.frame != servingAreaFrameName || got.slots != s.servingSlot {
		t.Fatalf("without a dirty-container area: got %q, want %q with the serving counter", got.frame, servingAreaFrameName)
	}

	for _, name := range []string{dirtyContainerAreaFrameName, dirtyContainerAreaOriginFrameName} {
		t.Run(name, func(t *testing.T) {
			s := sceneCoffee(t)
			s.servingSlot = &persistedUint{}
			s.dirtyContainerSlot = &persistedUint{}
			frame, err := referenceframe.NewStaticFrame(name, spatialmath.NewZeroPose())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.editScene(func(sc *sceneState) error { return sc.fs.AddFrame(frame, sc.fs.World()) }); err != nil {
				t.Fatal(err)
			}
			got := s.emptyCupArea()
			if got.frame != dirtyContainerAreaFrameName || got.shieldFrame != dirtyContainerAreaShieldFrameName || got.slots != s.dirtyContainerSlot {
				t.Fatalf("got area %+v, want the dirty-container area with its own counter", got)
			}
		})
	}
}

func vecAlmostEqual(a, b r3.Vector, eps float64) bool {
	return math.Abs(a.X-b.X) < eps && math.Abs(a.Y-b.Y) < eps && math.Abs(a.Z-b.Z) < eps
}

func TestServingAreaDropZOffset(t *testing.T) {
	fs := clawsStaticFS(t, spatialmath.NewZeroPose())
	s := heldGeomService(t, fs)

	if got := s.servingAreaDropZOffset(); got != shelfDropZOffsetMm {
		t.Fatalf("fallback offset = %g, want %g", got, shelfDropZOffsetMm)
	}

	addHeldItem(t, s, testBox(t, spatialmath.NewZeroPose()))
	if got := s.servingAreaDropZOffset(); math.Abs(got-40) > 1e-6 {
		t.Fatalf("height-derived offset = %g, want 40", got)
	}
}

func holdLabeled(t *testing.T, s *beanjaminCoffee, label string) {
	t.Helper()
	box, err := spatialmath.NewBox(spatialmath.NewZeroPose(), r3.Vector{X: 40, Y: 40, Z: 80}, label)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	if err := s.editScene(func(sc *sceneState) error { return sc.addHeldItemFrame([]spatialmath.Geometry{box}) }); err != nil {
		t.Fatalf("addHeldItemFrame: %v", err)
	}
}

func TestDropZOffsetForMug(t *testing.T) {
	s := heldGeomService(t, clawsStaticFS(t, spatialmath.NewZeroPose()))
	s.cfg.MugDimensions = &ContainerDimensions{HeightMm: 97}
	s.cfg.MugGrabRelativePose = &RelativePose{Z: 5}
	holdLabeled(t, s, pickupLabelMug)
	if got := s.servingAreaDropZOffset(); got != 40 {
		t.Fatalf("mug drop offset = %g, want the held half-height 40", got)
	}
}
