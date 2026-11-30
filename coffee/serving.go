package coffee

import (
	"context"
	"fmt"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"

	"beanjamin/coffee/geom"
)

func (s *beanjaminCoffee) setVesselForCoffee(ctx, cancelCtx context.Context, v vessel) error {
	name := "set_" + v.label + "_for_coffee"

	if err := v.pick(ctx, cancelCtx); err != nil {
		return err
	}

	placementApproach := Step{PoseName: v.underApproach, PoseSwitch: s.clawsSw}
	if err := s.executeStep(ctx, cancelCtx, placementApproach); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	readyStep := Step{PoseName: v.readyForCoffee, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint, Pause: shortPause, AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemMachineCollisions)}
	if err := s.executeStep(ctx, cancelCtx, readyStep); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	s.detachHeldGeometry()

	exitStep := Step{PoseName: v.underApproach, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint}
	if err := s.executeStep(ctx, cancelCtx, exitStep); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *beanjaminCoffee) setCupForCoffee(ctx, cancelCtx context.Context) error {
	return s.setVesselForCoffee(ctx, cancelCtx, s.cupVessel())
}

func (s *beanjaminCoffee) setMugForCoffee(ctx, cancelCtx context.Context) error {
	return s.setVesselForCoffee(ctx, cancelCtx, s.mugVessel())
}

func (s *beanjaminCoffee) placeFullCupOnShelf(ctx, cancelCtx context.Context) (int, error) {
	return s.placeHeldInServingArea(ctx, cancelCtx, s.grabBrewedCupFromMachine, heldFilled)
}

func (s *beanjaminCoffee) grabAndShelve(ctx, cancelCtx context.Context, grab grabDrink) (int, error) {
	return s.placeHeldInServingArea(ctx, cancelCtx, grab, heldFilled)
}

type heldContents int

const (
	heldFilled heldContents = iota
	heldEmpty
)

func (s *beanjaminCoffee) placeHeldInServingArea(ctx, cancelCtx context.Context, grab grabDrink, contents heldContents) (int, error) {
	return s.placeHeldInArea(ctx, cancelCtx, s.servingArea(), grab, contents)
}

func (s *beanjaminCoffee) placeHeldInArea(ctx, cancelCtx context.Context, area placementArea, grab grabDrink, contents heldContents) (int, error) {
	logger := s.activeOrderLogger()
	if s.gripper == nil {
		return -1, fmt.Errorf("place_in_%s: no gripper configured", area.frame)
	}

	slots, shelfTopZ, err := s.areaSlots(area)
	if err != nil {
		return -1, fmt.Errorf("place_in_%s: %w", area.frame, err)
	}

	n := len(slots)
	start := area.slots.get()
	var lastErr error
	for off := 0; off < n; off++ {
		idx := geom.SlotIndex(start+uint64(off), n)
		logger.Infof("place_in_%s: trying slot %d/%d", area.frame, idx+1, n)
		err := s.inChunk(fmt.Sprintf("place in slot %d", idx+1), func() error {
			if grab != nil {
				grabbed, err := s.handsOff(func() error { return grab(ctx, cancelCtx) })
				if grabbed {
					grab = nil
				}
				if err != nil {
					return err
				}
			}
			return s.tryDropCupInSlot(ctx, cancelCtx, area, slots[idx], shelfTopZ, contents)
		})
		if err == nil {
			area.slots.set(logger, start+uint64(off)+1)
			logger.Infof("place_in_%s: placed item in slot %d/%d", area.frame, idx+1, n)
			return idx, nil
		}
		lastErr = err

		if ctx.Err() != nil || cancelCtx.Err() != nil {
			return -1, fmt.Errorf("place_in_%s: cancelled: %w", area.frame, err)
		}

		if !planningFailedBeforeCommit(err) {
			return -1, fmt.Errorf("place_in_%s: %w", area.frame, err)
		}
		logger.Warnf("place_in_%s: slot %d/%d unreachable — trying next slot: %v", area.frame, idx+1, n, err)
	}
	return -1, fmt.Errorf("place_in_%s: all %d slot(s) unreachable; last error: %w", area.frame, n, lastErr)
}

func (s *beanjaminCoffee) tryDropCupInSlot(ctx, cancelCtx context.Context, area placementArea, tileWorld r3.Vector, shelfTopZ float64,
	contents heldContents,
) error {
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	logger := s.activeOrderLogger()
	dropAnchor := r3.Vector{
		X: tileWorld.X,
		Y: tileWorld.Y,
		Z: shelfTopZ + s.servingAreaDropZOffset(),
	}
	dropPose := geom.PoseRelativeTo(dropAnchor, relativePoseToSpatial(s.cfg.ServingGrabRelativePose))
	approachPose := geom.PoseRelativeTo(dropAnchor, relativePoseToSpatial(s.cfg.ServingApproachRelativePose))
	retreatPose := approachPose
	if s.cfg.ServingRetreatRelativePose != nil {
		retreatPose = geom.PoseRelativeTo(dropAnchor, relativePoseToSpatial(s.cfg.ServingRetreatRelativePose))
	}

	approachPD := &poseData{pose: approachPose, refFrame: referenceframe.World, componentName: gripPoint}
	dropPD := &poseData{pose: dropPose, refFrame: referenceframe.World, componentName: gripPoint}
	retreatPD := &poseData{pose: retreatPose, refFrame: referenceframe.World, componentName: gripPoint}
	logger.Infof("shelf placement: slot (x=%.1f, y=%.1f) drop_pose=%v approach_pose=%v retreat_pose=%v",
		tileWorld.X, tileWorld.Y, dropPose, approachPose, retreatPose)

	carry := func() error { return s.moveToRawPose(ctx, approachPD, nil, nil, nil) }
	if contents == heldFilled {
		carry = func() error { return s.carryHeldLevel(ctx, approachPD, nil, s.spillagePreventionMoveOptions()) }
	}
	if err := carry(); err != nil {
		return fmt.Errorf("approach slot (x=%.1f, y=%.1f): %w", tileWorld.X, tileWorld.Y, err)
	}

	descentCollisions := append([]AllowedCollision{}, s.scene().heldItemSurfaceCollisions(area.surfaceCollisions)...)
	descentCollisions = append(descentCollisions, s.areaShieldCollisions(area.shieldFrame)...)

	descentSpeed := s.slowMoveOptions()
	if contents == heldFilled {
		descentSpeed = s.spillagePreventionMoveOptions()
	}
	if err := s.moveToRawPose(ctx, dropPD, defaultApproachConstraint, descentCollisions, descentSpeed); err != nil {
		return fmt.Errorf("descend into slot (x=%.1f, y=%.1f): %w", tileWorld.X, tileWorld.Y, err)
	}

	if err := s.openGripper(ctx); err != nil {
		return fmt.Errorf("open gripper to release cup: %w", err)
	}
	s.detachHeldGeometry()

	if err := s.moveToRawPose(ctx, retreatPD, defaultApproachConstraint, s.areaShieldCollisions(area.shieldFrame), nil); err != nil {
		return afterCommit(fmt.Errorf("retreat after releasing cup (slot x=%.1f, y=%.1f): %w", tileWorld.X, tileWorld.Y, err))
	}

	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("close gripper after release: %w", err)
	}
	return nil
}
