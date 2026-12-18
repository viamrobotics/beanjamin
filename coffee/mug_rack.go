package coffee

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/module/trace"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

const (
	// mugHooksShelfFrameName is the board the mugs hang against. mug_rack's
	// hooks are placed in its frame, so moving it moves them.
	mugHooksShelfFrameName = "mug-hooks-shelf"
	// cleanMugAreaShieldFrameName covers the hanging mugs in front of the
	// board: the claws may reach into it only to take a mug off its hook.
	cleanMugAreaShieldFrameName = "clean-mug-area-shield"

	// nextMugHookFile, under VIAM_MODULE_DATA, holds the hook the next mug
	// pickup tries first: the one after the hook the last mug came off.
	nextMugHookFile = "next-mug-hook"
)

// The claws wait for a hook mugRackApproachMm in front of its grab. Taking the
// mug off, they lift its handle off the hook, which sticks out about 30 mm from
// the board, in one straight move unhookUpMm up and unhookOutMm toward the arm,
// then level back to the approach distance. Lifting straight up first bumped
// the handle against the hook.
const (
	mugRackApproachMm = 120.0
	unhookUpMm        = 29.0
	unhookOutMm       = 40.0
)

func checkMugRackFrames(fs *referenceframe.FrameSystem) error {
	for _, name := range []string{mugHooksShelfFrameName, cleanMugAreaShieldFrameName} {
		if fs.Frame(name) == nil {
			return fmt.Errorf("can_serve_mug_drinks: frame %q is not in the frame system; add it as an obstacle", name)
		}
	}
	return nil
}

