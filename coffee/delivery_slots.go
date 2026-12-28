package coffee

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/vision/detection3d"

	"beanjamin/coffee/geom"
)

const (
	defaultDeliverySlotTagOffsetMm = 75.0
	defaultDeliveryCartWaitSec     = 30.0
	defaultDeliverySlotSearchSec   = 20.0
	deliverySlotRetryPause         = time.Second

	deliveryCartPollInterval = time.Second
	deliverySlotLabel        = "delivery-slot"

	deliveryAreaFrameName = "delivery-area"
)

type deliverySlot struct {
	point r3.Vector
	tagID int
}

func (s *beanjaminCoffee) deliverySlotTagOffsetMm() float64 {
	return orDefault(s.cfg.DeliverySlotTagOffsetMm, defaultDeliverySlotTagOffsetMm)
}

func (s *beanjaminCoffee) deliveryCartWait() time.Duration {
	return time.Duration(orDefault(s.cfg.DeliveryCartWaitSec, defaultDeliveryCartWaitSec) * float64(time.Second))
}

func (s *beanjaminCoffee) deliverySlotSearch() time.Duration {
	return time.Duration(orDefault(s.cfg.DeliverySlotSearchSec, defaultDeliverySlotSearchSec) * float64(time.Second))
}

func (s *beanjaminCoffee) locateCartSlot(ctx, cancelCtx context.Context, orderID string) (slot deliverySlot, found bool, err error) {
	logger := s.activeOrderLogger()
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	if !s.waitForCart(ctx, orderID) {
		if ctx.Err() != nil {
			return deliverySlot{}, false, ctx.Err()
		}
		logger.Infof("delivery cart: not docked after %s — serving on the shelf", s.deliveryCartWait())
		return deliverySlot{}, false, nil
	}
	s.delivery.markReadyForCart(orderID)
	slot, found, err = s.findDeliverySlot(ctx, cancelCtx, s.deliverySlotSearch(), skipDetectFailures)
	if err == nil && !found {
		logger.Warnf("delivery cart: no slot detected within %s — serving on the shelf", s.deliverySlotSearch())
	}
	return slot, found, err
}

func (s *beanjaminCoffee) deliveryAreaCollisions() []AllowedCollision {
	out := []AllowedCollision{
		{Frame1: componentClaws, Frame2: deliveryAreaFrameName},
		{Frame1: "gripper:claws", Frame2: deliveryAreaFrameName},
		{Frame1: "gripper:case-gripper", Frame2: deliveryAreaFrameName},
	}
	return append(out, s.scene().heldItemSurfaceCollisions([]AllowedCollision{
		{Frame1: heldItemFrameName, Frame2: deliveryAreaFrameName},
	})...)
}

func (s *beanjaminCoffee) placeHeldInCart(ctx, cancelCtx context.Context, slot deliverySlot, onRelease func()) (placed bool, err error) {
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	var released, handed bool
	err = s.inChunk("place in delivery cart", func() error {
		var dropErr error
		handed, dropErr = s.handsOff(func() error {
			var err error
			released, err = s.dropHeldInDeliverySlot(ctx, slot, onRelease)
			return err
		})
		return dropErr
	})
	if !handed && planningFailedBeforeCommit(err) {
		released = false
	}
	if released {
		if err != nil {
			return true, fmt.Errorf("place_in_cart: %w", err)
		}
		return true, nil
	}
	if planningFailedBeforeCommit(err) {
		s.activeOrderLogger().Warnf("delivery cart: slot at %v unreachable — serving on the shelf: %v", slot.point, err)
		return false, nil
	}
	return false, fmt.Errorf("place_in_cart: %w", err)
}

func (s *beanjaminCoffee) waitForCart(ctx context.Context, orderID string) bool {
	if s.replay != nil {
		return s.replay.cartDocked()
	}
	docked := s.pollForCart(ctx, orderID)
	s.recorder.noteCartDocked(docked)
	return docked
}

// pollForCart is waitForCart on a machine.
func (s *beanjaminCoffee) pollForCart(ctx context.Context, orderID string) bool {
	timeout := s.deliveryHeartbeatTimeout()
	deadline := time.Now().Add(s.deliveryCartWait())
	for {
		if s.delivery.dockedFor(orderID, timeout) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(deliveryCartPollInterval):
		}
	}
}

