package coffee

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang/geo/r3"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module/trace"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/services/vision"
	"go.viam.com/rdk/spatialmath"
	viz "go.viam.com/rdk/vision"

	"beanjamin/coffee/geom"
)

const (
	pickupLabelCup   = "cup"
	pickupLabelGlass = "glass"
	pickupLabelMilk  = "milk"
	pickupLabelMug   = "mug"
	pickupLabelSpice = "spice"
)

const (
	cleanCupAreaShieldFrameName   = "clean-cup-area-shield"
	cleanGlassAreaShieldFrameName = "clean-glass-area-shield"
	cleanMugAreaShieldFrameName   = "clean-mug-area-shield"
)

var errNoItemsDetected = errors.New("no items detected")

const noItemRetryDelay = 15 * time.Second

const (
	detectAttempts   = 3
	detectRetryDelay = 300 * time.Millisecond
)

const observeDedupMm = 40.0

const surfaceRestClearanceMm = 1.0

func (s *beanjaminCoffee) gripperWorldPoint(ctx context.Context) (r3.Vector, error) {
	fs, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return r3.Vector{}, err
	}
	pif := referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewZeroPose())
	tf, err := fs.Transform(fsInputs.ToLinearInputs(), pif, referenceframe.World)
	if err != nil {
		return r3.Vector{}, fmt.Errorf("transform gripper frame %q to world: %w", gripPoint, err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose().Point(), nil
}

type pickupTarget struct {
	label            string
	vision           vision.Service
	cameraName       string
	observeSw        toggleswitch.Switch
	observeHomePose  string
	approachRel      *RelativePose
	grabRel          *RelativePose
	maxAttempts      int
	dims             *ContainerDimensions
	noItemSpeak      string
	unreachableSpeak string
	graspZFromGeom   bool
	shieldFrame      string
	retreatSpeed     moveSpeed
	handle           *HandleDimensions
}

func (s *beanjaminCoffee) cupPickupTarget() *pickupTarget {
	return &pickupTarget{
		label:            pickupLabelCup,
		vision:           s.cupVision,
		cameraName:       s.cupCameraName,
		observeSw:        s.cameraObserveSw,
		observeHomePose:  camPoseCupObserve,
		approachRel:      s.cfg.CupApproachRelativePose,
		grabRel:          s.cfg.CupGrabRelativePose,
		maxAttempts:      pickupMaxAttempts(s.cfg.CupPickupMaxAttempts),
		dims:             s.cfg.CupDimensions,
		noItemSpeak:      "I don't see a cup yet — please place one on the shelf. Trying again in 15 seconds.",
		unreachableSpeak: "I can see a cup but I'm having trouble grabbing it — could you nudge it a little? Trying again in 15 seconds.",
		shieldFrame:      cleanCupAreaShieldFrameName,
		retreatSpeed:     speedArmDefault,
	}
}

func (s *beanjaminCoffee) glassPickupTarget() *pickupTarget {
	return &pickupTarget{
		label:            pickupLabelGlass,
		vision:           s.glassVision,
		cameraName:       s.cupCameraName,
		observeSw:        s.glassObserveSw,
		observeHomePose:  glassPoseObserve,
		approachRel:      s.cfg.GlassApproachRelativePose,
		grabRel:          s.cfg.GlassGrabRelativePose,
		maxAttempts:      pickupMaxAttempts(s.cfg.CupPickupMaxAttempts),
		dims:             s.cfg.GlassDimensions,
		noItemSpeak:      "I don't see a glass yet — please place one on the top shelf. Trying again in 15 seconds.",
		unreachableSpeak: "I can see a glass but I'm having trouble grabbing it — could you nudge it a little? Trying again in 15 seconds.",
		graspZFromGeom:   true,
		shieldFrame:      cleanGlassAreaShieldFrameName,
		retreatSpeed:     speedSlow,
	}
}

func (s *beanjaminCoffee) mugPickupTarget() *pickupTarget {
	return &pickupTarget{
		label:            pickupLabelMug,
		vision:           s.mugVision,
		cameraName:       s.cupCameraName,
		observeSw:        s.mugObserveSw,
		observeHomePose:  mugPoseObserve,
		approachRel:      s.cfg.MugApproachRelativePose,
		grabRel:          s.cfg.MugGrabRelativePose,
		maxAttempts:      pickupMaxAttempts(s.cfg.CupPickupMaxAttempts),
		dims:             s.cfg.MugDimensions,
		handle:           s.cfg.MugHandleDimensions,
		noItemSpeak:      "I don't see a mug yet — please place one on the mug shelf. Trying again in 15 seconds.",
		unreachableSpeak: "I can see a mug but I'm having trouble grabbing it — could you nudge it a little? Trying again in 15 seconds.",
		shieldFrame:      cleanMugAreaShieldFrameName,
		retreatSpeed:     speedArmDefault,
	}
}

func (t *pickupTarget) heldGeometries(cand geom.Candidate) ([]spatialmath.Geometry, error) {
	if t.handle == nil {
		return []spatialmath.Geometry{cand.Geom}, nil
	}
	center := cand.Geom.Pose().Point().Add(r3.Vector{Y: t.grabRel.Y})
	return geom.MugGeometries(center, t.dims.boxDims(), t.handle.DepthMm, t.handle.WidthMm, containerYaw(t.grabRel), t.label)
}

// detectObjects retries a failed detection because the RealSense intermittently refuses to build a
// point cloud from a color frame older than ~1 s ("no recent color frame"), while the next frame is
// usually fresh.
func detectObjects(ctx context.Context, svc vision.Service, logger logging.Logger) ([]*viz.Object, error) {
	var err error
	for attempt := 1; attempt <= detectAttempts; attempt++ {
		var objects []*viz.Object
		objects, err = svc.GetObjectPointClouds(ctx, "", nil)
		if err == nil {
			return objects, nil
		}
		if attempt == detectAttempts {
			break
		}
		logger.Warnf("detection attempt %d/%d failed, retrying in %s: %v", attempt, detectAttempts, detectRetryDelay, err)
		select {
		case <-ctx.Done():
			return nil, errors.Join(err, ctx.Err())
		case <-time.After(detectRetryDelay):
		}
	}
	return nil, fmt.Errorf("after %d attempts: %w", detectAttempts, err)
}

func (s *beanjaminCoffee) observeVantage(ctx context.Context, t *pickupTarget) ([]geom.Candidate, error) {
	logger := s.activeOrderLogger()

	// Pass an empty camera name so the vision service falls back to its own
	// configured default camera. t.cameraName is still used below to transform
	// detection centroids from the camera frame into world coords.
	objects, err := detectObjects(ctx, t.vision, logger)
	if err != nil {
		return nil, fmt.Errorf("detect: %w", err)
	}
	logger.Infof("dynamic %s pickup: found %d detections", t.label, len(objects))
	if len(objects) == 0 {
		return nil, nil
	}

	fs, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return nil, err
	}

	camToWorld, err := geom.CameraToWorldPose(fs, fsInputs, t.cameraName)
	if err != nil {
		return nil, err
	}

	surfaces, err := geom.WorldAnchoredSurfaceBoxes(fs, fsInputs)
	if err != nil {
		return nil, err
	}

	candidates := make([]geom.Candidate, 0, len(objects))
	detections := make([]detectionSnapshotItem, 0, len(objects))
	for _, obj := range objects {
		detections = append(detections, detectionSnapshotItem{cloud: obj.PointCloud})
		detectionIdx := len(detections) - 1
		if obj.Geometry == nil {
			continue
		}
		local := obj.Geometry.Pose().Point()
		world := spatialmath.Compose(camToWorld, spatialmath.NewPoseFromPoint(local)).Point()
		geomWorld, err := geom.ContainerBox(world, t.dims.boxDims(), containerYaw(t.grabRel), t.label)
		if err != nil {
			return nil, err
		}
		if topZ, ok := geom.SurfaceTopZUnder(surfaces, world.X, world.Y, world.Z); ok {
			newZ := topZ + surfaceRestClearanceMm + t.dims.HeightMm/2
			logger.Infof("dynamic %s pickup: seating base %.1fmm above surface top Z=%.1f -> grasp Z %.1f (detected %.1f)",
				t.label, surfaceRestClearanceMm, topZ, newZ, world.Z)
			geomWorld = geomWorld.Transform(spatialmath.NewPoseFromPoint(r3.Vector{Z: newZ - world.Z}))
			world.Z = newZ
		} else {
			logger.Infof("dynamic %s pickup: no static surface beneath detection at (x=%.1f, y=%.1f) below Z=%.1f; keeping detected Z",
				t.label, world.X, world.Y, world.Z)
		}
		logger.Debugf("dynamic %s pickup: detection at camera-local %v -> world %v", t.label, local, world)
		detections[detectionIdx].box = geomWorld
		candidates = append(candidates, geom.Candidate{Centroid: world, Geom: geomWorld})
	}

	s.saveDetectionSnapshot(t.label, fs, fsInputs, camToWorld, detections)
	return candidates, nil
}

