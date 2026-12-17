package coffee

import (
	"context"
	"math"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"

	"beanjamin/coffee/geom"
)

func requireVecEqual(t *testing.T, got, want r3.Vector, tol float64) {
	t.Helper()
	if !vecAlmostEqual(got, want, tol) {
		t.Fatalf("point = %v, want %v (tol %g)", got, want, tol)
	}
}

func heldGeomService(t *testing.T, fs *referenceframe.FrameSystem) *beanjaminCoffee {
	t.Helper()
	return &beanjaminCoffee{
		cfg:          &Config{},
		logger:       logging.NewTestLogger(t),
		settledScene: &sceneState{fs: fs},
	}
}

const gripPointOffsetMm = 25.0

func addGripPoint(t *testing.T, fs *referenceframe.FrameSystem) {
	t.Helper()
	gp, err := referenceframe.NewStaticFrame(gripPoint, spatialmath.NewPoseFromPoint(r3.Vector{Z: gripPointOffsetMm}))
	if err != nil {
		t.Fatalf("new grip-point frame: %v", err)
	}
	if err := fs.AddFrame(gp, fs.Frame(componentClaws)); err != nil {
		t.Fatalf("add grip-point frame: %v", err)
	}
}

func clawsStaticFS(t *testing.T, clawsPose spatialmath.Pose) *referenceframe.FrameSystem {
	t.Helper()
	fs := referenceframe.NewEmptyFrameSystem("test")
	claws, err := referenceframe.NewStaticFrame(componentClaws, clawsPose)
	if err != nil {
		t.Fatalf("new claws frame: %v", err)
	}
	if err := fs.AddFrame(claws, fs.World()); err != nil {
		t.Fatalf("add claws frame: %v", err)
	}
	addGripPoint(t, fs)
	return fs
}

func clawsRevoluteFS(t *testing.T) *referenceframe.FrameSystem {
	t.Helper()
	fs := referenceframe.NewEmptyFrameSystem("test")
	wide := referenceframe.Limit{Min: -2 * math.Pi, Max: 2 * math.Pi}
	j0, err := referenceframe.NewRotationalFrame("j0", spatialmath.R4AA{Theta: 0, RX: 0, RY: 0, RZ: 1}, wide)
	if err != nil {
		t.Fatalf("new j0: %v", err)
	}
	if err := fs.AddFrame(j0, fs.World()); err != nil {
		t.Fatalf("add j0: %v", err)
	}
	claws, err := referenceframe.NewStaticFrame(componentClaws, spatialmath.NewPoseFromPoint(r3.Vector{X: 100}))
	if err != nil {
		t.Fatalf("new claws frame: %v", err)
	}
	if err := fs.AddFrame(claws, j0); err != nil {
		t.Fatalf("add claws frame: %v", err)
	}
	addGripPoint(t, fs)
	return fs
}

func testBox(t *testing.T, pose spatialmath.Pose) spatialmath.Geometry {
	t.Helper()
	box, err := spatialmath.NewBox(pose, r3.Vector{X: 40, Y: 40, Z: 80}, "cup")
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	return box
}

func heldItemWorldCenter(t *testing.T, fs *referenceframe.FrameSystem, inputs referenceframe.FrameSystemInputs) r3.Vector {
	t.Helper()
	all, err := referenceframe.FrameSystemGeometries(fs, inputs)
	if err != nil {
		t.Fatalf("frame system geometries: %v", err)
	}
	gif, ok := all[heldItemFrameName]
	if !ok {
		t.Fatalf("held-item frame has no geometry in frame system")
	}
	geos := gif.Geometries()
	if len(geos) == 0 {
		t.Fatalf("held-item geometry empty")
	}
	return geos[0].Pose().Point()
}

func TestAttachRoundTrip(t *testing.T) {
	clawsPose := spatialmath.NewPose(
		r3.Vector{X: 200, Y: -50, Z: 300},
		&spatialmath.OrientationVectorDegrees{OX: 0, OY: 0, OZ: 1, Theta: 90},
	)
	fs := clawsStaticFS(t, clawsPose)
	s := heldGeomService(t, fs)
	inputs := referenceframe.NewZeroInputs(fs)

	worldCenter := r3.Vector{X: 250, Y: 80, Z: 120}
	worldGeom := testBox(t, spatialmath.NewPoseFromPoint(worldCenter))

	gripperLocal, err := geometryToWorldInverse(fs, inputs, worldGeom)
	if err != nil {
		t.Fatalf("to gripper frame: %v", err)
	}
	addHeldItem(t, s, gripperLocal)

	got := heldItemWorldCenter(t, s.scene().fs, inputs)
	requireVecEqual(t, got, worldCenter, 1e-4)
}

