package coffee

import (
	"context"
	"fmt"
	"time"
)

// areaShieldCollisions lets the claws, and the held item if one is attached at
// the time of the call, reach into shieldFrame. Build it for each move: a list
// built before a grab leaves out the item grabbed.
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

// reachAndGrab plans the move to approachPD and the straight move on to grabPD
// together before running either, so an unreachable grab fails without moving
// the arm (planningFailedBeforeCommit). Then it opens the jaws, moves in slowly
// and closes them, reporting errGripMissed when they close on nothing. After a
// failed grab the claws back out to approachPD before recover runs; recover also
// runs when the jaws fail to open at the approach.
func (s *beanjaminCoffee) reachAndGrab(
	ctx context.Context, label string, approachPD, grabPD *poseData,
	grabCollisions []AllowedCollision, retreatSpeed moveSpeed, recover func(),
) error {
	_, fsInputs, err := s.armOnlyInputs(ctx)
	if err != nil {
		return err
	}
	approachPlan, err := s.planToRawPose(ctx, fsInputs, approachPD, nil, 0, nil)
	if err != nil {
		return fmt.Errorf("plan approach: %w", err)
	}
	approachEnd, err := s.planEndArmInputs(approachPlan)
	if err != nil {
		return fmt.Errorf("approach plan: %w", err)
	}
	grabPlan, err := s.planToRawPose(ctx, s.withArmInputs(fsInputs, approachEnd), grabPD, defaultApproachConstraint, 0, grabCollisions)
	if err != nil {
		return fmt.Errorf("plan grab: %w", err)
	}

	if err := s.executePlan(ctx, approachPlan, speedArmDefault); err != nil {
		return fmt.Errorf("approach: %w", err)
	}
	if err := s.gripper.Open(ctx, nil); err != nil {
		recover()
		return fmt.Errorf("open gripper for grab: %w", err)
	}
	time.Sleep(gripperPause)

	// The claws back out before recover closes the jaws: closing at the grab
	// pose would catch an item a snagged grab left between them (order 66936cfa).
	backOut := func() {
		if err := s.moveToRawPose(ctx, approachPD, defaultApproachConstraint, grabCollisions, retreatSpeed); err != nil {
			s.activeOrderLogger().Warnf("%s pickup: recover: retreat to the approach pose: %v", label, err)
			return
		}
		recover()
	}
	if err := s.executePlan(ctx, grabPlan, speedSlow); err != nil {
		backOut()
		return fmt.Errorf("grab: %w", err)
	}
	if err := s.grabAndVerifyHolding(ctx, label); err != nil {
		backOut()
		return fmt.Errorf("grab %s: %w", label, err)
	}
	return nil
}

func (s *beanjaminCoffee) sayAndWaitForRetry(ctx context.Context, label, prompt string) error {
	if sayErr := s.speaker.SayAlways(ctx, prompt); sayErr != nil {
		s.activeOrderLogger().Warnf("%s pickup: announcement failed: %v", label, sayErr)
	}
	select {
	case <-time.After(noItemRetryDelay):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s pickup: cancelled during retry wait: %w", label, ctx.Err())
	}
}