func (s *beanjaminCoffee) observationPoseNames(ctx context.Context, sw toggleswitch.Switch) ([]string, error) {
	if sw == nil {
		return nil, fmt.Errorf("no observe pose switch configured")
	}
	_, names, err := sw.GetNumberOfPositions(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("enumerate observe poses: %w", err)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("observe pose switch has no positions")
	}
	return names, nil
}

func (s *beanjaminCoffee) observeAtPose(ctx, cancelCtx context.Context, t *pickupTarget, poseName string, pass, passes int) ([]geom.Candidate, error) {
	logger := s.activeOrderLogger()
	logger.Infof("dynamic %s pickup: pass %d/%d — moving to observe pose %q", t.label, pass, passes, poseName)
	step := Step{PoseName: poseName, PoseSwitch: t.observeSw, Pause: shortPause}
	if err := s.executeStep(ctx, cancelCtx, step); err != nil {
		if !planningFailedBeforeCommit(err) {
			return nil, fmt.Errorf("dynamic_%s_pickup: observe pose %q: %w", t.label, poseName, err)
		}
		logger.Warnf("dynamic %s pickup: pass %d/%d — observe pose %q unreachable, skipping pass: %v", t.label, pass, passes, poseName, err)
		return nil, nil
	}

	detectCtx, detectSpan := trace.StartSpan(ctx, "beanjamin::dynamic_pickup::"+t.label+"::detect")
	detected, err := s.observeVantage(detectCtx, t)
	detectSpan.End()
	if err != nil {
		return nil, fmt.Errorf("dynamic_%s_pickup: pass %d: %w", t.label, pass, err)
	}
	if len(detected) == 0 {
		logger.Infof("dynamic %s pickup: pass %d/%d found nothing — trying next observe pose", t.label, pass, passes)
		return nil, nil
	}

	gripperPosition, err := s.gripperWorldPoint(ctx)
	if err != nil {
		return nil, fmt.Errorf("dynamic_%s_pickup: pass %d: %w", t.label, pass, err)
	}

	centroids := geom.Centroids(detected)
	merged := geom.MergeNearbyCentroids(centroids, observeDedupMm)
	ranked := geom.RankCentroidsByProximity(merged, gripperPosition)
	candidates, err := geom.ContainerCandidates(ranked, t.dims.boxDims(), containerYaw(t.grabRel), t.label)
	if err != nil {
		return nil, fmt.Errorf("dynamic_%s_pickup: pass %d: %w", t.label, pass, err)
	}
	logger.Infof("dynamic %s pickup: pass %d/%d — gripper=(x=%.1f, y=%.1f, z=%.1f) — %d candidate(s) (%d before merge), closest first:",
		t.label, pass, passes, gripperPosition.X, gripperPosition.Y, gripperPosition.Z, len(candidates), len(detected))
	for j, c := range candidates {
		logger.Infof("  rank[%d] world=(x=%.1f, y=%.1f, z=%.1f) distance=%.1fmm",
			j, c.Centroid.X, c.Centroid.Y, c.Centroid.Z, c.Centroid.Sub(gripperPosition).Norm())
	}
	return candidates, nil
}

