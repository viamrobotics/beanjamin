package coffee

import (
	"context"
	"fmt"
	"time"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/resource"
)

// The COSTWAY countertop ice maker (hardware/costway-ice/) only pours while
// the flap at the top of its front panel is held pulled open, so the arm sets
// the glass down on the drip tray, hooks the flap's top edge with the notch
// between the closed claws' prongs, holds it open for the dwell, lets go and
// picks the glass back up. Ported from the Cocktails robot's dispenseIce.

const (
	frameIceMakerLever    = "ice-maker-lever"
	frameIceMakerPlatform = "ice-maker-platform"

	defaultIceDwellSec = 5.0
	maxIceDwellSec     = 30.0
)

// Every ice move is planned with the base held in
// ice_station_base_joint_range_degs and every other joint within 179° of where
// the arm stood when the stretch began, so the planner always takes the near
// turn of a wrist joint (it otherwise picks a goal solution 360° away and
// unwinds the wrist by 265°). On top of that, a planned move is refused before
// anything moves when a joint turns further than these limits from the move's
// start. The entry is the free move from wherever the arm is (home, or the
// glass pickup in an order) to the station's first pose; the station limits
// hold every move after it. Offline against Cappuccina's frame system the
// entry turns the base at most 166° (from home) and other joints at most 133°;
// the station moves turn the base at most 17° and other joints at most 113°
// (J3 and J4 change ~98° between the level glass grip and the tilted flap
// hook).
var (
	iceEntryTurnLimit   = jointTurnLimit{baseDegs: 180, jointDegs: 150}
	iceStationTurnLimit = jointTurnLimit{baseDegs: 30, jointDegs: 135}
)

func iceLeverCollisions() []AllowedCollision {
	return clawCollisionsWith(frameIceMakerLever)
}

func clawCollisionsWith(frame string) []AllowedCollision {
	return []AllowedCollision{
		{Frame1: componentClaws, Frame2: frame},
		{Frame1: "gripper:claws", Frame2: frame},
		{Frame1: "gripper:case-gripper", Frame2: frame},
	}
}

var heldItemIceTrayCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: frameIceMakerPlatform},
}

func validateIceStation(cfg *Config, path string) error {
	r := cfg.IceStationBaseJointRangeDegs
	if r == nil {
		return resource.NewConfigValidationFieldRequiredError(path, "ice_station_base_joint_range_degs")
	}
	if r.MinDegs >= r.MaxDegs {
		return fmt.Errorf("%s: ice_station_base_joint_range_degs.min_degs (%v) must be < max_degs (%v)", path, r.MinDegs, r.MaxDegs)
	}
	if r.MaxDegs-r.MinDegs >= 360 {
		return fmt.Errorf("%s: ice_station_base_joint_range_degs must span less than 360° (got %v..%v): "+
			"it is there to rule out the base angle a full turn away", path, r.MinDegs, r.MaxDegs)
	}
	return nil
}

func validateIceDwell(cfg *Config, path string) error {
	if cfg.IceDwellSec < 0 || cfg.IceDwellSec > maxIceDwellSec {
		return fmt.Errorf("%s: ice_dwell_sec must be between 0 and %v", path, maxIceDwellSec)
	}
	return nil
}

type iceDwellKey struct{}

// withIceDwell overrides the configured dwell for one execute_action call,
// e.g. a short test pull.
func withIceDwell(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, iceDwellKey{}, d)
}

func (s *beanjaminCoffee) iceDwell(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(iceDwellKey{}).(time.Duration); ok {
		return d
	}
	return secondsToDuration(orDefault(s.cfg.IceDwellSec, defaultIceDwellSec))
}

func (s *beanjaminCoffee) requireIceStation(action string) error {
	if s.cfg.IceStationBaseJointRangeDegs == nil {
		return fmt.Errorf("%s requires ice_station_base_joint_range_degs", action)
	}
	if !s.scene().filterFrameLocked {
		return fmt.Errorf("%s opens the claws at the ice maker: lock the portafilter into the machine and release it first (lock_portafilter, release_filter)", action)
	}
	return nil
}

func (s *beanjaminCoffee) requireIceGlassHeld(action string) error {
	if err := s.requireIceStation(action); err != nil {
		return err
	}
	if !s.scene().heldItemAttached {
		return fmt.Errorf("%s needs a glass in the claws, but none is modeled: fetch one (fetch_glass), or load it by hand and pass with_glass: true", action)
	}
	return nil
}

func (s *beanjaminCoffee) requireIceClawsEmpty(action string) error {
	if err := s.requireIceStation(action); err != nil {
		return err
	}
	if sc := s.scene(); sc.heldItemAttached || sc.heldMilk != "" || sc.heldSpice != "" {
		return fmt.Errorf("%s needs empty claws, but the gripper is holding something", action)
	}
	return nil
}

