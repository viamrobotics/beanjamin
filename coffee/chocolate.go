package coffee

import (
	"context"
	"fmt"
	"time"

	"go.viam.com/rdk/referenceframe"
)

const (
	// frameChocolateStation is the plate the mug stands on under the dispenser.
	frameChocolateStation   = "chocolate-station"
	frameChocolateDispenser = "chocolate-dispenser"
	// frameChocolateLever covers the lever's whole swing, both sides, so the
	// claws may touch it only while they push it. Its origin sits on the
	// lever's vertical pivot axis: the push sweeps the claws around it.
	frameChocolateLever = "chocolate-lever"

	// chocolateLeverFile, under VIAM_MODULE_DATA, holds the side the lever
	// stands on: 1 pushed to the right, 0 (or missing) pushed to the left.
	chocolateLeverFile = "chocolate-lever-side"
	chocolateDosesKey  = "chocolate_doses"

	chocolateLeverArcDegreesPerStep = 3.0
	chocolatePowderFallPause        = time.Second
)

// leverSide is a side the dispenser's lateral lever is pushed to. The lever
// stays where it was pushed, and each push the other way gives one dose.
type leverSide int

const (
	leverLeft leverSide = iota
	leverRight
)

func (l leverSide) String() string {
	if l == leverRight {
		return "right"
	}
	return "left"
}

func (l leverSide) other() leverSide {
	if l == leverRight {
		return leverLeft
	}
	return leverRight
}

func (l leverSide) approachPose() string { return "chocolate_lever_" + l.String() + "_approach" }

// leverPose is where the claws meet the lever standing on this side.
func (l leverSide) leverPose() string { return "chocolate_lever_" + l.String() }

func (l leverSide) stored() uint64 {
	if l == leverRight {
		return 1
	}
	return 0
}

func storedLeverSide(v uint64) leverSide {
	if v == 1 {
		return leverRight
	}
	return leverLeft
}

func checkChocolateFrames(fs *referenceframe.FrameSystem) error {
	for _, name := range []string{frameChocolateStation, frameChocolateDispenser, frameChocolateLever} {
		if fs.Frame(name) == nil {
			return fmt.Errorf("can_serve_hot_chocolate: frame %q is not in the frame system; add it as an obstacle", name)
		}
	}
	return nil
}

// addChocolate doses the mug standing under the dispenser by pushing the lever
// over to the side it does not stand on.
func (s *beanjaminCoffee) addChocolate(ctx, cancelCtx context.Context) error {
	stands := storedLeverSide(s.chocolateLever.get())
	if err := s.pushChocolateLever(ctx, cancelCtx, stands.other()); err != nil {
		return err
	}
	s.countUsage(ctx, "chocolate", chocolateDosesKey, 1)
	return nil
}

// pushChocolateLever pushes the lever from the other side over to the given
// one with closed claws, and records that it stands there once the push has
// run: in at the approach, onto the lever, around the pivot in a horizontal
// arc, and out on the far side.
func (s *beanjaminCoffee) pushChocolateLever(ctx, cancelCtx context.Context, to leverSide) error {
	from := to.other()
	if err := s.runSteps(ctx, cancelCtx, "push_chocolate_lever_"+to.String(),
		Step{PoseName: from.approachPose(), PoseSwitch: s.clawsSw},
		Step{PoseName: from.leverPose(), PoseSwitch: s.clawsSw,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: chocolateLeverCollisions},
		Step{PoseName: to.leverPose(), PoseSwitch: s.clawsSw, Pause: chocolatePowderFallPause,
			ArcFromPose: from.leverPose(), ArcCenterFrame: frameChocolateLever, ArcDegreesPerStep: chocolateLeverArcDegreesPerStep,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: chocolateLeverCollisions},
		Step{PoseName: to.approachPose(), PoseSwitch: s.clawsSw,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: chocolateLeverCollisions},
	); err != nil {
		return err
	}
	s.handOffEffect(func() { s.chocolateLever.set(s.logger, to.stored()) })
	return nil
}

// chocolateIntoMug doses the mug set down under the dispenser and carries it
// on to the hot water.
func (s *beanjaminCoffee) chocolateIntoMug(ctx, cancelCtx context.Context) error {
	if err := s.addChocolate(ctx, cancelCtx); err != nil {
		return err
	}
	if err := s.regrabMugAt(ctx, cancelCtx, chocolateStation); err != nil {
		return err
	}
	return s.carryMugTo(ctx, cancelCtx, waterStation)
}