func (s *beanjaminCoffee) areaShieldCollisions(shieldFrame string) []AllowedCollision {
	if shieldFrame == "" {
		return nil
	}
	out := []AllowedCollision{
		{Frame1: componentClaws, Frame2: shieldFrame},
		{Frame1: "gripper:claws", Frame2: shieldFrame},
		{Frame1: "gripper:case-gripper", Frame2: shieldFrame},
	}
	return append(out, s.scene().heldItemSurfaceCollisions([]AllowedCollision{
		{Frame1: heldItemFrameName, Frame2: shieldFrame},
	})...)
}

func (s *beanjaminCoffee) tryGrab(ctx, cancelCtx context.Context, t *pickupTarget, cand geom.Candidate) error {
	centroid := cand.Centroid
	if t.graspZFromGeom && cand.Geom != nil {
		geomZ := cand.Geom.Pose().Point().Z
		if geomZ != centroid.Z {
			s.activeOrderLogger().Infof("dynamic %s pickup: grasping at geometry-centroid Z %.1f (was detected-centroid Z %.1f)", t.label, geomZ, centroid.Z)
		}
		centroid.Z = geomZ
	}
	approachPD := &poseData{
		pose:          geom.PoseRelativeTo(centroid, relativePoseToSpatial(t.approachRel)),
		refFrame:      referenceframe.World,
		componentName: gripPoint,
	}
	grabPD := &poseData{
		pose:          geom.PoseRelativeTo(centroid, relativePoseToSpatial(t.grabRel)),
		refFrame:      referenceframe.World,
		componentName: gripPoint,
	}

	_, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return err
	}
	approachPlan, err := s.planToRawPose(ctx, fsInputs, approachPD, nil, 0, nil)
	if err != nil {
		return fmt.Errorf("plan approach to centroid (x=%.1f, y=%.1f, z=%.1f): %w", centroid.X, centroid.Y, centroid.Z, err)
	}
	approachEnd, err := s.planEndArmInputs(approachPlan)
	if err != nil {
		return fmt.Errorf("approach plan to centroid (x=%.1f, y=%.1f, z=%.1f): %w", centroid.X, centroid.Y, centroid.Z, err)
	}
	grabPlan, err := s.planToRawPose(ctx, s.withArmInputs(fsInputs, approachEnd), grabPD, defaultApproachConstraint, 0, s.areaShieldCollisions(t.shieldFrame))
	if err != nil {
		return fmt.Errorf("plan grab of centroid (x=%.1f, y=%.1f, z=%.1f): %w", centroid.X, centroid.Y, centroid.Z, err)
	}

	if err := s.executePlan(ctx, approachPlan, speedArmDefault); err != nil {
		return fmt.Errorf("approach centroid (x=%.1f, y=%.1f, z=%.1f): %w", centroid.X, centroid.Y, centroid.Z, err)
	}

	if err := s.gripper.Open(ctx, nil); err != nil {
		s.recoverToObserve(ctx, cancelCtx, t)
		return fmt.Errorf("open gripper for grab: %w", err)
	}
	time.Sleep(gripperPause)

	if err := s.executePlan(ctx, grabPlan, speedSlow); err != nil {
		s.retreatAndRecoverToObserve(ctx, cancelCtx, t, approachPD)
		return fmt.Errorf("grab centroid (x=%.1f, y=%.1f, z=%.1f): %w", centroid.X, centroid.Y, centroid.Z, err)
	}

	if err := s.grabAndVerifyHolding(ctx, t.label); err != nil {
		s.retreatAndRecoverToObserve(ctx, cancelCtx, t, approachPD)
		return fmt.Errorf("grab %s: %w", t.label, err)
	}

	geoms, err := t.heldGeometries(cand)
	if err == nil {
		err = s.attachDetectedGeometries(ctx, t.label, geoms)
	}
	if err != nil {
		s.activeOrderLogger().Warnf("dynamic %s pickup: attach geometry failed, continuing untracked: %v", t.label, err)
	}

	if err := s.retreatToApproach(ctx, t, approachPD); err != nil {
		return afterCommit(fmt.Errorf("retreat with %s grabbed (centroid x=%.1f, y=%.1f, z=%.1f): %w", t.label, centroid.X, centroid.Y, centroid.Z, err))
	}
	return nil
}