type detectFailures int

const (
	skipDetectFailures detectFailures = iota
	returnDetectFailures
)

func (s *beanjaminCoffee) findDeliverySlot(ctx, cancelCtx context.Context, searchFor time.Duration, onDetectErr detectFailures) (deliverySlot, bool, error) {
	poseNames, err := s.observationPoseNames(ctx, s.deliveryCartObserveSw)
	if err != nil {
		return deliverySlot{}, false, fmt.Errorf("delivery cart: %w", err)
	}
	deadline := time.Now().Add(searchFor)
	for pass := 1; ; pass++ {
		slot, found, err := s.observeDeliverySlotPass(ctx, cancelCtx, poseNames, pass, onDetectErr)
		if err != nil || found {
			return slot, found, err
		}
		if !time.Now().Add(deliverySlotRetryPause).Before(deadline) {
			return deliverySlot{}, false, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return deliverySlot{}, false, ctx.Err()
		case <-s.after(deliverySlotRetryPause):
		}
	}
}

func (s *beanjaminCoffee) observeDeliverySlotPass(
	ctx, cancelCtx context.Context, poseNames []string, pass int, onDetectErr detectFailures,
) (deliverySlot, bool, error) {
	logger := s.activeOrderLogger()
	for i, name := range poseNames {
		logger.Infof("delivery cart: pass %d, observe pose %d/%d %q", pass, i+1, len(poseNames), name)
		step := Step{PoseName: name, PoseSwitch: s.deliveryCartObserveSw, Pause: shortPause}
		if err := s.executeStep(ctx, cancelCtx, step); err != nil {
			if planningFailedBeforeCommit(err) {
				logger.Warnf("delivery cart: observe pose %q unreachable, skipping: %v", name, err)
				continue
			}
			return deliverySlot{}, false, fmt.Errorf("delivery cart: %w", err)
		}
		if err := s.settle(); err != nil {
			return deliverySlot{}, false, err
		}

		slots, err := s.detectDeliverySlots(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return deliverySlot{}, false, ctx.Err()
			}
			if onDetectErr == returnDetectFailures {
				return deliverySlot{}, false, fmt.Errorf("observe pose %q: %w", name, err)
			}
			logger.Warnf("delivery cart: slot detection failed at %q: %v", name, err)
			continue
		}
		if len(slots) == 0 {
			logger.Infof("delivery cart: no slot seen from %q", name)
			continue
		}
		gripper, err := s.gripperWorldPoint(ctx)
		if err != nil {
			return deliverySlot{}, false, err
		}
		slot := closestDeliverySlot(slots, gripper)
		logger.Infof("delivery cart: %d slot(s) seen from %q; using tag %d at (x=%.1f, y=%.1f, z=%.1f)",
			len(slots), name, slot.tagID, slot.point.X, slot.point.Y, slot.point.Z)
		return slot, true, nil
	}
	return deliverySlot{}, false, ctx.Err()
}

func (s *beanjaminCoffee) detectDeliverySlots(ctx context.Context) ([]deliverySlot, error) {
	logger := s.activeOrderLogger()
	// An empty camera name makes the service use its own configured camera.
	detections, err := s.deliverySlotsVision.GetDetections3D(ctx, "", nil)
	if err != nil {
		return nil, fmt.Errorf("delivery cart: detect slots: %w", err)
	}
	if len(detections) == 0 {
		return nil, nil
	}
	fs, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return nil, err
	}
	linearInputs := fsInputs.ToLinearInputs()

	slots := make([]deliverySlot, 0, len(detections))
	snapshot := make([]detectionSnapshotItem, 0, len(detections))
	for i, det := range detections {
		if len(det.Transforms) == 0 {
			continue
		}
		root := det.Transforms[0]
		tf, err := fs.Transform(linearInputs, root.PoseInFrame, referenceframe.World)
		if err != nil {
			return nil, fmt.Errorf("delivery cart: lift detection %d from %q to world: %w", i, root.Parent(), err)
		}
		tagWorld := tf.(*referenceframe.PoseInFrame).Pose()
		tagID, ok := detectionTagID(det)
		if !ok {
			logger.Warnf("delivery cart: detection %q carries no numeric tag id; reporting slot -1", root.Name())
		}
		slots = append(slots, deliverySlot{point: deliverySlotPoint(tagWorld, s.deliverySlotTagOffsetMm()), tagID: tagID})
		if g := root.Geometry(); g != nil {
			snapshot = append(snapshot, detectionSnapshotItem{box: g.Transform(tagWorld)})
		}
	}
	s.saveDetectionSnapshot(deliverySlotLabel, fs, fsInputs, spatialmath.NewZeroPose(), snapshot)
	return slots, nil
}