// dispenseIce takes the glass in the claws to the ice maker, fills it and
// comes back out holding it at ice_deposit_approach.
func (s *beanjaminCoffee) dispenseIce(ctx, cancelCtx context.Context) error {
	const action = "dispense_ice"
	if err := s.requireIceGlassHeld(action); err != nil {
		return err
	}
	st, err := s.enterIceStation(ctx, cancelCtx, action, clawPoseIceDepositApproach)
	if err != nil {
		return err
	}
	return s.inChunk(action, func() error {
		if err := st.placeGlass(); err != nil {
			return err
		}
		if err := s.closeGripper(ctx); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if err := st.move(Step{PoseName: clawPoseIceLeverHover}); err != nil {
			return err
		}
		if err := st.pullFlap(); err != nil {
			return err
		}
		if err := st.move(Step{PoseName: clawPoseIceDepositApproach}); err != nil {
			return err
		}
		return st.regrabGlass()
	})
}

func (s *beanjaminCoffee) icePlaceGlass(ctx, cancelCtx context.Context) error {
	const action = "ice_place_glass"
	if err := s.requireIceGlassHeld(action); err != nil {
		return err
	}
	st, err := s.enterIceStation(ctx, cancelCtx, action, clawPoseIceDepositApproach)
	if err != nil {
		return err
	}
	return s.inChunk(action, func() error {
		if err := st.placeGlass(); err != nil {
			return err
		}
		return s.closeGripper(ctx)
	})
}

func (s *beanjaminCoffee) icePullFlap(ctx, cancelCtx context.Context) error {
	const action = "ice_pull_flap"
	if err := s.requireIceClawsEmpty(action); err != nil {
		return err
	}
	if s.gripper != nil {
		if err := s.closeGripper(ctx); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
	}
	st, err := s.enterIceStation(ctx, cancelCtx, action, clawPoseIceLeverHover)
	if err != nil {
		return err
	}
	return s.inChunk(action, st.pullFlap)
}

func (s *beanjaminCoffee) iceRegrabGlass(ctx, cancelCtx context.Context) error {
	const action = "ice_regrab_glass"
	if err := s.requireIceClawsEmpty(action); err != nil {
		return err
	}
	if !s.scene().stagedGlassPlaced {
		return fmt.Errorf("%s: no glass is staged on the ice maker's tray (run ice_place_glass first)", action)
	}
	st, err := s.enterIceStation(ctx, cancelCtx, action, clawPoseIceDepositApproach)
	if err != nil {
		return err
	}
	return s.inChunk(action, st.regrabGlass)
}

// iceStation is one visit to the ice maker: the moves after the entry, all
// planned against the same joint window.
type iceStation struct {
	s              *beanjaminCoffee
	ctx, cancelCtx context.Context
	action         string
	window         jointWindow
}

// enterIceStation makes the free move from wherever the arm stands to pose,
// as a chunk of its own, and returns the station whose joint window is
// centred where that move ends.
func (s *beanjaminCoffee) enterIceStation(ctx, cancelCtx context.Context, action, pose string) (*iceStation, error) {
	start, err := s.plannedArmJoints(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	entry := s.iceJointWindow(start, true)
	if err := s.inChunk(action+" entry", func() error {
		return s.iceMove(ctx, cancelCtx, entry, iceEntryTurnLimit, Step{PoseName: pose, PoseSwitch: s.clawsSw})
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	at, err := s.plannedArmJoints(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	return &iceStation{s: s, ctx: ctx, cancelCtx: cancelCtx, action: action, window: s.iceJointWindow(at, false)}, nil
}

// plannedArmJoints is where the arm will stand once the moves planned so far
// have run.
func (s *beanjaminCoffee) plannedArmJoints(ctx context.Context) ([]referenceframe.Input, error) {
	inputs, err := s.expectedInputs(ctx)
	if err != nil {
		return nil, err
	}
	joints := inputs[s.cfg.ArmName]
	if len(joints) == 0 {
		return nil, fmt.Errorf("no joint positions known for arm %q", s.cfg.ArmName)
	}
	return joints, nil
}

// iceJointWindow holds the base in the configured arc and every other joint
// within 179° of start. The entry's window also lets the base start outside
// the arc, since it comes from elsewhere.
func (s *beanjaminCoffee) iceJointWindow(start []referenceframe.Input, entry bool) jointWindow {
	base := *s.cfg.IceStationBaseJointRangeDegs
	if entry && len(start) > 0 {
		at := radToDeg(start[0])
		base.MinDegs = min(base.MinDegs, at-1)
		base.MaxDegs = max(base.MaxDegs, at+1)
	}
	w := jointWindow{0: base}
	for j := 1; j < len(start); j++ {
		at := radToDeg(start[j])
		w[j] = JointLimitDegs{MinDegs: at - nearestTurnDegs, MaxDegs: at + nearestTurnDegs}
	}
	return w
}

const nearestTurnDegs = 179

func (st *iceStation) move(step Step) error {
	step.PoseSwitch = st.s.clawsSw
	return st.s.iceMove(st.ctx, st.cancelCtx, st.window, iceStationTurnLimit, step)
}

func (s *beanjaminCoffee) iceMove(ctx, cancelCtx context.Context, w jointWindow, limit jointTurnLimit, step Step) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, ctx.Err())
	case <-cancelCtx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, cancelCtx.Err())
	default:
	}
	return s.addMotion(ctx, cancelCtx, step.PoseName, chunkOp{pause: step.Pause},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			m, err := s.stepMotion(ctx, step, start)
			if err != nil {
				return nil, err
			}
			fs, err := w.apply(m.req.FrameSystem, s.cfg.ArmName)
			if err != nil {
				return nil, fmt.Errorf("ice station joint window for %q: %w", step.PoseName, err)
			}
			m.req.FrameSystem = fs
			m.turnLimit = &limit
			return m, nil
		})
}