func geometryToWorldInverse(fs *referenceframe.FrameSystem, inputs referenceframe.FrameSystemInputs, worldGeom spatialmath.Geometry) (spatialmath.Geometry, error) {
	tf, err := fs.Transform(
		inputs.ToLinearInputs(),
		referenceframe.NewGeometriesInFrame(referenceframe.World, []spatialmath.Geometry{worldGeom}),
		gripPoint,
	)
	if err != nil {
		return nil, err
	}
	return tf.(*referenceframe.GeometriesInFrame).Geometries()[0], nil
}

func TestHeldItemFrameIsContainerAligned(t *testing.T) {
	headings := []struct {
		toolAxis   r3.Vector
		wantYawDeg float64
	}{
		{r3.Vector{X: 1}, 0},
		{r3.Vector{Y: 1}, 90},
		{r3.Vector{Y: -1}, -90},
		{r3.Vector{X: -0.9478, Y: -0.3188}, -161.41},
	}
	for _, h := range headings {
		for _, yawDeg := range []float64{0, -161.4, 37} {
			clawsPose := spatialmath.NewPose(
				r3.Vector{X: 200, Y: -50, Z: 300},
				&spatialmath.OrientationVectorDegrees{OX: h.toolAxis.X, OY: h.toolAxis.Y, Theta: 30},
			)
			fs := clawsStaticFS(t, clawsPose)
			s := heldGeomService(t, fs)
			inputs := referenceframe.NewZeroInputs(fs)

			yaw := yawDeg * math.Pi / 180
			worldCenter := r3.Vector{X: 250, Y: 80, Z: 120}
			worldBox := testBox(t, spatialmath.NewPose(worldCenter, &spatialmath.OrientationVector{OZ: 1, Theta: yaw}))
			gripperLocal, err := geometryToWorldInverse(fs, inputs, worldBox)
			if err != nil {
				t.Fatalf("to gripper frame: %v", err)
			}
			addHeldItem(t, s, gripperLocal)

			tf, err := s.scene().fs.Transform(inputs.ToLinearInputs(),
				referenceframe.NewPoseInFrame(heldItemFrameName, spatialmath.NewZeroPose()), referenceframe.World)
			if err != nil {
				t.Fatalf("transform held-item to world: %v", err)
			}
			framePose := tf.(*referenceframe.PoseInFrame).Pose()

			want := &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: h.wantYawDeg}
			if !spatialmath.OrientationAlmostEqualEps(framePose.Orientation(), want, 1e-3) {
				t.Errorf("tool %v, box yaw %v°: held-item world orientation = %v, want %v",
					h.toolAxis, yawDeg, framePose.Orientation().OrientationVectorDegrees(), want)
			}
			gripPointWorld := spatialmath.Compose(clawsPose, spatialmath.NewPoseFromPoint(r3.Vector{Z: gripPointOffsetMm})).Point()
			requireVecEqual(t, framePose.Point(), gripPointWorld, 1e-6)
			requireVecEqual(t, heldItemWorldCenter(t, s.scene().fs, inputs), worldCenter, 1e-4)
			worldGeoms, err := referenceframe.FrameSystemGeometries(s.scene().fs, inputs)
			if err != nil {
				t.Fatalf("frame system geometries: %v", err)
			}
			held := worldGeoms[heldItemFrameName].Geometries()[0]
			if !spatialmath.OrientationAlmostEqual(held.Pose().Orientation(), worldBox.Pose().Orientation()) {
				t.Errorf("yaw %v°: held box world orientation = %v, want %v", yawDeg,
					held.Pose().Orientation().OrientationVectorDegrees(), worldBox.Pose().Orientation().OrientationVectorDegrees())
			}
		}
	}
}