func detectionTagID(det *detection3d.Detection) (int, bool) {
	if len(det.Classifications) == 0 {
		return -1, false
	}
	id, err := strconv.Atoi(det.Classifications[0].Label())
	if err != nil {
		return -1, false
	}
	return id, true
}

func deliverySlotPoint(tagWorld spatialmath.Pose, offsetMm float64) r3.Vector {
	return spatialmath.Compose(tagWorld, spatialmath.NewPoseFromPoint(r3.Vector{Y: offsetMm})).Point()
}

func closestDeliverySlot(slots []deliverySlot, gripper r3.Vector) deliverySlot {
	best := slots[0]
	for _, slot := range slots[1:] {
		if slot.point.Sub(gripper).Norm() < best.point.Sub(gripper).Norm() {
			best = slot
		}
	}
	return best
}

func (s *beanjaminCoffee) deliverySlotPoses(slot deliverySlot) (approach, release, retreat *poseData, err error) {
	sc := s.scene()
	depth, ok := sc.heldItemBottomDepthMm()
	if !ok {
		return nil, nil, nil, fmt.Errorf("%w: no container is modeled in the gripper to set down by its bottom", errMotionPlanning)
	}
	anchor := slot.point.Add(r3.Vector{Z: depth})
	heldPose := func(rel *RelativePose) *poseData {
		return &poseData{
			pose:          geom.PoseRelativeTo(anchor, relativePoseToSpatial(rel)),
			refFrame:      referenceframe.World,
			componentName: heldItemFrameName,
		}
	}
	approach = heldPose(s.cfg.DeliverySlotApproachRelativePose)
	release = heldPose(s.cfg.DeliverySlotReleaseRelativePose)
	retreatPose, err := carryGoalForMoveFrame(sc.fs, referenceframe.NewZeroInputs(sc.fs), approach, gripPoint)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("grip-point pose over the slot: %w", err)
	}
	retreat = &poseData{pose: retreatPose, refFrame: referenceframe.World, componentName: gripPoint}
	s.activeOrderLogger().Infof("delivery cart: slot %v, container bottom %.1fmm below the grip point: approach_pose=%v release_pose=%v",
		slot.point, depth, approach.pose, release.pose)
	return approach, release, retreat, nil
}

func (s *beanjaminCoffee) dropHeldInDeliverySlot(ctx context.Context, slot deliverySlot, onRelease func()) (released bool, err error) {
	approach, release, retreat, err := s.deliverySlotPoses(slot)
	if err != nil {
		return false, err
	}

	if err := s.carryHeldLevel(ctx, approach, nil, speedSpillagePrevention); err != nil {
		return false, fmt.Errorf("approach slot: %w", err)
	}
	if err := s.moveToRawPose(ctx, release, defaultApproachConstraint, s.deliveryAreaCollisions(), speedSpillagePrevention); err != nil {
		return false, fmt.Errorf("descend into slot: %w", err)
	}

	if err := s.openGripper(ctx); err != nil {
		return false, afterCommit(fmt.Errorf("open gripper to release drink: %w", err))
	}
	s.detachHeldGeometry()
	if onRelease != nil {
		s.handOffEffect(onRelease)
	}

	if err := s.moveToRawPose(ctx, retreat, defaultApproachConstraint, s.deliveryAreaCollisions(), speedArmDefault); err != nil {
		return true, fmt.Errorf("retreat from slot: %w", err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return true, fmt.Errorf("close gripper after release: %w", err)
	}
	return true, nil
}
