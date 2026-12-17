package coffee

import (
	"context"
	"fmt"
	"sort"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

const heldItemFrameName = "held-item"

const stagedGlassFrameName = "staged-glass"

func (s *beanjaminCoffee) attachDetectedGeometry(ctx context.Context, label string, geomWorld spatialmath.Geometry) error {
	if geomWorld == nil {
		return nil
	}
	return s.attachDetectedGeometries(ctx, label, []spatialmath.Geometry{geomWorld})
}

func (s *beanjaminCoffee) attachDetectedGeometries(ctx context.Context, label string, geomsWorld []spatialmath.Geometry) error {
	if len(geomsWorld) == 0 {
		return nil
	}
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	var gripperLocal []spatialmath.Geometry
	if err := s.editScene(func(sc *sceneState) error {
		gripperLocal, err = sc.attachHeldItem(at, label, geomsWorld)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("attached %s geometry to gripper (center rel. grip point %v)", label, gripperLocal[0].Pose().Point())
	return nil
}

func (sc *sceneState) attachHeldItem(
	at placement, label string, geomsWorld []spatialmath.Geometry,
) ([]spatialmath.Geometry, error) {
	if len(geomsWorld) == 0 {
		return nil, fmt.Errorf("no %s geometry to attach", label)
	}
	// Cached in grip-point coordinates, the geometry tracks the gripper as it
	// moves: FrameSystemGeometries places it at gripPoint_to_world ∘
	// gripperLocalPose, whatever transform the held-item frame itself carries.
	tf, err := at.transform(sc.fs, referenceframe.NewGeometriesInFrame(referenceframe.World, geomsWorld),
		gripPoint,
	)
	if err != nil {
		return nil, fmt.Errorf("transform %s geometry into gripper frame: %w", label, err)
	}
	gripperLocal := tf.(*referenceframe.GeometriesInFrame).Geometries()
	if len(gripperLocal) != len(geomsWorld) {
		return nil, fmt.Errorf("%d %s geometries after transform into gripper frame, want %d", len(gripperLocal), label, len(geomsWorld))
	}
	if err := sc.addHeldItemFrame(gripperLocal); err != nil {
		return nil, err
	}
	sc.cacheHeldGeometry(label, gripperLocal)
	return gripperLocal, nil
}

func (s *beanjaminCoffee) reattachGeometry(label string) error {
	if len(s.scene().cachedHeldGeometry(label)) == 0 {
		s.activeOrderLogger().Debugf("reattach %s geometry: nothing cached, skipping", label)
		return nil
	}
	if err := s.editScene(func(sc *sceneState) error {
		_, err := sc.reattachHeldItem(label)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("re-attached cached %s geometry to gripper", label)
	return nil
}

func (sc *sceneState) reattachHeldItem(label string) (bool, error) {
	gripperLocal := sc.cachedHeldGeometry(label)
	if len(gripperLocal) == 0 {
		return false, nil
	}
	return true, sc.addHeldItemFrame(gripperLocal)
}

func (s *beanjaminCoffee) attachConfiguredCupGeometry(ctx context.Context) error {
	return s.attachConfiguredGeometry(ctx, pickupLabelCup, s.cfg.CupDimensions, s.cfg.CupGrabRelativePose)
}

func (s *beanjaminCoffee) attachConfiguredGlassGeometry(ctx context.Context) error {
	return s.attachConfiguredGeometry(ctx, pickupLabelGlass, s.cfg.GlassDimensions, s.cfg.GlassGrabRelativePose)
}

func (s *beanjaminCoffee) attachConfiguredGeometry(
	ctx context.Context, label string, dims *ContainerDimensions, grabRel *RelativePose,
) error {
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	if err := s.editScene(func(sc *sceneState) error {
		box, err := sc.containerBox(at, label, dims, grabRel)
		if err != nil {
			return err
		}
		_, err = sc.attachHeldItem(at, label, []spatialmath.Geometry{box})
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("modeled the held %s from the configured %.0f×%.0f mm for held-item tracking",
		label, dims.DiameterMm, dims.HeightMm)
	return nil
}

func (sc *sceneState) containerBox(
	at placement, label string, dims *ContainerDimensions, grabRel *RelativePose,
) (spatialmath.Geometry, error) {
	centroid, err := sc.graspCentroid(at, grabRel)
	if err != nil {
		return nil, err
	}
	return geom.ContainerBox(centroid, dims.boxDims(), containerYaw(grabRel), label)
}

func (sc *sceneState) graspCentroid(at placement, grabRel *RelativePose) (r3.Vector, error) {
	gripPointPIF := referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewZeroPose())
	tf, err := at.transform(sc.fs, gripPointPIF, referenceframe.World)
	if err != nil {
		return r3.Vector{}, fmt.Errorf("transform grip point to world: %w", err)
	}
	gripPointWorld := tf.(*referenceframe.PoseInFrame).Pose().Point()

	grabOffset := relativePoseToSpatial(grabRel).Point()
	return gripPointWorld.Sub(grabOffset), nil
}

func (s *beanjaminCoffee) attachConfiguredMugGeometry(ctx context.Context) error {
	return s.attachMugGeometry(ctx, false)
}

// attachMugGeometry models the held mug from its configured size at the claw
// seat: standing upright, or for a mug just taken off a rack hook (hanging)
// lying on its side with the handle up, as configuredMugGeometries builds it.
func (s *beanjaminCoffee) attachMugGeometry(ctx context.Context, hanging bool) error {
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	if err := s.editScene(func(sc *sceneState) error {
		geoms, err := sc.configuredMugGeometries(at, s.cfg, hanging)
		if err != nil {
			return err
		}
		_, err = sc.attachHeldItem(at, pickupLabelMug, geoms)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("modeled the held mug from the configured %.0f×%.0f mm body and handle for held-item tracking",
		s.cfg.MugDimensions.DiameterMm, s.cfg.MugDimensions.HeightMm)
	return nil
}

// configuredMugGeometries models the held mug at the claw seat. A hanging mug
// (one grabbed off a rack hook) lies on its side, rolled about the grab heading
// so the handle points up: geom.HangingMugGeometries.
func (sc *sceneState) configuredMugGeometries(at placement, cfg *Config, hanging bool) ([]spatialmath.Geometry, error) {
	if cfg.MugDimensions == nil || cfg.MugHandleDimensions == nil || cfg.MugGrabRelativePose == nil {
		return nil, fmt.Errorf("mug_dimensions, mug_handle_dimensions and mug_grab_relative_pose must be configured")
	}
	grabRel := cfg.MugGrabRelativePose
	centroid, err := sc.mugSeatCentroid(at, grabRel)
	if err != nil {
		return nil, err
	}
	h := cfg.MugHandleDimensions
	if hanging {
		return geom.HangingMugGeometries(centroid, cfg.MugDimensions.boxDims(), h.DepthMm, h.WidthMm, containerYaw(grabRel), pickupLabelMug)
	}
	return geom.MugGeometries(centroid, cfg.MugDimensions.boxDims(), h.DepthMm, h.WidthMm, containerYaw(grabRel), pickupLabelMug)
}

// mugSeatInGripPoint is where the closed claws hold a mug's center, in
// grip-point coordinates: on the claws' centerline, 5 mm back toward the arm
// along the tool axis. The jaws center the mug's round body between them, so a
// grasped mug ends up here however far the claws reached in to grab it.
// Measured on Cappuccina with the standard 80 mm mug: grip-point is 235 mm out
// from the arm's flange and the grasped mug's center 230 mm. A reprint of the
// claws (hardware/gripper-claws) or a different mug means measuring it again.
var mugSeatInGripPoint = r3.Vector{Z: -5}

// mugSeatCentroid returns the world point a grasped mug's center sits at: the
// claw seat (mugSeatInGripPoint), at the height the grab placed it below
// grip-point (mug_grab_relative_pose's z). Unlike graspCentroid, the rest of the
// grab offset plays no part, since it only sets where the claws reach to.
func (sc *sceneState) mugSeatCentroid(at placement, grabRel *RelativePose) (r3.Vector, error) {
	seatPIF := referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewPoseFromPoint(mugSeatInGripPoint))
	tf, err := at.transform(sc.fs, seatPIF, referenceframe.World)
	if err != nil {
		return r3.Vector{}, fmt.Errorf("transform mug seat to world: %w", err)
	}
	seatWorld := tf.(*referenceframe.PoseInFrame).Pose().Point()
	return seatWorld.Sub(r3.Vector{Z: grabRel.Z}), nil
}

func containerYaw(grabRel *RelativePose) float64 {
	if grabRel == nil {
		return 0
	}
	return geom.GraspYaw(relativePoseToSpatial(grabRel).Orientation())
}

var withGlassActions = map[string]bool{
	"move_to_ice_dispense": true,
	"dispense_ice":         true,
	"stage_glass":          true,
	"pulse_ice_pin":        true,
	"check_ice_level":      true,
}

func checkWithGlassAllowed(name string) error {
	if withGlassActions[name] {
		return nil
	}
	allowed := make([]string, 0, len(withGlassActions))
	for k := range withGlassActions {
		allowed = append(allowed, k)
	}
	sort.Strings(allowed)
	return fmt.Errorf("with_glass is not accepted by action %q: it asserts a glass loaded into the jaws by hand, which only these steps can be run with: %v", name, allowed)
}

func (s *beanjaminCoffee) swapFilterForGlass(ctx context.Context) (func(), error) {
	restoreFilter, err := s.dropFilter()
	if err != nil {
		return nil, fmt.Errorf("with_glass: %w", err)
	}
	if s.scene().heldItemAttached {
		s.activeOrderLogger().Infof("with_glass: the gripper already models a held item, dropping only the portafilter")
		return restoreFilter, nil
	}
	if s.cfg.GlassDimensions == nil || s.cfg.GlassGrabRelativePose == nil {
		restoreFilter()
		return nil, fmt.Errorf("with_glass: nothing is modeled in the gripper and there is no glass to model one from; set glass_dimensions and glass_grab_relative_pose (can_serve_iced)")
	}
	cachedGlass := s.scene().heldGlassGeom
	if err := s.attachConfiguredGlassGeometry(ctx); err != nil {
		restoreFilter()
		return nil, fmt.Errorf("with_glass: %w", err)
	}
	if err := s.editScene(func(sc *sceneState) error {
		sc.heldGlassGeom = cachedGlass
		return nil
	}); err != nil {
		s.detachHeldGeometry()
		restoreFilter()
		return nil, fmt.Errorf("with_glass: %w", err)
	}
	standIn := s.scene().fs.Frame(heldItemFrameName)
	return func() {
		if s.scene().fs.Frame(heldItemFrameName) == standIn {
			s.detachHeldGeometry()
		}
		restoreFilter()
	}, nil
}

// The geometry stays in grip-point coordinates and is deliberately not
// re-expressed in this frame. RDK attaches a frame's geometry at the frame's
// parent, never at the frame itself (the GeometriesInFrame special case in
// referenceframe.FrameSystem.Transform, and FrameSystemGeometriesForFrames), so
// this rotation cannot move the collision box; it only changes the pose the
// frame system reports for — and the planner drives — the held-item frame.
func heldItemFramePose(gripperLocal spatialmath.Geometry) spatialmath.Pose {
	return spatialmath.NewPoseFromOrientation(geom.HeadingAligned(gripperLocal.Pose().Orientation()))
}

func (sc *sceneState) addHeldItemFrame(gripperLocal []spatialmath.Geometry) error {
	if len(gripperLocal) == 0 {
		return fmt.Errorf("held item has no geometry")
	}
	parent := sc.fs.Frame(gripPoint)
	if parent == nil {
		return fmt.Errorf("grip-point frame %q not found in frame system", gripPoint)
	}
	if existing := sc.fs.Frame(heldItemFrameName); existing != nil {
		sc.fs.RemoveFrame(existing)
	}
	frame, err := referenceframe.NewStaticFrameWithGeometries(heldItemFrameName, heldItemFramePose(gripperLocal[0]), gripperLocal)
	if err != nil {
		return fmt.Errorf("create held-item frame: %w", err)
	}
	if err := sc.fs.AddFrame(frame, parent); err != nil {
		return fmt.Errorf("add held-item frame under %q: %w", gripPoint, err)
	}
	sc.heldItemAttached = true
	return nil
}

func (s *beanjaminCoffee) detachHeldGeometry() {
	if !s.scene().heldItemAttached {
		return
	}
	if err := s.editScene(func(sc *sceneState) error {
		sc.detachHeldItem()
		return nil
	}); err != nil {
		s.activeOrderLogger().Errorf("detach held-item geometry: %v", err)
		return
	}
	s.activeOrderLogger().Infof("detached held-item geometry from gripper")
}

func (sc *sceneState) detachHeldItem() {
	if existing := sc.fs.Frame(heldItemFrameName); existing != nil {
		sc.fs.RemoveFrame(existing)
	}
	sc.heldItemAttached = false
}

type stagedItem struct {
	frame string
	label string
}

var (
	stagedGlass = stagedItem{frame: stagedGlassFrameName, label: pickupLabelGlass}
	stagedMug   = stagedItem{frame: stagedMugFrameName, label: pickupLabelMug}
)

func (sc *sceneState) stagedPlaced(it stagedItem) bool {
	if it.frame == stagedMugFrameName {
		return sc.stagedMugPlaced
	}
	return it.frame == stagedGlassFrameName && sc.stagedGlassPlaced
}

func (sc *sceneState) setStagedPlaced(it stagedItem, placed bool) {
	if it.frame == stagedMugFrameName {
		sc.stagedMugPlaced = placed
	}
	if it.frame == stagedGlassFrameName {
		sc.stagedGlassPlaced = placed
	}
}

func (s *beanjaminCoffee) stageGlassAsObstacle(ctx context.Context) error {
	return s.stageAsObstacle(ctx, stagedGlass)
}

func (s *beanjaminCoffee) stageAsObstacle(ctx context.Context, it stagedItem) error {
	if !s.scene().heldItemAttached {
		return nil
	}
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	var staged itemStaging
	if err := s.editScene(func(sc *sceneState) error {
		staged, err = sc.stageHeldItem(at, it)
		return err
	}); err != nil {
		return err
	}
	logger := s.activeOrderLogger()
	if staged.seated {
		logger.Infof("staged %s seated on the surface beneath it: released at Z=%.1f, shifted %.1fmm", it.label, staged.released.Z, staged.shiftMm)
	} else {
		logger.Warnf("no surface modeled beneath the staged %s at (x=%.1f, y=%.1f); staging it where it was released", it.label, staged.released.X, staged.released.Y)
	}
	logger.Infof("staged %s as world obstacle at %v", it.label, staged.at)
	return nil
}

type itemStaging struct {
	released, at r3.Vector
	seated       bool
	shiftMm      float64
}

func (sc *sceneState) stageHeldGlass(at placement) (itemStaging, error) {
	return sc.stageHeldItem(at, stagedGlass)
}

func (sc *sceneState) stageHeldItem(at placement, it stagedItem) (itemStaging, error) {
	heldFrame := sc.fs.Frame(heldItemFrameName)
	if heldFrame == nil {
		sc.heldItemAttached = false
		return itemStaging{}, nil
	}
	gif, err := heldFrame.Geometries([]referenceframe.Input{})
	if err != nil {
		return itemStaging{}, fmt.Errorf("get held-item geometry: %w", err)
	}
	geos := gif.Geometries()
	if len(geos) == 0 {
		return itemStaging{}, fmt.Errorf("held-item frame carries no geometry to stage")
	}
	// Lift the gripper-local geometry into world coordinates, placed by at.
	// Transforming a GeometriesInFrame resolves through the source frame's parent,
	// so this composes gripPoint_to_world with the geometry's own gripper-local pose
	// and rightly ignores the held-item frame's container rotation — the geometry
	// was never expressed in that frame's coordinates.
	worldTF, err := at.transform(sc.fs, referenceframe.NewGeometriesInFrame(heldItemFrameName, geos),
		referenceframe.World,
	)
	if err != nil {
		return itemStaging{}, fmt.Errorf("transform staged %s geometry to world: %w", it.label, err)
	}
	worldGeos := worldTF.(*referenceframe.GeometriesInFrame).Geometries()
	if len(worldGeos) == 0 {
		return itemStaging{}, fmt.Errorf("no %s geometry after transform to world", it.label)
	}

	surfaces, err := geom.WorldAnchoredSurfaceBoxes(sc.fs, at.fullInputs(sc.fs))
	if err != nil {
		return itemStaging{}, fmt.Errorf("find the surface under the staged %s: %w", it.label, err)
	}
	staged := itemStaging{released: worldGeos[0].Pose().Point()}
	if seated, dz, ok := geom.SeatOnSurface(surfaces, worldGeos[0], surfaceRestClearanceMm); ok {
		worldGeos[0] = seated
		shift := spatialmath.NewPoseFromPoint(r3.Vector{Z: dz})
		for i := 1; i < len(worldGeos); i++ {
			worldGeos[i] = worldGeos[i].Transform(shift)
		}
		staged.seated, staged.shiftMm = true, dz
	}

	sc.detachHeldItem()

	if existing := sc.fs.Frame(it.frame); existing != nil {
		sc.fs.RemoveFrame(existing)
	}
	obstacle, err := referenceframe.NewStaticFrameWithGeometries(it.frame, spatialmath.NewZeroPose(), worldGeos)
	if err != nil {
		return itemStaging{}, fmt.Errorf("create %s obstacle frame: %w", it.frame, err)
	}
	if err := sc.fs.AddFrame(obstacle, sc.fs.World()); err != nil {
		return itemStaging{}, fmt.Errorf("add %s obstacle to world: %w", it.frame, err)
	}
	sc.setStagedPlaced(it, true)
	staged.at = worldGeos[0].Pose().Point()
	return staged, nil
}

func (s *beanjaminCoffee) regrabStagedGlass(ctx context.Context) error {
	return s.regrabStaged(ctx, stagedGlass)
}

func (s *beanjaminCoffee) regrabStaged(ctx context.Context, it stagedItem) error {
	var at placement
	if s.scene().stagedPlaced(it) {
		var err error
		if at, err = s.expectedPlacement(ctx); err != nil {
			return err
		}
	}
	var fromStaged bool
	if err := s.editScene(func(sc *sceneState) error {
		var err error
		fromStaged, err = sc.regrabStagedItem(at, it)
		return err
	}); err != nil {
		return err
	}
	if fromStaged {
		s.activeOrderLogger().Infof("re-grabbed the staged %s where it stands", it.label)
	} else {
		s.activeOrderLogger().Infof("no %s staged; restored the cached %s grasp, if any", it.label, it.label)
	}
	return nil
}

func (sc *sceneState) regrabStagedItem(at placement, it stagedItem) (bool, error) {
	geos, err := sc.stagedGeometry(it)
	sc.removeStaged(it)
	if err != nil {
		_, err := sc.reattachHeldItem(it.label)
		return false, err
	}
	_, err = sc.attachHeldItem(at, it.label, geos)
	return true, err
}

func (sc *sceneState) removeStaged(it stagedItem) {
	if existing := sc.fs.Frame(it.frame); existing != nil {
		sc.fs.RemoveFrame(existing)
	}
	sc.setStagedPlaced(it, false)
}

func (sc *sceneState) stagedGlassGrabCollisions() []AllowedCollision {
	return sc.stagedGrabCollisions(stagedGlass)
}

func (sc *sceneState) stagedGrabCollisions(it stagedItem) []AllowedCollision {
	if !sc.stagedPlaced(it) {
		return nil
	}
	return []AllowedCollision{
		{Frame1: it.frame, Frame2: componentClaws},
		{Frame1: it.frame, Frame2: "gripper:claws"},
		{Frame1: it.frame, Frame2: "gripper:case-gripper"},
	}
}

func (sc *sceneState) cachedHeldGeometry(label string) []spatialmath.Geometry {
	switch label {
	case pickupLabelGlass:
		return sc.heldGlassGeom
	case pickupLabelMilk:
		return sc.heldMilkGeom
	case pickupLabelMug:
		return sc.heldMugGeom
	case pickupLabelSpice:
		return sc.heldSpiceGeom
	default:
		return sc.heldCupGeom
	}
}

func (sc *sceneState) cacheHeldGeometry(label string, gripperLocal []spatialmath.Geometry) {
	switch label {
	case pickupLabelGlass:
		sc.heldGlassGeom = gripperLocal
	case pickupLabelMilk:
		sc.heldMilkGeom = gripperLocal
	case pickupLabelMug:
		sc.heldMugGeom = gripperLocal
	case pickupLabelSpice:
		sc.heldSpiceGeom = gripperLocal
	default:
		sc.heldCupGeom = gripperLocal
	}
}

func (sc *sceneState) heldItemSelfCollisions() []AllowedCollision {
	if !sc.heldItemAttached {
		return nil
	}
	return []AllowedCollision{
		{Frame1: heldItemFrameName, Frame2: componentClaws},
		{Frame1: heldItemFrameName, Frame2: "gripper:claws"},
		{Frame1: heldItemFrameName, Frame2: "gripper:case-gripper"},
	}
}

func (sc *sceneState) appendHeldItemCollisions(acs []AllowedCollision) []AllowedCollision {
	self := sc.heldItemSelfCollisions()
	if len(self) == 0 {
		return acs
	}
	out := make([]AllowedCollision, 0, len(acs)+len(self))
	out = append(out, acs...)
	out = append(out, self...)
	return out
}

func (sc *sceneState) heldItemSurfaceCollisions(pairs []AllowedCollision) []AllowedCollision {
	if !sc.heldItemAttached {
		return nil
	}
	return pairs
}

func (sc *sceneState) heldItemHalfHeightMm() (float64, bool) {
	_, _, heightMm, ok := sc.heldItemBox()
	if !ok {
		return 0, false
	}
	return heightMm / 2, true
}

func (sc *sceneState) heldItemBottomDepthMm() (float64, bool) {
	frame, box, heightMm, ok := sc.heldItemBox()
	if !ok {
		return 0, false
	}
	framePose, err := frame.Transform([]referenceframe.Input{})
	if err != nil {
		return 0, false
	}
	center := spatialmath.Compose(spatialmath.PoseInverse(framePose), box.Pose()).Point()
	return heightMm/2 - center.Z, true
}

func (sc *sceneState) heldItemBox() (referenceframe.Frame, spatialmath.Geometry, float64, bool) {
	if !sc.heldItemAttached {
		return nil, nil, 0, false
	}
	frame := sc.fs.Frame(heldItemFrameName)
	if frame == nil {
		return nil, nil, 0, false
	}
	gif, err := frame.Geometries([]referenceframe.Input{})
	if err != nil {
		return nil, nil, 0, false
	}
	geos := gif.Geometries()
	if len(geos) == 0 {
		return nil, nil, 0, false
	}
	box := geos[0].ToProtobuf().GetBox()
	if box == nil || box.DimsMm == nil {
		return nil, nil, 0, false
	}
	return frame, geos[0], box.DimsMm.Z, true
}