func TestHeldItemTracksGripper(t *testing.T) {
	fs := clawsRevoluteFS(t)
	s := heldGeomService(t, fs)

	addHeldItem(t, s, testBox(t, spatialmath.NewZeroPose()))

	at0 := referenceframe.NewZeroInputs(fs)
	requireVecEqual(t, heldItemWorldCenter(t, s.scene().fs, at0), r3.Vector{X: 100, Z: gripPointOffsetMm}, 1e-4)

	at90 := referenceframe.NewZeroInputs(fs)
	at90["j0"] = []referenceframe.Input{math.Pi / 2}
	requireVecEqual(t, heldItemWorldCenter(t, s.scene().fs, at90), r3.Vector{Y: 100, Z: gripPointOffsetMm}, 1e-4)
}

func TestDetachRemovesFrame(t *testing.T) {
	fs := clawsStaticFS(t, spatialmath.NewZeroPose())
	s := heldGeomService(t, fs)
	addHeldItem(t, s, testBox(t, spatialmath.NewZeroPose()))
	if !s.scene().heldItemAttached {
		t.Fatalf("expected heldItemAttached after attach")
	}
	s.detachHeldGeometry()
	if s.scene().heldItemAttached {
		t.Fatalf("expected !heldItemAttached after detach")
	}
	if s.scene().fs.Frame(heldItemFrameName) != nil {
		t.Fatalf("expected held-item frame removed from frame system")
	}
	s.detachHeldGeometry()
}

func TestReattachUsesCache(t *testing.T) {
	fs := clawsStaticFS(t, spatialmath.NewZeroPose())
	s := heldGeomService(t, fs)

	if err := s.reattachGeometry(pickupLabelCup); err != nil {
		t.Fatalf("reattach with empty cache: %v", err)
	}
	if s.scene().heldItemAttached {
		t.Fatalf("reattach must be a no-op when nothing is cached")
	}

	s.scene().cacheHeldGeometry(pickupLabelCup, []spatialmath.Geometry{testBox(t, spatialmath.NewZeroPose())})
	if err := s.reattachGeometry(pickupLabelCup); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	if !s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) == nil {
		t.Fatalf("expected held-item frame present after reattach")
	}
}

func gripPointStaticFS(t *testing.T, gpPose spatialmath.Pose) *referenceframe.FrameSystem {
	t.Helper()
	fs := referenceframe.NewEmptyFrameSystem("test")
	gp, err := referenceframe.NewStaticFrame(gripPoint, gpPose)
	if err != nil {
		t.Fatalf("new grip-point frame: %v", err)
	}
	if err := fs.AddFrame(gp, fs.World()); err != nil {
		t.Fatalf("add grip-point frame: %v", err)
	}
	return fs
}

func TestConfiguredContainerBox(t *testing.T) {
	for _, tc := range []struct {
		name         string
		label        string
		gripPoint    r3.Vector
		dims         *ContainerDimensions
		grab         *RelativePose
		wantCentroid r3.Vector
	}{
		{
			name:         "cup",
			label:        pickupLabelCup,
			gripPoint:    r3.Vector{X: 170, Y: -300, Z: 250},
			dims:         &ContainerDimensions{DiameterMm: 60, HeightMm: 90},
			grab:         &RelativePose{X: 5, Z: -30},
			wantCentroid: r3.Vector{X: 165, Y: -300, Z: 280},
		},
		{
			name:         "glass",
			label:        pickupLabelGlass,
			gripPoint:    r3.Vector{X: 100, Y: -200, Z: 300},
			dims:         &ContainerDimensions{DiameterMm: 75, HeightMm: 140},
			grab:         &RelativePose{X: 10, Z: -40},
			wantCentroid: r3.Vector{X: 90, Y: -200, Z: 340},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := gripPointStaticFS(t, spatialmath.NewPoseFromPoint(tc.gripPoint))
			s := heldGeomService(t, fs)

			box, err := s.scene().containerBox(placement{inputs: referenceframe.NewZeroInputs(fs)}, tc.label, tc.dims, tc.grab)
			if err != nil {
				t.Fatalf("containerBox: %v", err)
			}

			requireVecEqual(t, box.Pose().Point(), tc.wantCentroid, 1e-6)

			dims := box.ToProtobuf().GetBox().GetDimsMm()
			if dims == nil {
				t.Fatalf("expected a box geometry, got %v", box)
			}
			requireVecEqual(t, r3.Vector{X: dims.X, Y: dims.Y, Z: dims.Z},
				r3.Vector{X: tc.dims.DiameterMm, Y: tc.dims.DiameterMm, Z: tc.dims.HeightMm}, 1e-6)
		})
	}
}

