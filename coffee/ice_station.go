package coffee

import (
	"context"
	"fmt"
	"slices"
	"time"

	"beanjamin/coffee/icelevel"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/resource"
)

// The COSTWAY countertop ice maker (hardware/costway-ice/) only pours while
// the flap at the top of its front panel is held pulled open, so the arm sets
// the glass down on the drip tray, hooks the flap's top edge with the notch
// between the closed claws' prongs, holds it open until the camera sees enough
// ice (or for a fixed dwell), lets go and picks the glass back up. Ported from
// the Cocktails robot's dispenseIce.

const (
	frameIceMaker      = "ice-maker"
	frameIceMakerLever = "ice-maker-lever"

	iceCameraSource = "color"

	defaultIceDwellSec = 5.0
	maxIceDwellSec     = 30.0

	defaultIceDwellMaxSec = 15.0
	iceLevelInterval      = 200 * time.Millisecond
	iceLevelReadTimeout   = time.Second
	iceLevelConfirmations = 2
	iceLevelMaxFailures   = 3
	iceWarningTimeout     = time.Second

	lightOnIceWarning = "I couldn't get the glass full of ice, so this one might be light on ice."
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

func validateIceHold(cfg *Config, path string) error {
	if cfg.IceDwellSec < 0 || cfg.IceDwellSec > maxIceDwellSec {
		return fmt.Errorf("%s: ice_dwell_sec must be between 0 and %v", path, maxIceDwellSec)
	}
	if cfg.IceDwellMaxSec < 0 || cfg.IceDwellMaxSec > maxIceDwellSec {
		return fmt.Errorf("%s: ice_dwell_max_sec must be between 0 and %v", path, maxIceDwellSec)
	}
	if cfg.IceStopPx != 0 && (cfg.IceStopPx < icelevel.MinStopPx || cfg.IceStopPx > icelevel.MaxStopPx) {
		return fmt.Errorf("%s: ice_stop_px must be between %d and %d, or omitted to hold the flap for ice_dwell_sec", path, icelevel.MinStopPx, icelevel.MaxStopPx)
	}
	return nil
}

type iceDwellKey struct{}

// withIceDwell overrides the configured dwell for one execute_action call,
// e.g. a short test pull.
func withIceDwell(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, iceDwellKey{}, d)
}

// iceHold is the move that holds the flap open. A dwell given for this one
// call always runs as asked; otherwise ice_stop_px picks between watching the
// level and the configured dwell.
func (s *beanjaminCoffee) iceHold(ctx context.Context, action string) move {
	dwell, overridden := ctx.Value(iceDwellKey{}).(time.Duration)
	if !overridden {
		dwell = secondsToDuration(orDefault(s.cfg.IceDwellSec, defaultIceDwellSec))
	}
	count := func(ctx context.Context) {
		s.incrementSensorReading(ctx, s.usageSensor, "ice machine", "ice_dispenses", 1)
	}
	if overridden || s.cfg.IceStopPx == 0 {
		return move{name: "hold the ice flap open", sleep: dwell, run: func(ctx context.Context) error {
			s.activeOrderLogger().Infof("%s: holding the ice flap open for %s", action, dwell)
			count(ctx)
			return nil
		}}
	}
	return move{name: "hold the ice flap open until the ice is high enough", run: func(ctx context.Context) error {
		s.activeOrderLogger().Infof("%s: holding the ice flap open until the ice reaches column %d", action, s.cfg.IceStopPx)
		count(ctx)
		return s.holdUntilIceLevel(ctx, dwell)
	}}
}

// holdUntilIceLevel returns once the ice has reached ice_stop_px, or after
// ice_dwell_max_sec. When the level can't be read it falls back to a hold of
// fallback in all. Only a cancel is an error.
func (s *beanjaminCoffee) holdUntilIceLevel(ctx context.Context, fallback time.Duration) error {
	const waiting = "watch the ice level"
	logger := s.activeOrderLogger()
	start := time.Now()
	maxHold := secondsToDuration(orDefault(s.cfg.IceDwellMaxSec, defaultIceDwellMaxSec))
	level, reached, failures := 0, 0, 0
	for time.Since(start) < maxHold {
		px, err := s.readIceLevel(ctx)
		if ctx.Err() != nil {
			return fmt.Errorf("cancelled during %q: %w", waiting, ctx.Err())
		}
		if err != nil {
			reached = 0
			failures++
			logger.Warnf("ice level: reading %d of %d failed: %v", failures, iceLevelMaxFailures, err)
			if failures == iceLevelMaxFailures {
				logger.Warnf("ice level: can't be read; holding the flap for ice_dwell_sec (%s) in all", fallback)
				return sleepCtx(ctx, fallback-time.Since(start), waiting)
			}
		} else {
			failures = 0
			level = px
			if level >= s.cfg.IceStopPx {
				reached++
			} else {
				reached = 0
			}
			if reached == iceLevelConfirmations {
				logger.Infof("ice level: reached column %d after %s", level, time.Since(start).Round(time.Millisecond))
				return nil
			}
		}
		if err := sleepCtx(ctx, iceLevelInterval, waiting); err != nil {
			return err
		}
	}
	logger.Warnf("ice level: only at column %d of %d after %s; serving the glass as it is (is the ice maker out of ice?)", level, s.cfg.IceStopPx, maxHold)
	// Ice keeps falling until this returns, so a slow speech service must not hold it up.
	sayCtx, cancel := context.WithTimeout(ctx, iceWarningTimeout)
	defer cancel()
	if err := s.speaker.SayAlways(sayCtx, lightOnIceWarning); err != nil {
		logger.Warnf("ice level: announcing the light glass failed: %v", err)
	}
	return nil
}