func (s *beanjaminCoffee) retreatToApproach(ctx context.Context, t *pickupTarget, approachPD *poseData) error {
	return s.moveToRawPose(ctx, approachPD, defaultApproachConstraint, s.areaShieldCollisions(t.shieldFrame), t.retreatSpeed)
}

// The retreat runs before the jaws close: closing at the grab pose would catch
// an item a snagged grab left between them (order 66936cfa).
func (s *beanjaminCoffee) retreatAndRecoverToObserve(ctx, cancelCtx context.Context, t *pickupTarget, approachPD *poseData) {
	if err := s.retreatToApproach(ctx, t, approachPD); err != nil {
		s.activeOrderLogger().Warnf("dynamic %s pickup: recover: retreat to the approach pose: %v", t.label, err)
		return
	}
	s.recoverToObserve(ctx, cancelCtx, t)
}

func (s *beanjaminCoffee) recoverToObserve(ctx, cancelCtx context.Context, t *pickupTarget) {
	logger := s.activeOrderLogger()
	if _, err := s.gripper.Grab(ctx, nil); err != nil {
		logger.Warnf("dynamic %s pickup: recover: close gripper: %v", t.label, err)
	}
	time.Sleep(gripperPause)

	observeStep := Step{PoseName: t.observeHomePose, PoseSwitch: t.observeSw}
	if err := s.executeStep(ctx, cancelCtx, observeStep); err != nil {
		logger.Warnf("dynamic %s pickup: recover to %q: %v", t.label, t.observeHomePose, err)
	}
}