func TestCacheRoutingByLabel(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}
	cup := testBox(t, spatialmath.NewZeroPose())
	glass := testBox(t, spatialmath.NewPoseFromPoint(r3.Vector{Z: 10}))
	s.scene().cacheHeldGeometry(pickupLabelCup, []spatialmath.Geometry{cup})
	s.scene().cacheHeldGeometry(pickupLabelGlass, []spatialmath.Geometry{glass})
	if s.scene().cachedHeldGeometry(pickupLabelCup)[0] != cup {
		t.Fatalf("cup cache mismatch")
	}
	if s.scene().cachedHeldGeometry(pickupLabelGlass)[0] != glass {
		t.Fatalf("glass cache mismatch")
	}
}

func TestHeldItemSelfCollisions(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}
	if got := s.scene().heldItemSelfCollisions(); got != nil {
		t.Fatalf("expected nil when not attached, got %v", got)
	}
	s.scene().heldItemAttached = true
	got := s.scene().heldItemSelfCollisions()
	if len(got) != 3 {
		t.Fatalf("expected 3 self-collision pairs, got %d (%v)", len(got), got)
	}
	for _, ac := range got {
		if ac.Frame1 != heldItemFrameName {
			t.Fatalf("expected Frame1=%q, got %q", heldItemFrameName, ac.Frame1)
		}
	}
}

func TestAppendHeldItemCollisions(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}
	base := []AllowedCollision{{Frame1: "a", Frame2: "b"}}

	if got := s.scene().appendHeldItemCollisions(base); len(got) != 1 {
		t.Fatalf("expected passthrough when not attached, got %v", got)
	}

	s.scene().heldItemAttached = true
	got := s.scene().appendHeldItemCollisions(base)
	if len(got) != 4 {
		t.Fatalf("expected 4 pairs, got %d (%v)", len(got), got)
	}
	if len(base) != 1 {
		t.Fatalf("input slice was mutated: %v", base)
	}
}

func TestHeldItemSurfaceCollisions(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}
	pairs := []AllowedCollision{{Frame1: heldItemFrameName, Frame2: "serving-area"}}
	if got := s.scene().heldItemSurfaceCollisions(pairs); got != nil {
		t.Fatalf("expected nil when not attached, got %v", got)
	}
	s.scene().heldItemAttached = true
	if got := s.scene().heldItemSurfaceCollisions(pairs); len(got) != 1 {
		t.Fatalf("expected the pairs when attached, got %v", got)
	}
}

func TestHeldItemHalfHeightMm(t *testing.T) {
	fs := clawsStaticFS(t, spatialmath.NewZeroPose())
	s := heldGeomService(t, fs)

	if _, ok := s.scene().heldItemHalfHeightMm(); ok {
		t.Fatalf("expected ok=false when nothing is attached")
	}

	rotated := spatialmath.NewPose(
		r3.Vector{X: 10, Y: 20, Z: 30},
		&spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 37},
	)
	addHeldItem(t, s, testBox(t, rotated))
	got, ok := s.scene().heldItemHalfHeightMm()
	if !ok {
		t.Fatalf("expected ok=true when attached")
	}
	if math.Abs(got-40) > 1e-6 {
		t.Fatalf("half-height = %g, want 40", got)
	}
}