func (s *beanjaminCoffee) readIceLevel(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, iceLevelReadTimeout)
	defer cancel()
	images, _, err := s.iceCamera.Images(ctx, []string{iceCameraSource}, nil)
	if err != nil {
		return 0, fmt.Errorf("get camera image: %w", err)
	}
	if len(images) == 0 {
		return 0, fmt.Errorf("camera returned no %q image", iceCameraSource)
	}
	img, err := images[0].Image(ctx)
	if err != nil {
		return 0, fmt.Errorf("decode camera image: %w", err)
	}
	return icelevel.Measure(img)
}

// iceCameraFromDeps is the arm camera when ice_stop_px needs it, else nil.
func iceCameraFromDeps(deps resource.Dependencies, conf *Config) (camera.Camera, error) {
	if conf.IceStopPx == 0 {
		return nil, nil
	}
	cam, err := camera.FromProvider(deps, conf.SrcCameraName)
	if err != nil {
		return nil, fmt.Errorf("ice_stop_px needs src_camera_name %q: %w", conf.SrcCameraName, err)
	}
	return cam, nil
}

func (s *beanjaminCoffee) requireIceStation(action string) error {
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
// partway through the visit.
var (
	iceDepositPoses = []string{clawPoseIceDepositApproach, clawPoseIceDepositPlace}
	iceFlapPoses    = []string{clawPoseIceLeverHover, clawPoseIceLeverEngage, clawPoseIceLeverPulled}
)

// dispenseIce takes the glass in the claws to the ice maker, fills it and
// comes back out holding it at ice_deposit_approach, in two sequences: the
// glass set down on the tray, then the flap pulled and the glass taken back.
func (s *beanjaminCoffee) dispenseIce(ctx, cancelCtx context.Context) error {
	const action = "dispense_ice"
	if err := s.requireIceGlassHeld(action); err != nil {
		return err
	}
	st, err := s.newIceStation(ctx, cancelCtx, action, append(slices.Clone(iceDepositPoses), iceFlapPoses...))
	if err != nil {
		return err
	}
	if err := s.inChunk(action+": set the glass down", st.setGlassDown); err != nil {
		return err
	}
	return s.inChunk(action+": pull the flap and take the glass back", func() error {
		if err := st.pullFlapFromAfar(); err != nil {
			return err
		}
		return st.takeGlassBack()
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
	return s.inChunk(action, func() error {
		if err := st.setGlassDown(); err != nil {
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
	return s.inChunk(action, st.pullFlapFromAfar)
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
	return s.inChunk(action, st.takeGlassBack)
}

// iceStation is one visit to the ice maker and its poses, resolved before
// anything moves.
type iceStation struct {
	s              *beanjaminCoffee
	ctx, cancelCtx context.Context
	action         string
	poses          map[string]*poseData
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

// move records a straight or free move of the claws to one of the station's
// resolved poses.
func (st *iceStation) move(step Step) error {
	pd, ok := st.poses[step.PoseName]
	if !ok {
		return fmt.Errorf("%s: pose %q was not resolved before the visit", st.action, step.PoseName)
	}
	select {
	case <-st.ctx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, st.ctx.Err())
	case <-st.cancelCtx.Done():
		return fmt.Errorf("cancelled before %q: %w", step.PoseName, st.cancelCtx.Err())
	default:
	}
	return st.s.addMotion(st.ctx, st.cancelCtx, step.PoseName, chunkOp{pause: step.Pause},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			m, err := st.s.rawMotion(step.PoseName, pd, step.LinearConstraint, step.OrientationToleranceDegs, step.AllowedCollisions, step.Speed, start)
			if err != nil {
				return nil, fmt.Errorf("move to %q failed: %w", step.PoseName, err)
			}
			return m, nil
		})
}

// setGlassDown starts wherever the arm stands with the glass in the claws and
// ends with the glass standing on the tray and the open claws backed out to
// ice_deposit_approach.
func (st *iceStation) setGlassDown() error {
	if err := st.move(Step{PoseName: clawPoseIceDepositApproach}); err != nil {
		return err
	}
	return st.placeGlass()
}

// pullFlapFromAfar starts wherever the claws stand empty and ends at
// ice_lever_hover with the flap closed again.
func (st *iceStation) pullFlapFromAfar() error {
	if st.s.gripper != nil {
		if err := st.s.closeGripper(st.ctx); err != nil {
			return fmt.Errorf("%s: %w", st.action, err)
		}
	}
	if err := st.move(Step{PoseName: clawPoseIceLeverHover}); err != nil {
		return err
	}
	return st.pullFlap()
}

// takeGlassBack starts wherever the claws stand empty and ends at
// ice_deposit_approach holding the glass.
func (st *iceStation) takeGlassBack() error {
	if err := st.move(Step{PoseName: clawPoseIceDepositApproach}); err != nil {
		return err
	}
	return st.regrabGlass()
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
// onto the flap's top edge, pull it open, hold it (iceHold), let it close
// and rise back to the hover. Its poses are resolved before the visit, it is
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
	holdCtx, done := mergedCancelContext(st.ctx, st.cancelCtx)
	defer done()
	if err := s.handOff(holdCtx, s.iceHold(st.ctx, st.action)); err != nil {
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