func (s *beanjaminCoffee) pickCupDynamic(ctx, cancelCtx context.Context) error {
	return s.pickDynamic(ctx, cancelCtx, s.cupPickupTarget())
}

func (s *beanjaminCoffee) pickGlassDynamic(ctx, cancelCtx context.Context) error {
	return s.pickDynamic(ctx, cancelCtx, s.glassPickupTarget())
}

func (s *beanjaminCoffee) pickMugDynamic(ctx, cancelCtx context.Context) error {
	return s.pickDynamic(ctx, cancelCtx, s.mugPickupTarget())
}

func (s *beanjaminCoffee) announceAndWaitForRetry(ctx, cancelCtx context.Context, t *pickupTarget, prompt string) error {
	logger := s.activeOrderLogger()
	recoverStep := Step{PoseName: t.observeHomePose, PoseSwitch: t.observeSw}
	if mvErr := s.executeStep(ctx, cancelCtx, recoverStep); mvErr != nil {
		logger.Warnf("dynamic %s pickup: return to %q before retry wait: %v", t.label, t.observeHomePose, mvErr)
	}
	if sayErr := s.speaker.SayAlways(ctx, prompt); sayErr != nil {
		logger.Warnf("dynamic %s pickup: announcement failed: %v", t.label, sayErr)
	}
	select {
	case <-time.After(noItemRetryDelay):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("dynamic_%s_pickup: cancelled during retry wait: %w", t.label, ctx.Err())
	}
}

type sweepResult struct {
	grabbed  bool
	sawItem  bool
	lastGrab error
}

