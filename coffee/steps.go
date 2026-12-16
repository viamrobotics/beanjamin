package coffee

import (
	"context"
	"fmt"
	"slices"
	"time"

	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/referenceframe"
)

const (
	shortPause   = 100 * time.Millisecond
	gripperPause = 500 * time.Millisecond
	pourPause    = 3 * time.Second
)

// StepLinearConstraint keeps a step's motion close to the straight line between
// its start and goal poses, within the given translation and orientation
// tolerances.
type StepLinearConstraint struct {
	LineToleranceMm          float64
	OrientationToleranceDegs float64
}

// AllowedCollision is a pair of frames permitted to touch during a step, for
// contact phases such as locking the portafilter or pressing a button.
type AllowedCollision struct {
	Frame1 string
	Frame2 string
}

// StepMoveOptions caps the arm's joint velocity and acceleration for a motion.
// A nil *StepMoveOptions runs at the arm's own default speed.
type StepMoveOptions struct {
	MaxVelDegsPerSec  float64
	MaxAccDegsPerSec2 float64
}

type moveSpeed int

const (
	speedArmDefault moveSpeed = iota
	speedSlow
	speedSpillagePrevention
	speedPour
)

// Step is one arm motion in a brew phase, run by executeStep: a move to
// PoseName (read from PoseSwitch), optionally shaped as a pivot, a circular
// motion, or a level no-spill carry, followed by Pause.
type Step struct {
	PoseName            string
	Pause               time.Duration
	LinearConstraint    *StepLinearConstraint
	Speed               moveSpeed
	AllowedCollisions   []AllowedCollision
	PivotFromPose       string
	PivotDegreesPerStep float64

	// PivotExtraDegrees rotates past PoseName by this much along the same axis,
	// then unwinds back onto it — all in one planned trajectory. It compensates
	// for the gripper slipping on the portafilter handle while the bayonet is
	// under load: the arm must over-rotate for the filter to seat, and the
	// unwind re-zeroes the grip, since a seated filter out-holds the claws so
	// the handle slides back through them.
	PivotExtraDegrees float64

	// ArcFromPose sweeps from that pose to PoseName along a circular arc in a
	// horizontal plane, around the vertical axis through ArcCenterFrame's
	// origin, with a waypoint every ArcDegreesPerStep. The two poses must
	// stand at the same height and distance from that axis; the claws' turn
	// between their orientations is spread along the arc.
	ArcFromPose       string
	ArcCenterFrame    string
	ArcDegreesPerStep float64

	// NoSpill routes this step's move through the level carry (carryHeldLevel)
	// rather than a direct plan.
	NoSpill bool

	// OrientationToleranceDegs, when set, keeps the moving frame's orientation
	// within this many degrees of the direct start-to-goal reorientation for the
	// whole path of a direct move, so a free traverse can't tip what it carries.
	OrientationToleranceDegs float64

	PoseSwitch toggleswitch.Switch

	// Circular motion: move in small circles around PoseName to distribute
	// material (e.g. coffee grounds) evenly. The motion continues until
	// CircularDurationSec is exceeded.
	CircularRadiusMm     float64
	CircularDurationSec  float64
	CircularPointsPerRev int
}

func (s *beanjaminCoffee) runSteps(ctx, cancelCtx context.Context, label string, steps ...Step) error {
	return s.inChunk(label, func() error {
		for _, step := range steps {
			if err := s.executeStep(ctx, cancelCtx, step); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		}
		return nil
	})
}

func (s *beanjaminCoffee) executeStep(ctx, cancelCtx context.Context, step Step) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, ctx.Err())
	case <-cancelCtx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, cancelCtx.Err())
	default:
	}
	return s.addMotion(ctx, cancelCtx, step.PoseName, chunkOp{pause: step.Pause},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			return s.stepMotion(ctx, step, start)
		})
}

const (
	stepGrinding             = "Grinding"
	stepTamping              = "Tamping"
	stepLockingPortafilter   = "Locking portafilter"
	stepReleasingFilter      = "Releasing filter"
	stepPlacingCup           = "Placing cup"
	stepBrewing              = "Brewing"
	stepServing              = "Serving"
	stepGrabbingFilter       = "Grabbing filter"
	stepUnlockingPortafilter = "Unlocking portafilter"
	stepCleaning             = "Cleaning"
	stepAddingMilk           = "Adding milk"
	stepPlacingMug           = "Placing mug"
	stepAddingHotWater       = "Adding hot water"
	stepAddingSpice          = "Adding spice"
	stepAddingChocolate      = "Adding chocolate"
	stepFinishingUp          = "Finishing up"
	stepKeepAlive            = "Keep-alive purge"
)

type phaseSlot struct {
	steps []string
	then  []string
}

type phasePlan struct {
	slots      []phaseSlot
	unnumbered []string
}

var drinkPhases = phasePlan{
	slots: []phaseSlot{
		{steps: []string{stepGrinding}},
		{steps: []string{stepTamping}},
		{steps: []string{stepLockingPortafilter}},
		{steps: []string{stepReleasingFilter}},
		{steps: []string{stepPlacingCup, stepPlacingMug}},
		{steps: []string{stepBrewing}, then: []string{stepServing, stepAddingHotWater}},
		{steps: []string{stepGrabbingFilter}},
		{steps: []string{stepUnlockingPortafilter}},
		{steps: []string{stepFinishingUp}},
	},
	unnumbered: []string{stepCleaning},
}

var hotWaterPhases = phasePlan{
	slots: []phaseSlot{
		{steps: []string{stepLockingPortafilter}},
		{steps: []string{stepReleasingFilter}},
		{steps: []string{stepPlacingMug}},
		{steps: []string{stepAddingHotWater}},
		{steps: []string{stepServing}},
		{steps: []string{stepGrabbingFilter}},
		{steps: []string{stepUnlockingPortafilter}},
		{steps: []string{stepFinishingUp}},
	},
}

var hotChocolatePhases = phasePlan{
	slots: []phaseSlot{
		{steps: []string{stepLockingPortafilter}},
		{steps: []string{stepReleasingFilter}},
		{steps: []string{stepPlacingMug}},
		{steps: []string{stepAddingChocolate}},
		{steps: []string{stepAddingHotWater}},
		{steps: []string{stepServing}},
		{steps: []string{stepGrabbingFilter}},
		{steps: []string{stepUnlockingPortafilter}},
		{steps: []string{stepFinishingUp}},
	},
}

func (p phasePlan) progress(step, detail string) string {
	if slices.Contains(p.unnumbered, step) {
		return "post: " + detail
	}
	total := len(p.slots)
	for i, slot := range p.slots {
		if slices.Contains(slot.steps, step) {
			return fmt.Sprintf("step %d/%d: %s", i+1, total, detail)
		}
		if j := slices.Index(slot.then, step); j >= 0 {
			return fmt.Sprintf("step %d%c/%d: %s", i+1, rune('b'+j), total, detail)
		}
	}
	return fmt.Sprintf("step ?/%d: %s", total, detail)
}

func (s *beanjaminCoffee) setStep(step string) {
	s.handOffEffect(func() { s.setStepNow(step) })
}

func (s *beanjaminCoffee) setStepNow(step string) {
	s.currentStep.Store(step)
	s.queue.SetCurrentStep(step)
}