func TestAreaShieldCollisions(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{}, cfg: &Config{}}

	got := s.areaShieldCollisions(servingAreaShieldFrameName)
	if len(got) != 3 {
		t.Fatalf("expected 3 pairs when detached, got %d (%v)", len(got), got)
	}
	for _, ac := range got {
		if ac.Frame2 != servingAreaShieldFrameName {
			t.Fatalf("expected Frame2=%q, got %q", servingAreaShieldFrameName, ac.Frame2)
		}
		if ac.Frame1 == heldItemFrameName {
			t.Fatalf("held-item pair must be omitted when detached, got %v", got)
		}
	}

	s.scene().heldItemAttached = true
	got = s.areaShieldCollisions(servingAreaShieldFrameName)
	if len(got) != 4 {
		t.Fatalf("expected 4 pairs when attached, got %d (%v)", len(got), got)
	}
	var hasHeld bool
	for _, ac := range got {
		if ac.Frame1 == heldItemFrameName && ac.Frame2 == servingAreaShieldFrameName {
			hasHeld = true
		}
	}
	if !hasHeld {
		t.Fatalf("expected held-item↔shield pair when attached, got %v", got)
	}
}

func TestSwapFilterForGlassNeedsGlassConfig(t *testing.T) {
	s := heldGeomService(t, filterOnArmFS(t))

	if _, err := s.swapFilterForGlass(context.Background()); err == nil {
		t.Error("swapFilterForGlass succeeded without glass_dimensions, want an error")
	}
	if s.scene().fs.Frame(componentFilter) == nil {
		t.Error("filter was left detached after the refusal")
	}
}

func TestSwapFilterForGlassKeepsAttachedItem(t *testing.T) {
	s := heldGeomService(t, filterOnArmFS(t))
	addHeldItem(t, s, testBox(t, spatialmath.NewZeroPose()))
	s.scene().cacheHeldGeometry(pickupLabelGlass, []spatialmath.Geometry{testBox(t, spatialmath.NewZeroPose())})

	restore, err := s.swapFilterForGlass(context.Background())
	if err != nil {
		t.Fatalf("swapFilterForGlass: %v", err)
	}
	if s.scene().fs.Frame(componentFilter) != nil {
		t.Error("filter still modeled during the swap")
	}
	if !s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) == nil {
		t.Error("the already-attached glass was dropped by the swap")
	}

	restore()
	if !s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) == nil {
		t.Error("the already-attached glass was dropped by the restore")
	}
	if s.scene().heldGlassGeom == nil {
		t.Error("the cached glass grasp was cleared by the restore")
	}
	if s.scene().fs.Frame(componentFilter) == nil {
		t.Error("filter was not restored")
	}
}

func glassSwapService(t *testing.T) *beanjaminCoffee {
	t.Helper()
	s := heldGeomService(t, filterOnArmFS(t))
	s.cfg.GlassDimensions = &ContainerDimensions{DiameterMm: 75, HeightMm: 140}
	s.cfg.GlassGrabRelativePose = &RelativePose{}
	s.arm = &inject.Arm{CurrentInputsFunc: func(context.Context) ([]referenceframe.Input, error) {
		return nil, nil
	}}
	return s
}

func TestSwapFilterForGlassKeepsCachedGrasp(t *testing.T) {
	s := glassSwapService(t)
	cached := testBox(t, spatialmath.NewZeroPose())
	s.scene().cacheHeldGeometry(pickupLabelGlass, []spatialmath.Geometry{cached})

	restore, err := s.swapFilterForGlass(context.Background())
	if err != nil {
		t.Fatalf("swapFilterForGlass: %v", err)
	}
	if s.scene().heldGlassGeom[0] != cached {
		t.Error("the stand-in displaced the cached glass grasp")
	}
	if !s.scene().heldItemAttached {
		t.Error("the stand-in was not attached")
	}

	restore()
	if s.scene().heldItemAttached {
		t.Error("the stand-in outlived the action")
	}
	if s.scene().heldGlassGeom[0] != cached {
		t.Error("the restore cleared the cached glass grasp")
	}
}

func TestSwapFilterForGlassKeepsItemAttachedByTheAction(t *testing.T) {
	s := glassSwapService(t)

	restore, err := s.swapFilterForGlass(context.Background())
	if err != nil {
		t.Fatalf("swapFilterForGlass: %v", err)
	}
	addHeldItem(t, s, testBox(t, spatialmath.NewZeroPose()))

	restore()
	if !s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) == nil {
		t.Error("the restore detached the item the action grabbed")
	}
}

func addHeldItem(t *testing.T, s *beanjaminCoffee, gripperLocal spatialmath.Geometry) {
	t.Helper()
	if err := s.editScene(func(sc *sceneState) error { return sc.addHeldItemFrame([]spatialmath.Geometry{gripperLocal}) }); err != nil {
		t.Fatalf("addHeldItemFrame: %v", err)
	}
}

