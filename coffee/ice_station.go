package coffee

import (
	"context"
	"fmt"
	"slices"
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
	frameIceMaker      = "ice-maker"
	frameIceMakerLever = "ice-maker-lever"

	defaultIceDwellSec = 5.0
	maxIceDwellSec     = 30.0
)

// Every ice move is planned with the base held in
// ice_station_base_joint_range_degs, the elbow up (J3 above -156°, see
// elbowStraightJ3Degs) and every other joint within 179° of where the arm
// stood when the stretch began, so the planner always takes the near turn of
// a wrist joint (it otherwise picks a goal solution 360° away and unwinds the
// wrist by 265°) and never flips the elbow down on the way between the tray
// and the flap. On top of that, a planned move is refused before
// anything moves when a joint turns further than these limits from the move's
// start. The entry is the free move from wherever the arm is (home, or the
// glass pickup in an order) to the station's first pose; the station limits
// hold every move after it. Offline against Cappuccina's frame system the
// entry turns the base at most 166° (from home) and other joints at most 139°;
// the station moves turn the base at most 21° and other joints at most 116°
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

// heldItemIceTrayCollisions are allowed on the straight moves onto and off the
// drip tray with the glass in the claws. At ice_deposit_place the round glass
// stands just in front of the ice maker's back wall, but the held glass is
// modelled as a box turned with the claws' 25° yaw, whose corner reaches into
// the wall. The tray (ice-maker-platform), the overhang (ice-maker-top) and
// the flap stay checked: the glass comes in sloping down from
// ice_deposit_approach and is released just above the tray.
var heldItemIceTrayCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: frameIceMaker},
}

