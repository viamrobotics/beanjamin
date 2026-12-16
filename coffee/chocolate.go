package coffee

import (
	"context"
	"fmt"
	"time"

	"go.viam.com/rdk/referenceframe"
)

const (
	frameChocolateDispenser = "chocolate-dispenser"
	// frameChocolateLever covers the lever's whole swing, both sides, so the
	// claws may touch it only while they push it.
	frameChocolateLever = "chocolate-lever"

	// chocolateLeverRightKey is the usage-sensor field recording where the
	// lever stands: 1 pushed to the right, 0 (or missing) pushed to the left.
	// No refill button resets it, unlike chocolate_doses.
	chocolateLeverRightKey = "chocolate_lever_right"
	chocolateDosesKey      = "chocolate_doses"

	chocolatePowderFallPause = time.Second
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

func (l leverSide) pushPose() string { return "chocolate_lever_" + l.String() }

func (l leverSide) reading() float64 {
	if l == leverRight {
		return 1
	}
	return 0
}

func checkChocolateFrames(fs *referenceframe.FrameSystem) error {
	for _, name := range []string{frameChocolateDispenser, frameChocolateLever} {
		if fs.Frame(name) == nil {
			return fmt.Errorf("can_serve_hot_chocolate: frame %q is not in the frame system; add it as an obstacle", name)
		}
	}
	return nil
}

func (s *beanjaminCoffee) chocolateLeverStands(ctx context.Context) (leverSide, error) {
	readings, err := s.usageSensor.Readings(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("read the chocolate lever's side from the usage sensor: %w", err)
	}
	v, ok := numericReading(readings[chocolateLeverRightKey])
	if !ok {
		return 0, fmt.Errorf("usage sensor %s = %#v is not numeric", chocolateLeverRightKey, readings[chocolateLeverRightKey])
	}
	if v == 1 {
		return leverRight, nil
	}
	return leverLeft, nil
}

// addChocolate doses the mug standing under the dispenser by pushing the lever
// away from the side it stands on.
func (s *beanjaminCoffee) addChocolate(ctx, cancelCtx context.Context) error {
	stands, err := s.chocolateLeverStands(ctx)
	if err != nil {
		return fmt.Errorf("add_chocolate: %w", err)
	}
	if err := s.pushChocolateLever(ctx, cancelCtx, stands.other()); err != nil {
		return err
	}
	s.countUsage(ctx, "chocolate", chocolateDosesKey, 1)
	return nil
}

// pushChocolateLever pushes the lever to the given side with closed claws and
// records that it stands there. Pushing it to the side it already stands on
// dispenses nothing, so an operator can use it to resync the recorded side.
func (s *beanjaminCoffee) pushChocolateLever(ctx, cancelCtx context.Context, to leverSide) error {
	label := "push_chocolate_lever_" + to.String()
	if err := s.runSteps(ctx, cancelCtx, label,
		Step{PoseName: to.approachPose(), PoseSwitch: s.clawsSw},
		Step{PoseName: to.pushPose(), PoseSwitch: s.clawsSw, Pause: chocolatePowderFallPause,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: chocolateLeverCollisions},
		Step{PoseName: to.approachPose(), PoseSwitch: s.clawsSw,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: chocolateLeverCollisions},
	); err != nil {
		return err
	}
	s.handOffEffect(func() {
		s.setSensorReading(ctx, s.usageSensor, "chocolate lever", chocolateLeverRightKey, to.reading())
	})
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