func stageHeldGlassAt(s *beanjaminCoffee, fsInputs referenceframe.FrameSystemInputs) error {
	return s.editScene(func(sc *sceneState) error {
		_, err := sc.stageHeldGlass(placement{inputs: fsInputs})
		return err
	})
}

// mugGeomCount is how many geometries model a mug: the body boxes and the handle.
const mugGeomCount = 7

func testMug(t *testing.T, centroid r3.Vector) []spatialmath.Geometry {
	t.Helper()
	mug, err := geom.MugGeometries(centroid, r3.Vector{X: 80, Y: 80, Z: 95}, 25, 30, 0, pickupLabelMug)
	if err != nil {
		t.Fatalf("MugGeometries: %v", err)
	}
	return mug
}

func armlessService(t *testing.T, fs *referenceframe.FrameSystem) *beanjaminCoffee {
	t.Helper()
	s := heldGeomService(t, fs)
	s.arm = &inject.Arm{CurrentInputsFunc: func(context.Context) ([]referenceframe.Input, error) {
		return nil, nil
	}}
	return s
}

func heldItemGeometries(t *testing.T, s *beanjaminCoffee) []spatialmath.Geometry {
	t.Helper()
	frame := s.scene().fs.Frame(heldItemFrameName)
	if frame == nil {
		t.Fatal("no held-item frame")
	}
	gif, err := frame.Geometries([]referenceframe.Input{})
	if err != nil {
		t.Fatal(err)
	}
	return gif.Geometries()
}

func TestAttachKeepsEveryGeometry(t *testing.T) {
	fs := stagingFS(t, false)
	s := armlessService(t, fs)
	mug := testMug(t, r3.Vector{Z: stagingGripZ})

	if err := s.attachDetectedGeometries(context.Background(), pickupLabelMug, mug); err != nil {
		t.Fatalf("attachDetectedGeometries: %v", err)
	}
	geos := heldItemGeometries(t, s)
	if len(geos) != mugGeomCount {
		t.Fatalf("held-item frame has %d geometries, want %d", len(geos), mugGeomCount)
	}
	if got := s.scene().cachedHeldGeometry(pickupLabelMug); len(got) != mugGeomCount {
		t.Fatalf("mug cache has %d geometries, want %d", len(got), mugGeomCount)
	}
	if got := geos[len(geos)-1].Label(); got != pickupLabelMug+"-handle" {
		t.Fatalf("handle label = %q, want %q", got, pickupLabelMug+"-handle")
	}
	requireVecEqual(t, geos[0].Pose().Point(), r3.Vector{}, 1e-6)
}