// validateIceStation requires ice_station_base_joint_range_degs with
// can_serve_iced, and checks it wherever it is set: on its own it registers
// the ice actions for testing on the robot.
func validateIceStation(cfg *Config, path string) error {
	r := cfg.IceStationBaseJointRangeDegs
	if r == nil {
		if cfg.CanServeIced {
			return resource.NewConfigValidationFieldRequiredError(path, "ice_station_base_joint_range_degs")
		}
		return nil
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

// The claws-switch poses each ice action moves through. An action resolves
// all of its poses before it records or moves anything (newIceStation), so a
// pose the switch fails to return stops it before the arm moves rather than
// partway through the flap.
var (
	iceDepositPoses = []string{clawPoseIceDepositApproach, clawPoseIceDepositPlace}
	iceFlapPoses    = []string{clawPoseIceLeverHover, clawPoseIceLeverEngage, clawPoseIceLeverPulled}
)

// dispenseIce takes the glass in the claws to the ice maker, fills it and
// comes back out holding it at ice_deposit_approach.
func (s *beanjaminCoffee) dispenseIce(ctx, cancelCtx context.Context) error {
	const action = "dispense_ice"
	if err := s.requireIceGlassHeld(action); err != nil {
		return err
	}
	st, err := s.newIceStation(ctx, cancelCtx, action, append(slices.Clone(iceDepositPoses), iceFlapPoses...))
	if err != nil {
		return err
	}
	if err := st.enter(clawPoseIceDepositApproach); err != nil {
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
	st, err := s.newIceStation(ctx, cancelCtx, action, iceDepositPoses)
	if err != nil {
		return err
	}
	if err := st.enter(clawPoseIceDepositApproach); err != nil {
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
	st, err := s.newIceStation(ctx, cancelCtx, action, iceFlapPoses)
	if err != nil {
		return err
	}
	if s.gripper != nil {
		if err := s.closeGripper(ctx); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
	}
	if err := st.enter(clawPoseIceLeverHover); err != nil {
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
	st, err := s.newIceStation(ctx, cancelCtx, action, iceDepositPoses)
	if err != nil {
		return err
	}
	if err := st.enter(clawPoseIceDepositApproach); err != nil {
		return err
	}
	return s.inChunk(action, st.regrabGlass)
}

// iceStation is one visit to the ice maker: its poses, resolved before
// anything moves, and the moves after the entry, all planned against the same
// joint window.
type iceStation struct {
	s              *beanjaminCoffee
	ctx, cancelCtx context.Context
	action         string
	poses          map[string]*poseData
	window         jointWindow
}

// newIceStation resolves every pose the action will move through from the
// claws switch. Nothing is recorded or moved yet.
func (s *beanjaminCoffee) newIceStation(ctx, cancelCtx context.Context, action string, poses []string) (*iceStation, error) {
	st := &iceStation{s: s, ctx: ctx, cancelCtx: cancelCtx, action: action, poses: make(map[string]*poseData, len(poses))}
	for _, name := range poses {
		pd, err := s.resolvePose(ctx, s.clawsSw, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", action, err)
		}
		st.poses[name] = pd
	}
	return st, nil
}

// enter makes the free move from wherever the arm stands to pose and centres
// the station's joint window where that move ends. Finding the window needs
// the arm's joints at the end of the entry, so the entry always runs on its
// own. Called on its own (execute_action, serve_iced_coffee, an order on a
// toggle-button machine) it is a chunk of its own. In an order on a machine
// with separate brew buttons the ice actions run inside brewAndPrep's
// "load cup and brew" chunk, where their own inChunk calls add nothing:
// plannedArmJoints flushes that chunk before the entry and again after it.
// The station's moves that follow are recorded in whichever chunk is open —
// the action's own, or the order's, where they are planned together with
// stageGlass and the brew wait before any of them runs.
//
// An entry that can't be planned from a wrist a full turn wound (J4 or J6
// outside ±180°, e.g. ice_pull_flap run by hand from a wound home, which
// needs J4 near 48° at ice_lever_hover but may only turn it within 179° of
// 277°) fails with errWristWound rather than the planner's bare "rejected
// solutions". An entry that plans from a wound wrist runs as before: the
// station's poses work in either turn of J4.
func (st *iceStation) enter(pose string) error {
	s := st.s
	start, err := s.plannedArmJoints(st.ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", st.action, err)
	}
	entry := s.iceJointWindow(start, true)
	if err := s.inChunk(st.action+" entry", func() error {
		return st.moveIn(entry, iceEntryTurnLimit, Step{PoseName: pose})
	}); err != nil {
		return fmt.Errorf("%s: %w", st.action, explainWoundWrist(start, err))
	}
	at, err := s.plannedArmJoints(st.ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", st.action, explainWoundWrist(start, err))
	}
	st.window = s.iceJointWindow(at, false)
	return nil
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

// iceJointWindow holds the base in the configured arc, the elbow up (J3 above
// elbowStraightJ3Degs) and every other joint within 179° of start. The arc is
// taken a whole number of turns round to wherever start's base is nearest it
// (baseArcNear): the base can stand a full turn from the configured arc with
// the arm in the same posture (the glass pickup can leave it at J1 261° rather
// than -99°), and the station is then reached at J1 ~210° rather than -150°.
// The entry's window also lets the base start outside the arc, since it comes
// from elsewhere; J3 may always go as low as where it starts, so a start with
// the elbow down is still inside the window.
func (s *beanjaminCoffee) iceJointWindow(start []referenceframe.Input, entry bool) jointWindow {
	base := *s.cfg.IceStationBaseJointRangeDegs
	if len(start) > 0 {
		at := radToDeg(start[0])
		base = baseArcNear(base, at)
		if entry {
			base.MinDegs = min(base.MinDegs, at-1)
			base.MaxDegs = max(base.MaxDegs, at+1)
		}
	}
	w := jointWindow{0: base}
	for j := 1; j < len(start); j++ {
		at := radToDeg(start[j])
		w[j] = JointLimitDegs{MinDegs: at - nearestTurnDegs, MaxDegs: at + nearestTurnDegs}
	}
	if elbow, ok := w[elbowJoint]; ok {
		elbow.MinDegs = max(elbow.MinDegs, min(elbowStraightJ3Degs, radToDeg(start[elbowJoint])-1))
		w[elbowJoint] = elbow
	}
	return w
}

const nearestTurnDegs = 179

// baseArcNear returns arc shifted by the whole number of turns that brings it
// nearest atDegs (containing it, when a shift does): the same base posture
// a full turn away. The window is later clipped to the joint's limits, so a
// shift past them only narrows it.
func baseArcNear(arc JointLimitDegs, atDegs float64) JointLimitDegs {
	dist := func(a JointLimitDegs) float64 {
		switch {
		case atDegs < a.MinDegs:
			return a.MinDegs - atDegs
		case atDegs > a.MaxDegs:
			return atDegs - a.MaxDegs
		}
		return 0
	}
	best := arc
	for _, turns := range []float64{-1, 1} {
		shifted := JointLimitDegs{MinDegs: arc.MinDegs + 360*turns, MaxDegs: arc.MaxDegs + 360*turns}
		if dist(shifted) < dist(best) {
			best = shifted
		}
	}
	return best
}

// The arm is stretched straight at J3 -156.6° (its upper arm runs 53.5 mm
// out and 284.5 mm along to the elbow, the forearm 77.5 mm out and 342.5 mm
// along to the wrist): J3 above that angle bends the elbow up, below it down,
// and the arm can't get from one to the other without passing through the
// stretch. The ice station's poses are all elbow-up (J3 -144° at
// ice_lever_hover, -45° at ice_deposit_approach), but left to itself the free
// move from the tray to the hover can end elbow-down (J3 -213°), from where
// the straight moves onto the flap have no solution. elbowStraightJ3Degs is
// that angle rounded towards the elbow-up side.
const (
	elbowJoint          = 2
	elbowStraightJ3Degs = -156
)

func (st *iceStation) move(step Step) error {
	return st.moveIn(st.window, iceStationTurnLimit, step)
}

func (st *iceStation) moveIn(w jointWindow, limit jointTurnLimit, step Step) error {
	pd, ok := st.poses[step.PoseName]
	if !ok {
		return fmt.Errorf("%s: pose %q was not resolved before the visit", st.action, step.PoseName)
	}
	return st.s.iceMove(st.ctx, st.cancelCtx, w, limit, step, pd)
}

// iceMove records a straight or free move of the claws to the already
// resolved pose pd, planned against the joint window w and held to limit.
func (s *beanjaminCoffee) iceMove(ctx, cancelCtx context.Context, w jointWindow, limit jointTurnLimit, step Step, pd *poseData) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, ctx.Err())
	case <-cancelCtx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, cancelCtx.Err())
	default:
	}
	return s.addMotion(ctx, cancelCtx, step.PoseName, chunkOp{pause: step.Pause},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			m, err := s.rawMotion(step.PoseName, pd, step.LinearConstraint, step.OrientationToleranceDegs, step.AllowedCollisions, step.Speed, start)
			if err != nil {
				return nil, fmt.Errorf("move to %q failed: %w", step.PoseName, err)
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
// and rise back to the hover. Its poses were resolved before the entry, it is
// recorded allOrNothing (a failure while recording it drops all of it, and
// nothing in it can make the chunk run what it has recorded so far), and its
// chunk is planned whole before any of it runs, so only a fault (or a cancel,
// which freezes the arm) can leave the flap open and ice pouring.
func (st *iceStation) pullFlap() error {
	return st.s.allOrNothing(st.recordFlapPull)
}

func (st *iceStation) recordFlapPull() error {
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
	dwellCtx, done := mergedCancelContext(st.ctx, st.cancelCtx)
	defer done()
	if err := s.handOff(dwellCtx, move{name: "hold the ice flap open", sleep: dwell, run: func(ctx context.Context) error {
		s.activeOrderLogger().Infof("%s: holding the ice flap open for %s", st.action, dwell)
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
