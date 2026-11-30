package coffee

import (
	"context"
	"fmt"
	"math"
	"time"

	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

const milkAreaShieldFrameName = "fridge"

func (s *beanjaminCoffee) requireMilk(action string) error {
	if !s.cfg.CanServeIcedLatte {
		return fmt.Errorf("%s: milk is not configured on this machine (set can_serve_iced_latte)", action)
	}
	return nil
}

func (s *beanjaminCoffee) firstMilk() string {
	if len(s.cfg.MilkOptions) == 0 {
		return ""
	}
	return s.cfg.MilkOptions[0].Name
}

func (s *beanjaminCoffee) milkSpot(milk string) (string, error) {
	for _, m := range s.cfg.MilkOptions {
		if m.Name == milk {
			return m.Spot, nil
		}
	}
	return "", fmt.Errorf("unknown milk %q", milk)
}

func (s *beanjaminCoffee) addMilk(ctx, cancelCtx context.Context, milk string) error {
	if err := s.requireMilk("add_milk"); err != nil {
		return err
	}
	if err := s.openDoor(ctx, cancelCtx); err != nil {
		return s.milkStepErr(milk, err)
	}
	s.setStep(stepAddingMilk)
	if err := s.inChunk("fetch, pour and return milk", func() error {
		if err := s.fetchMilkBottle(ctx, cancelCtx, milk); err != nil {
			return err
		}
		if err := s.pourMilk(ctx, cancelCtx); err != nil {
			return err
		}
		return s.returnMilkBottle(ctx, cancelCtx)
	}); err != nil {
		return s.milkStepErr(milk, err)
	}
	if err := s.closeDoor(ctx, cancelCtx); err != nil {
		return s.milkStepErr(milk, err)
	}
	return nil
}

func (s *beanjaminCoffee) fridgeLinearStep(pose string, moveOpts *StepMoveOptions) Step {
	return Step{PoseName: pose, PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint,
		Pause: shortPause, AllowedCollisions: s.areaShieldCollisions(milkAreaShieldFrameName),
		MoveOptions: moveOpts}
}

func (s *beanjaminCoffee) attachMilkBottleGeometry(ctx context.Context) error {
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	dims := s.cfg.MilkBottleDimensions
	var baseBelowGripMm float64
	if err := s.editScene(func(sc *sceneState) error {
		var err error
		baseBelowGripMm, err = sc.attachMilkBottle(at, dims)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("attached the held milk bottle (%.0f×%.0f mm) on the surface beneath it: base %.1fmm below the grip point",
		dims.DiameterMm, dims.HeightMm, baseBelowGripMm)
	return nil
}

func (sc *sceneState) attachMilkBottle(at placement, dims *ContainerDimensions) (float64, error) {
	return sc.attachSeatedContainer(at, pickupLabelMilk, "milk bottle", "milk_bottle_dimensions", dims)
}

func (sc *sceneState) attachSeatedContainer(at placement, label, what, dimsField string, dims *ContainerDimensions) (float64, error) {
	box, baseBelowGripMm, err := sc.seatedContainerBox(at, label, what, dimsField, dims)
	if err != nil {
		return 0, err
	}
	if _, err := sc.attachHeldItem(at, label, []spatialmath.Geometry{box}); err != nil {
		return 0, err
	}
	return baseBelowGripMm, nil
}

func (sc *sceneState) seatedContainerBox(
	at placement, label, what, dimsField string, dims *ContainerDimensions,
) (spatialmath.Geometry, float64, error) {
	box, err := sc.containerBox(at, label, dims, &RelativePose{})
	if err != nil {
		return nil, 0, err
	}
	surfaces, err := geom.WorldAnchoredSurfaceBoxes(sc.fs, at.fullInputs(sc.fs))
	if err != nil {
		return nil, 0, fmt.Errorf("find the surface under the %s: %w", what, err)
	}
	grip := box.Pose().Point()
	seated, dz, ok := geom.SeatOnSurface(surfaces, box, surfaceRestClearanceMm)
	if !ok {
		return nil, 0, fmt.Errorf("no surface modeled beneath the %s at (x=%.1f, y=%.1f): add the surface it stands on to the frame system", what, grip.X, grip.Y)
	}
	if math.Abs(dz) > dims.HeightMm/2 {
		return nil, 0, fmt.Errorf("the %s seated on the surface beneath it (shifted %.1fmm) does not reach the grip point at Z=%.1f: "+
			"check that the surface it stands on is modeled and that the grab pose is within %s' height_mm", what, dz, grip.Z, dimsField)
	}
	return seated, dims.HeightMm/2 - dz, nil
}

func (s *beanjaminCoffee) milkStepErr(milk string, err error) error {
	if s.scene().doorOpenDegs != 0 {
		return fmt.Errorf("add_milk: %w (the fridge door is standing open at %.0f° — %s; put the rest of the machine back to its starting state by hand, then shut the door before sending proceed: proceed is what declares the door shut again)", err, s.scene().doorOpenDegs, s.milkPutBackHint(milk))
	}
	return fmt.Errorf("add_milk: %w", err)
}

func (s *beanjaminCoffee) setHeldMilk(milk string) {
	if err := s.editScene(func(sc *sceneState) error {
		sc.heldMilk = milk
		return nil
	}); err != nil {
		s.activeOrderLogger().Errorf("record the milk out of the fridge as %q: %v", milk, err)
	}
}

func (s *beanjaminCoffee) milkPutBackHint(milk string) string {
	spot, err := s.milkSpot(milk)
	if err != nil {
		return "if the gripper is holding a milk bottle, take it out and stand it back on its own spot in the fridge"
	}
	return fmt.Sprintf("if the gripper is holding the %s milk, take it out and stand it back on its %s spot in the fridge, where the arm reaches for it next time", milk, spot)
}

func (s *beanjaminCoffee) fetchMilkBottle(ctx, cancelCtx context.Context, milk string) error {
	if err := s.requireMilk("fetch_milk"); err != nil {
		return err
	}
	if s.gripper == nil {
		return fmt.Errorf("fetch_milk: no gripper configured")
	}
	if s.scene().heldMilk != "" {
		return fmt.Errorf("fetch_milk: the %s milk is already out of the fridge — run return_milk first", s.scene().heldMilk)
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	spot, err := s.milkSpot(milk)
	if err != nil {
		return fmt.Errorf("fetch_milk: %w", err)
	}
	approachStep := Step{PoseName: milkApproachPose(spot), PoseSwitch: s.clawsSw, Pause: shortPause}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("fetch_milk: %w", err)
	}
	if err := s.openAndVerifyOpen(ctx); err != nil {
		return fmt.Errorf("fetch_milk: open gripper: %w", err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.fridgeLinearStep(milkGrabPose(spot), nil)); err != nil {
		return fmt.Errorf("fetch_milk: %w", err)
	}
	if err := s.grabAndVerifyHolding(ctx, milk+" milk"); err != nil {
		return fmt.Errorf("fetch_milk: grab the %s milk: %w", milk, err)
	}
	s.setHeldMilk(milk)
	if err := s.attachMilkBottleGeometry(ctx); err != nil {
		return fmt.Errorf("fetch_milk: model the %s milk bottle: %w", milk, err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.fridgeLinearStep(milkApproachPose(spot), s.spillagePreventionMoveOptions())); err != nil {
		return fmt.Errorf("fetch_milk: retreat with the %s milk: %w", milk, err)
	}
	s.activeOrderLogger().Infof("fetch_milk: %s milk in hand", milk)
	return nil
}

func (s *beanjaminCoffee) pourMilk(ctx, cancelCtx context.Context) error {
	if err := s.requireMilk("pour_milk"); err != nil {
		return err
	}
	approachStep := Step{PoseName: clawPoseMilkPourApproach, PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("pour_milk: %w", err)
	}
	pourStep := Step{PoseName: clawPoseMilkPour, PoseSwitch: s.clawsSw, PivotFromPose: clawPoseMilkPourApproach, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, MoveOptions: s.pourMoveOptions(), Pause: s.milkPourDwell()}
	if err := s.executeStep(ctx, cancelCtx, pourStep); err != nil {
		return fmt.Errorf("pour_milk: %w", err)
	}
	uprightStep := Step{PoseName: clawPoseMilkPourApproach, PoseSwitch: s.clawsSw, PivotFromPose: clawPoseMilkPour, PivotDegreesPerStep: 5,
		LinearConstraint: pourConstraint, Pause: shortPause, MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, uprightStep); err != nil {
		return fmt.Errorf("pour_milk: %w", err)
	}
	if milk := s.scene().heldMilk; milk != "" {
		s.countUsage(ctx, milk+"_milk", milkPourCounter(milk), 1)
	}
	return nil
}

func (s *beanjaminCoffee) returnMilkBottle(ctx, cancelCtx context.Context) error {
	if err := s.requireMilk("return_milk"); err != nil {
		return err
	}
	if s.gripper == nil {
		return fmt.Errorf("return_milk: no gripper configured")
	}
	milk := s.scene().heldMilk
	if milk == "" {
		return fmt.Errorf("return_milk: no milk is out of the fridge — run fetch_milk first")
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()
	spot, err := s.milkSpot(milk)
	if err != nil {
		return fmt.Errorf("return_milk: %w", err)
	}
	s.activeOrderLogger().Infof("return_milk: putting the %s milk back at the %s spot", milk, spot)

	approachStep := Step{PoseName: milkApproachPose(spot), PoseSwitch: s.clawsSw, Pause: shortPause, NoSpill: true,
		MoveOptions: s.spillagePreventionMoveOptions()}
	if err := s.executeStep(ctx, cancelCtx, approachStep); err != nil {
		return fmt.Errorf("return_milk: approach the shelf: %w", err)
	}
	if err := s.executeStep(ctx, cancelCtx, s.fridgeLinearStep(milkGrabPose(spot), s.spillagePreventionMoveOptions())); err != nil {
		return fmt.Errorf("return_milk: set the bottle on the shelf: %w", err)
	}
	if err := s.openAndVerifyOpen(ctx); err != nil {
		return fmt.Errorf("return_milk: release the bottle: %w", err)
	}
	s.detachHeldGeometry()
	s.setHeldMilk("")

	if err := s.executeStep(ctx, cancelCtx, s.fridgeLinearStep(milkApproachPose(spot), nil)); err != nil {
		return fmt.Errorf("return_milk: retreat after releasing the bottle: %w", err)
	}
	if err := s.closeGripper(ctx); err != nil {
		return fmt.Errorf("return_milk: %w", err)
	}
	return nil
}

const defaultMilkPourSec = 4.0

func (s *beanjaminCoffee) milkPourDwell() time.Duration {
	return time.Duration(orDefault(s.cfg.MilkPourSec, defaultMilkPourSec) * float64(time.Second))
}