// pickMugFromRack takes a mug off the rack and leaves it upright in the claws.
// It tries every hook once, starting after the hook the last mug came off, and
// moves on from a hook it can't reach or whose grab closes on nothing. When no
// hook has a mug it asks for one from the mug_rack_wait pose and tries again,
// up to cup_pickup_max_attempts times.
func (s *beanjaminCoffee) pickMugFromRack(ctx, cancelCtx context.Context) error {
	ctx, span := trace.StartSpan(ctx, "beanjamin::mug_rack_pickup")
	defer span.End()
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	if s.gripper == nil {
		return errors.New("mug rack pickup: no gripper configured")
	}
	release, err := s.syncRegion()
	if err != nil {
		return fmt.Errorf("mug rack pickup: %w", err)
	}
	defer release()

	rack, err := s.mugRackPose(ctx)
	if err != nil {
		return fmt.Errorf("mug rack pickup: %w", err)
	}
	r := s.cfg.MugRack
	grabs := geom.RackGrabs(relativePoseToSpatial(r.FirstGrab), r.Rows, r.HooksPerRow, r.HookSpacingMm, r.RowSpacingMm)

	maxAttempts := pickupMaxAttempts(s.cfg.CupPickupMaxAttempts)
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		grabbed, err := s.tryMugHooks(ctx, cancelCtx, rack, grabs)
		if grabbed || !errors.Is(err, errNoMugOnRack) {
			return err
		}
		lastErr = err
		if attempt < maxAttempts {
			s.activeOrderLogger().Infof("mug rack pickup: no mug on any hook on attempt %d/%d — asking for one and waiting %s",
				attempt, maxAttempts, noItemRetryDelay)
			if err := s.executeStep(ctx, cancelCtx, Step{PoseName: clawPoseMugRackWait, PoseSwitch: s.clawsSw}); err != nil {
				return fmt.Errorf("mug rack pickup: move to %q: %w", clawPoseMugRackWait, err)
			}
			if err := s.sayAndWaitForRetry(ctx, pickupLabelMug,
				"I couldn't find a mug on the rack — please hang one on a hook. Trying again in 15 seconds."); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("mug rack pickup: exhausted %d attempt(s): %w", maxAttempts, lastErr)
}

var (
	errNoMugOnRack        = errors.New("no mug on any rack hook")
	errMugRackUnreachable = errors.New("no rack hook can be reached")
)

func (s *beanjaminCoffee) closeJawsAfterMiss(ctx context.Context) {
	if _, err := s.gripper.Grab(ctx, nil); err != nil {
		s.activeOrderLogger().Warnf("mug rack pickup: close the jaws after a miss: %v", err)
	}
	time.Sleep(gripperPause)
}

// cycleMugs takes a mug off the rack and serves it, over and over, until it is
// cancelled or a step fails.
func (s *beanjaminCoffee) cycleMugs(ctx, cancelCtx context.Context) error {
	for i := 1; ; i++ {
		if err := s.pickMugFromRack(ctx, cancelCtx); err != nil {
			return fmt.Errorf("cycle_mugs: mug %d: %w", i, err)
		}
		if _, err := s.placeHeldInServingArea(ctx, cancelCtx, nil, heldEmpty); err != nil {
			return fmt.Errorf("cycle_mugs: mug %d: %w", i, err)
		}
		s.activeOrderLogger().Infof("cycle_mugs: served mug %d", i)
	}
}

func (s *beanjaminCoffee) mugRackPose(ctx context.Context) (spatialmath.Pose, error) {
	fs, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return nil, err
	}
	pif := referenceframe.NewPoseInFrame(mugHooksShelfFrameName, spatialmath.NewZeroPose())
	tf, err := fs.Transform(fsInputs.ToLinearInputs(), pif, referenceframe.World)
	if err != nil {
		return nil, fmt.Errorf("transform %q to world: %w", mugHooksShelfFrameName, err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

// tryMugHooks tries each hook once, from s.nextMugHook on. When none gave a
// mug it reports errNoMugOnRack if at least one grab closed on nothing, and
// errMugRackUnreachable if no hook could be planned at all, which means the
// rack's config or obstacle is off, not that the rack is empty.
func (s *beanjaminCoffee) tryMugHooks(ctx, cancelCtx context.Context, rack spatialmath.Pose, grabs []spatialmath.Pose) (bool, error) {
	logger := s.activeOrderLogger()
	n := uint64(len(grabs))
	start := s.nextMugHook.get()
	var lastErr error
	missed := false
	for k := range n {
		i := (start + k) % n
		logger.Infof("mug rack pickup: trying hook %d (%d/%d)", i+1, k+1, n)
		err := s.takeMugOffHook(ctx, cancelCtx, rack, grabs[i])
		if err == nil {
			s.nextMugHook.set(logger, (i+1)%n)
			return true, nil
		}
		if ctx.Err() != nil {
			return false, fmt.Errorf("mug rack pickup: cancelled: %w", err)
		}
		if !planningFailedBeforeCommit(err) && !errors.Is(err, errGripMissed) {
			return false, fmt.Errorf("mug rack pickup: hook %d: %w", i+1, err)
		}
		missed = missed || errors.Is(err, errGripMissed)
		lastErr = fmt.Errorf("hook %d: %w", i+1, err)
		logger.Warnf("mug rack pickup: hook %d empty or unreachable — trying the next: %v", i+1, err)
	}
	if !missed {
		return false, fmt.Errorf("mug rack pickup: %w; last try: %w", errMugRackUnreachable, lastErr)
	}
	return false, fmt.Errorf("%w; last try: %w", errNoMugOnRack, lastErr)
}

// takeMugOffHook grabs the mug whose grab pose, in the rack's frame, is grab,
// lifts it off its hook and turns the claws back to levelGrasp, which stands the
// mug upright. A grab that misses leaves the claws at the hook's approach.
func (s *beanjaminCoffee) takeMugOffHook(ctx, cancelCtx context.Context, rack, grab spatialmath.Pose) error {
	inWorld := func(p r3.Vector, o spatialmath.Orientation) *poseData {
		return &poseData{
			pose:          spatialmath.Compose(rack, spatialmath.NewPose(p, o)),
			refFrame:      referenceframe.World,
			componentName: gripPoint,
		}
	}
	approach := inWorld(grab.Point().Add(r3.Vector{X: -mugRackApproachMm}), grab.Orientation())
	if err := s.reachAndGrab(ctx, pickupLabelMug, approach, inWorld(grab.Point(), grab.Orientation()),
		s.mugRackCollisions(), speedSlow, func() { s.closeJawsAfterMiss(ctx) }); err != nil {
		return err
	}
	if err := s.attachConfiguredMugGeometry(ctx); err != nil {
		s.activeOrderLogger().Warnf("mug rack pickup: model the held mug failed, continuing untracked: %v", err)
	}

	collisions := s.mugRackCollisions()
	legs := geom.UnhookRetreat(grab.Point(), unhookUpMm, unhookOutMm, mugRackApproachMm)
	for i, p := range legs {
		if err := s.moveToRawPose(ctx, inWorld(p, grab.Orientation()), defaultApproachConstraint, collisions, speedSlow); err != nil {
			return afterCommit(fmt.Errorf("unhook leg %d: %w", i+1, err))
		}
	}
	if err := s.moveToRawPose(ctx, inWorld(legs[len(legs)-1], levelGrasp), nil, nil, speedArmDefault); err != nil {
		return afterCommit(fmt.Errorf("turn the mug upright: %w", err))
	}
	return nil
}

func (s *beanjaminCoffee) mugRackCollisions() []AllowedCollision {
	return append(s.areaShieldCollisions(cleanMugAreaShieldFrameName),
		s.scene().heldItemSurfaceCollisions([]AllowedCollision{{Frame1: heldItemFrameName, Frame2: mugHooksShelfFrameName}})...)
}