func (s *beanjaminCoffee) sweepAndGrab(ctx, cancelCtx context.Context, t *pickupTarget, poseNames []string) (sweepResult, error) {
	logger := s.activeOrderLogger()
	passes := len(poseNames)
	var res sweepResult
	for i, poseName := range poseNames {
		candidates, err := s.observeAtPose(ctx, cancelCtx, t, poseName, i+1, passes)
		if err != nil {
			return res, err
		}
		if len(candidates) == 0 {
			continue
		}
		res.sawItem = true

		logger.Infof("dynamic %s pickup: pass %d/%d — %d candidate(s) to try", t.label, i+1, passes, len(candidates))
		for j, cand := range candidates {
			grabErr := s.tryGrab(ctx, cancelCtx, t, cand)
			if grabErr == nil {
				res.grabbed = true
				return res, nil
			}

			if ctx.Err() != nil {
				return res, fmt.Errorf("dynamic_%s_pickup: cancelled: %w", t.label, grabErr)
			}
			if !planningFailedBeforeCommit(grabErr) && !errors.Is(grabErr, errGripMissed) {
				return res, grabErr
			}
			res.lastGrab = grabErr
			logger.Warnf("dynamic %s pickup: pass %d/%d candidate %d/%d failed (planning or grab miss) — trying next: %v",
				t.label, i+1, passes, j+1, len(candidates), grabErr)
		}
		logger.Infof("dynamic %s pickup: pass %d/%d — all %d candidate(s) at this vantage unreachable; continuing sweep to remaining pose(s)",
			t.label, i+1, passes, len(candidates))
	}
	return res, nil
}

func (s *beanjaminCoffee) pickDynamic(ctx, cancelCtx context.Context, t *pickupTarget) error {
	logger := s.activeOrderLogger()
	ctx, span := trace.StartSpan(ctx, "beanjamin::dynamic_pickup::"+t.label)
	defer span.End()

	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	if s.gripper == nil {
		return fmt.Errorf("dynamic_%s_pickup: no gripper configured", t.label)
	}
	release, err := s.syncRegion()
	if err != nil {
		return fmt.Errorf("dynamic_%s_pickup: %w", t.label, err)
	}
	defer release()

	poseNames, err := s.observationPoseNames(ctx, t.observeSw)
	if err != nil {
		return fmt.Errorf("dynamic_%s_pickup: %w", t.label, err)
	}

	maxAttempts := t.maxAttempts
	lastErr := fmt.Errorf("dynamic_%s_pickup: %w", t.label, errNoItemsDetected)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res, err := s.sweepAndGrab(ctx, cancelCtx, t, poseNames)
		if err != nil {
			return err
		}
		if res.grabbed {
			return nil
		}

		prompt, reason := t.noItemSpeak, "nothing detected at any observe pose"
		if res.sawItem {
			prompt, reason = t.unreachableSpeak, "all detected items unreachable"
			if res.lastGrab != nil {
				lastErr = res.lastGrab
			} else {
				lastErr = fmt.Errorf("dynamic_%s_pickup: items detected but none reachable", t.label)
			}
		} else {
			lastErr = fmt.Errorf("dynamic_%s_pickup: %w", t.label, errNoItemsDetected)
		}

		if attempt < maxAttempts {
			logger.Infof("dynamic %s pickup: %s on attempt %d/%d — prompting the customer and waiting %s before retry",
				t.label, reason, attempt, maxAttempts, noItemRetryDelay)
			if waitErr := s.announceAndWaitForRetry(ctx, cancelCtx, t, prompt); waitErr != nil {
				return waitErr
			}
		}
	}
	return fmt.Errorf("dynamic_%s_pickup: exhausted %d attempt(s); last error: %w", t.label, maxAttempts, lastErr)
}

const defaultCupPickupMaxAttempts = 3

func pickupMaxAttempts(configured int) int {
	return orDefault(configured, defaultCupPickupMaxAttempts)
}