// placeGlass goes straight in from ice_deposit_approach, sets the glass down
// on the drip tray, and backs the open claws straight out along the tool:
// the claws run ~1.5 mm from clean-cup-area-shield there, so any sideways
// path clips it.
func (st *iceStation) placeGlass() error {
	s := st.s
	if err := st.move(Step{PoseName: clawPoseIceDepositPlace, LinearConstraint: defaultApproachConstraint, Speed: speedSlow,
		AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemIceTrayCollisions)}); err != nil {
		return err
	}
	if err := s.openGripper(st.ctx); err != nil {
		return fmt.Errorf("%s: release the glass: %w", st.action, err)
	}
	if err := s.stageGlassAsObstacle(st.ctx); err != nil {
		return fmt.Errorf("%s: %w", st.action, err)
	}
	return st.move(Step{PoseName: clawPoseIceDepositApproach, LinearConstraint: defaultApproachConstraint,
		AllowedCollisions: s.scene().stagedGlassGrabCollisions()})
}

// pullFlap starts at ice_lever_hover with the claws closed: straight down
// onto the flap's top edge, pull it open, hold it for the dwell, let it close
// and rise back to the hover. The whole visit is one chunk, planned before the
// arm moves, so only a fault (or a cancel, which freezes the arm) can leave
// the flap open and ice pouring.
func (st *iceStation) pullFlap() error {
	s := st.s
	lever := iceLeverCollisions()
	if err := st.move(Step{PoseName: clawPoseIceLeverEngage, LinearConstraint: defaultApproachConstraint, Speed: speedSlow,
		AllowedCollisions: lever}); err != nil {
		return err
	}
	if err := s.editScene(func(sc *sceneState) error {
		sc.iceFlapOpen = true
		return nil
	}); err != nil {
		return err
	}
	if err := st.move(Step{PoseName: clawPoseIceLeverPulled, LinearConstraint: defaultApproachConstraint, Speed: speedSlow,
		AllowedCollisions: lever}); err != nil {
		return err
	}
	dwell := s.iceDwell(st.ctx)
	s.activeOrderLogger().Infof("%s: holding the ice flap open for %s", st.action, dwell)
	dwellCtx, done := mergedCancelContext(st.ctx, st.cancelCtx)
	defer done()
	if err := s.handOff(dwellCtx, move{name: "hold the ice flap open", sleep: dwell, run: func(ctx context.Context) error {
		s.incrementSensorReading(ctx, s.usageSensor, "ice machine", "ice_dispenses", 1)
		return nil
	}}); err != nil {
		return err
	}
	if err := st.move(Step{PoseName: clawPoseIceLeverEngage, LinearConstraint: defaultApproachConstraint, Speed: speedSlow,
		AllowedCollisions: lever}); err != nil {
		return err
	}
	if err := s.editScene(func(sc *sceneState) error {
		sc.iceFlapOpen = false
		return nil
	}); err != nil {
		return err
	}
	return st.move(Step{PoseName: clawPoseIceLeverHover, LinearConstraint: defaultApproachConstraint, AllowedCollisions: lever})
}

// regrabGlass starts at ice_deposit_approach: open, straight in around the
// glass, grab it and back straight out with it.
func (st *iceStation) regrabGlass() error {
	s := st.s
	if err := s.openGripper(st.ctx); err != nil {
		return fmt.Errorf("%s: %w", st.action, err)
	}
	if err := st.move(Step{PoseName: clawPoseIceDepositPlace, LinearConstraint: defaultApproachConstraint, Speed: speedSlow,
		AllowedCollisions: s.scene().stagedGlassGrabCollisions()}); err != nil {
		return err
	}
	if err := s.grabAndVerifyHolding(st.ctx, "glass of ice"); err != nil {
		return fmt.Errorf("%s: grab the glass: %w", st.action, err)
	}
	if err := s.regrabStagedGlass(st.ctx); err != nil {
		return fmt.Errorf("%s: re-attach the glass: %w", st.action, err)
	}
	return st.move(Step{PoseName: clawPoseIceDepositApproach, LinearConstraint: defaultApproachConstraint, Speed: speedSpillagePrevention,
		AllowedCollisions: s.scene().heldItemSurfaceCollisions(heldItemIceTrayCollisions)})
}