func TestCupAfterMugUsesCupCache(t *testing.T) {
	fs := clawsStaticFS(t, spatialmath.NewZeroPose())
	s := heldGeomService(t, fs)
	if err := s.editScene(func(sc *sceneState) error {
		if err := sc.addHeldItemFrame(testMug(t, r3.Vector{})); err != nil {
			return err
		}
		sc.cacheHeldGeometry(pickupLabelMug, testMug(t, r3.Vector{}))
		sc.cacheHeldGeometry(pickupLabelCup, []spatialmath.Geometry{testBox(t, spatialmath.NewZeroPose())})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.detachHeldGeometry()

	if err := s.reattachGeometry(pickupLabelCup); err != nil {
		t.Fatal(err)
	}
	geos := heldItemGeometries(t, s)
	if len(geos) != 1 || geos[0].Label() != pickupLabelCup {
		t.Fatalf("held-item geometries = %d (first %q), want exactly the cup", len(geos), geos[0].Label())
	}
}

func TestStageHeldItemShiftsHandleWithBody(t *testing.T) {
	fs := stagingFS(t, true)
	s := armlessService(t, fs)
	mug := testMug(t, r3.Vector{})
	if err := s.editScene(func(sc *sceneState) error { return sc.addHeldItemFrame(mug) }); err != nil {
		t.Fatal(err)
	}
	wantDZ := 600 + surfaceRestClearanceMm - (stagingGripZ - 47.5)

	if err := stageHeldMugAt(s, referenceframe.NewZeroInputs(fs)); err != nil {
		t.Fatal(err)
	}
	if s.scene().heldItemAttached || s.scene().fs.Frame(heldItemFrameName) != nil {
		t.Fatal("held-item frame must be gone once staged")
	}
	if !s.scene().stagedMugPlaced {
		t.Fatal("stagedMugPlaced must be set once staged")
	}
	staged, err := s.scene().stagedGeometry(stagedMug)
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != mugGeomCount {
		t.Fatalf("staged frame has %d geometries, want %d", len(staged), mugGeomCount)
	}
	for i, g := range mug {
		want := g.Pose().Point().Add(r3.Vector{Z: stagingGripZ + wantDZ})
		requireVecEqual(t, staged[i].Pose().Point(), want, 1e-6)
	}

	if err := s.regrabStagedMug(context.Background()); err != nil {
		t.Fatalf("regrabStagedMug: %v", err)
	}
	if s.scene().stagedMugPlaced || s.scene().fs.Frame(stagedMugFrameName) != nil {
		t.Fatal("the staged-mug obstacle must be gone once re-grabbed")
	}
	if got := len(heldItemGeometries(t, s)); got != mugGeomCount {
		t.Fatalf("re-grabbed mug has %d geometries, want %d", got, mugGeomCount)
	}
}

func TestConfiguredMugGeometrySitsInClawSeat(t *testing.T) {
	// The tool axis points along world +X, as in a mug grab, so the seat lies
	// along -X from grip-point.
	gp := spatialmath.NewPose(r3.Vector{X: 170, Y: -300, Z: 250}, &spatialmath.OrientationVectorDegrees{OX: 1})
	fs := gripPointStaticFS(t, gp)
	s := heldGeomService(t, fs)
	s.cfg.MugDimensions = &ContainerDimensions{DiameterMm: 80, HeightMm: 90}
	s.cfg.MugHandleDimensions = &HandleDimensions{DepthMm: 30, WidthMm: 20}

	// The grab's reach and sideways offset don't move the model: only its
	// height below grip-point does.
	for _, grab := range []*RelativePose{
		{OX: 1, X: 5, Z: -30},
		{OX: 1, X: 15, Y: -14, Z: -30},
	} {
		s.cfg.MugGrabRelativePose = grab
		geoms, err := s.scene().configuredMugGeometries(placement{inputs: referenceframe.NewZeroInputs(fs)}, s.cfg, false)
		if err != nil {
			t.Fatalf("configuredMugGeometries: %v", err)
		}
		if len(geoms) != mugGeomCount {
			t.Fatalf("got %d geometries, want body + handle", len(geoms))
		}
		requireVecEqual(t, geoms[0].Pose().Point(), r3.Vector{X: 165, Y: -300, Z: 280}, 1e-6)
	}
}

func TestConfiguredHangingMugLiesHandleUp(t *testing.T) {
	// Grip-point heading along world +X, rolled 90° about it for the rack.
	gp := spatialmath.NewPose(r3.Vector{X: 170, Y: -300, Z: 250}, &spatialmath.OrientationVectorDegrees{OX: 1, Theta: 90})
	fs := gripPointStaticFS(t, gp)
	s := heldGeomService(t, fs)
	s.cfg.MugDimensions = &ContainerDimensions{DiameterMm: 80, HeightMm: 90}
	s.cfg.MugHandleDimensions = &HandleDimensions{DepthMm: 30, WidthMm: 20}
	s.cfg.MugGrabRelativePose = &RelativePose{OX: 1, Theta: 90, X: 3}

	geoms, err := s.scene().configuredMugGeometries(placement{inputs: referenceframe.NewZeroInputs(fs)}, s.cfg, true)
	if err != nil {
		t.Fatalf("configuredMugGeometries: %v", err)
	}
	if len(geoms) != mugGeomCount {
		t.Fatalf("got %d geometries, want body + handle", len(geoms))
	}
	seat := r3.Vector{X: 165, Y: -300, Z: 250}
	requireVecEqual(t, geoms[0].Pose().Point(), seat, 1e-6)
	requireVecEqual(t, geoms[len(geoms)-1].Pose().Point(), seat.Add(r3.Vector{Z: 40 + 15}), 1e-6)
}
