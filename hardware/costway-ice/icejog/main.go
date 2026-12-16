// Command icejog teaches the claws poses at the COSTWAY ice maker: it nudges
// the claws' grip point in straight lines and small rotations, opens and
// closes the gripper, and saves the current pose under a name in the
// claws-position-switch format.
//
// The jogs are planned by the motion service around every obstacle in the
// frame system. The claws may touch only the flap (ice-maker-lever), which
// they must to pull it, and the portafilter the model shows on the claws is
// ignored (it must be OUT of the claws). Every move is planned, checked (the
// base may turn at most 30 degrees, no joint more than 90, `go`/`to` reach at
// most 150 mm), and then exactly that plan is executed: a long free move once
// swung a held glass into the arm's base. A glass in the claws is modelled only
// after `glass on` (or a yes at startup). Keep a hand on the e-stop, and pause
// the coffee service first (`{"cancel": true}`) so the keepalive purge can't
// start mid-session.
//
// Run from the repo root:
//
//	VIAM_API_KEY=... VIAM_API_KEY_ID=... go run ./hardware/costway-ice/icejog
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/gripper"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/client"
	"go.viam.com/rdk/services/motion"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/utils/rpc"
)

const (
	gripPoint    = "grip-point"
	maxJogMM     = 30.0
	maxRotateDeg = 15.0
	maxHopMM     = 150.0
)

// absentHeld are the frames modelling the portafilter on the claws. The
// portafilter is out of the claws while teaching, so they collide with nothing.
var absentHeld = []string{"filter", "portafilter-handle"}

// allowed lets the claws touch the flap, which they must to pull it, and lets
// the absent portafilter's frames overlap every frame on the machine. The
// claws, the gripper housing and the arm still avoid everything else.
func allowed(frames []string) []motionplan.CollisionSpecificationAllowedFrameCollisions {
	var out []motionplan.CollisionSpecificationAllowedFrameCollisions
	for _, claws := range []string{"coffee-claws-middle", "gripper:claws"} {
		out = append(out, motionplan.CollisionSpecificationAllowedFrameCollisions{Frame1: claws, Frame2: "ice-maker-lever"})
	}
	for _, held := range absentHeld {
		if !slices.Contains(frames, held) {
			continue
		}
		for _, f := range frames {
			if f == held {
				continue
			}
			out = append(out, motionplan.CollisionSpecificationAllowedFrameCollisions{Frame1: held, Frame2: f})
		}
	}
	return out
}

func constraints(frames []string, linear bool) *motionplan.Constraints {
	c := &motionplan.Constraints{CollisionSpecification: []motionplan.CollisionSpecification{{Allows: allowed(frames)}}}
	if linear {
		c.LinearConstraint = []motionplan.LinearConstraint{{LineToleranceMm: 1, OrientationToleranceDegs: 2}}
	}
	return c
}

// heldGlassFrame names the glass the claws hold while it is modelled.
const heldGlassFrame = "held-glass"

// glassTouches are the frames the held glass may overlap: the claws holding
// it, and the absent portafilter's frames.
var glassTouches = []string{"coffee-claws-middle", "gripper:claws", "gripper:case-gripper", "filter", "portafilter-handle"}

// glassLink models the held glass the way the coffee service does: an upright
// box of the glass's size centred on the grip point. gripWorld is the grip
// point's pose when the glass is attached; the box keeps that world
// orientation relative to the claws from then on, so it tilts with them.
func glassLink(gripWorld spatialmath.Pose, diameter, height float64) (*referenceframe.LinkInFrame, error) {
	upright := spatialmath.NewPose(gripWorld.Point(), &spatialmath.OrientationVector{OZ: 1})
	rel := spatialmath.Compose(spatialmath.PoseInverse(gripWorld), upright)
	box, err := spatialmath.NewBox(spatialmath.NewZeroPose(), r3.Vector{X: diameter, Y: diameter, Z: height}, heldGlassFrame)
	if err != nil {
		return nil, err
	}
	return referenceframe.NewLinkInFrame(gripPoint, rel, heldGlassFrame, box), nil
}

// Limits on a planned path, measured as the largest change of each joint from
// where the arm starts. A jog or a short hop near the ice maker never needs
// more; a bigger change means the planner found a long way round, which is
// what swung a glass into the arm's base.
const (
	maxBaseTurnDeg    = 30.0
	maxJointChangeDeg = 90.0
)

// pathCheck returns the largest change of each joint (degrees) from the first
// waypoint over the whole path, and an error naming the first limit exceeded.
func pathCheck(arm [][]float64) ([]float64, error) {
	if len(arm) == 0 {
		return nil, errors.New("the plan has no arm waypoints")
	}
	maxChange := make([]float64, len(arm[0]))
	for _, wp := range arm {
		for j := range maxChange {
			if j < len(wp) {
				maxChange[j] = math.Max(maxChange[j], math.Abs(wp[j]-arm[0][j])*180/math.Pi)
			}
		}
	}
	if maxChange[0] > maxBaseTurnDeg {
		return maxChange, fmt.Errorf("the base would turn %.0f degrees (limit %.0f)", maxChange[0], maxBaseTurnDeg)
	}
	for j, d := range maxChange {
		if d > maxJointChangeDeg {
			return maxChange, fmt.Errorf("joint %d would turn %.0f degrees (limit %.0f)", j+1, d, maxJointChangeDeg)
		}
	}
	return maxChange, nil
}

// toWire turns a trajectory into the plain maps and slices a DoCommand can carry.
func toWire(traj motionplan.Trajectory) []any {
	out := make([]any, 0, len(traj))
	for _, step := range traj {
		m := map[string]any{}
		for name, inputs := range step {
			vals := make([]any, len(inputs))
			for i, v := range inputs {
				vals[i] = v
			}
			m[name] = vals
		}
		out = append(out, m)
	}
	return out
}

type poseValue struct {
	OX    float64 `json:"o_x"`
	OY    float64 `json:"o_y"`
	OZ    float64 `json:"o_z"`
	Theta float64 `json:"theta"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Z     float64 `json:"z"`
}

type savedPose struct {
	PoseName  string    `json:"pose_name"`
	PoseValue poseValue `json:"pose_value"`
}

func toValue(p spatialmath.Pose) poseValue {
	ov := p.Orientation().OrientationVectorDegrees()
	pt := p.Point()
	r := func(v float64, d float64) float64 { return math.Round(v*d) / d }
	return poseValue{OX: r(ov.OX, 1e4), OY: r(ov.OY, 1e4), OZ: r(ov.OZ, 1e4), Theta: r(ov.Theta, 10),
		X: r(pt.X, 10), Y: r(pt.Y, 10), Z: r(pt.Z, 10)}
}

func fromValue(v poseValue) spatialmath.Pose {
	return spatialmath.NewPose(r3.Vector{X: v.X, Y: v.Y, Z: v.Z},
		&spatialmath.OrientationVectorDegrees{OX: v.OX, OY: v.OY, OZ: v.OZ, Theta: v.Theta})
}

func loadPoses(path string) (map[string]savedPose, error) {
	out := map[string]savedPose{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var list []savedPose
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range list {
		out[p.PoseName] = p
	}
	return out, nil
}

func writePoses(path string, poses map[string]savedPose) error {
	names := make([]string, 0, len(poses))
	for n := range poses {
		names = append(names, n)
	}
	sort.Strings(names)
	list := make([]savedPose, 0, len(names))
	for _, n := range names {
		list = append(list, poses[n])
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// rotate turns the orientation about a world-frame axis, keeping the grip
// point where it is.
func rotate(o spatialmath.Orientation, axis r3.Vector, deg float64) spatialmath.Orientation {
	rot := spatialmath.NewPoseFromOrientation(&spatialmath.R4AA{Theta: deg * math.Pi / 180, RX: axis.X, RY: axis.Y, RZ: axis.Z})
	return spatialmath.Compose(rot, spatialmath.NewPoseFromOrientation(o)).Orientation()
}

// teachStep is one pose of the guided walkthrough.
type teachStep struct {
	name, instructions string
}

var teachSteps = []teachStep{
	{"ice_lever_hover", `CLAWS EMPTY, rolled so the fingers stack top and bottom (theta about -90: "rl 15" six times from
  theta 0). Closed, the claws' tip has a notch between its upper and lower prong: use it as the hook, so the flap's
  top edge sits in it. Open them only if the edge doesn't fit the notch. Portafilter out of the claws.
  Point the claws at the ice maker: pointing about (0, -1, 0); use yl / yr to turn, td / tu to tilt.
  Then tilt them 30 degrees down ("td 15" twice): pointing about (0, -0.87, -0.5).
  Move about 100 mm ABOVE the spot where the claw tips will catch the flap (the dark window at the top of the
  front oval): x about -509, tips just in front of the steel face (face at y -540), so that a straight move DOWN
  lands the tips on the flap's top edge (z about 395). Cocktails' hover is exactly 100 mm above its engage pose.
  From home, get there in one planned move first: "to -509 -420 495", then fine-tune with small jogs.
  Type "ok" to save.`},
	{"ice_lever_engage", `Move straight down (z-, small steps) until the claw tips sit on the flap's top edge, placed so that
  pulling toward you and down would swing the flap's top out. Don't pull yet.
  Type "ok" to save.`},
	{"ice_lever_pulled", `Pull: y+ and z- in small steps (Cocktails pulls about 10 mm toward the arm and 20 mm down)
  until ice flows. Note whether ice stops when you back off.
  Type "ok" to save. Then go back: "go ice_lever_engage", then "go ice_lever_hover".`},
	{"ice_deposit_place", `GLASS IN THE CLAWS: claws level (pointing about (0, -1, 0)), theta about 0. "open", put a glass in the
  claws by hand, "close". The glass is NOT modelled: move it in small steps.
  Get in front of the ice maker at glass height first: "to -507 -480 115" (grip point about 70-85 mm above the
  glass's base, as in the staging pose; the tray top is at z about 30, the steel overhang's underside at about 228).
  Don't stop further out than y -480: the cup rack's shield (clean-cup-area-shield) reaches the claws there.
  Then forward along the claws (f; not y-, which slides the yawed claws sideways) under the overhang until the
  glass is centred under the chute (y about -560 to -580),
  and z- until its base is a few mm above the tray.
  Type "ok" to save.`},
	{"ice_deposit_approach", `Move straight back along the claws (b, never y+: the claws run ~1.5 mm from the cup rack's
  shield, and a sideways path clips it) about 100 mm, to y about -480, at the same height. The coffee service
  defines this pose as ice_deposit_place backed 100 mm along the claws, so the value saved here is a check.
  Type "ok" to save. That's the last pose: "q" to quit.`},
}

const help = `commands (a distance in mm, max 30, or an angle in degrees, max 15; then Enter):
  x+ / x-  N     move along world X       (the ice maker spans x -638..-377)
  y+ / y-  N     move along world Y       (+y = toward the arm, away from the ice maker)
  z+ / z-  N     move along world Z
  f / b    N     forward / back along the claws' pointing direction
  td / tu  DEG   tilt the claws' pointing direction down / up
  yl / yr  DEG   turn the pointing direction left / right about world Z (seen from above: CCW / CW)
  rl / rr  DEG   roll the claws about their pointing direction (theta - / +)
  open / close   open or close the gripper
  p              print the grip-point pose
  save NAME      save the current pose as NAME
  ok             save the current pose for the current guided step and go to the next one
  skip           go to the next guided step without saving
  step           show the current guided step's instructions again
  go NAME        planned move to a saved pose up to 150 mm away (shows the plan, asks first)
  to X Y Z       planned move to a world point up to 150 mm away, keeping the claws' orientation (asks first)
  glass on|off   model a glass held at mid-height in the claws (or stop modelling it)
  ls             list saved poses
  q              quit (the arm stays where it is)
Every move is planned around every obstacle, checked (the base may turn at most 30 degrees and no joint more
than 90), then exactly that plan is executed. Only the claws may touch the flap (ice-maker-lever). A glass is
modelled only after "glass on" (or answering yes at startup): say so whenever one is in the claws.`

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	address := flag.String("address", "cappuccina-main.oeq47g5p1m.viam.cloud", "machine address")
	apiKey := flag.String("api-key", os.Getenv("VIAM_API_KEY"), "API key (or VIAM_API_KEY)")
	apiKeyID := flag.String("api-key-id", os.Getenv("VIAM_API_KEY_ID"), "API key ID (or VIAM_API_KEY_ID)")
	gripperName := flag.String("gripper", "gripper", "gripper component name")
	out := flag.String("out", "ice-poses.json", "where saved poses go (claws-position-switch format)")
	glassDiameter := flag.Float64("glass-diameter", 78, "held glass diameter, mm (Cappuccina's glass_dimensions)")
	glassHeight := flag.Float64("glass-height", 165, "held glass height, mm (Cappuccina's glass_dimensions)")
	flag.Parse()
	if *apiKey == "" || *apiKeyID == "" {
		return errors.New("set VIAM_API_KEY and VIAM_API_KEY_ID")
	}

	ctx := context.Background()
	logger := logging.NewLogger("icejog")
	logger.SetLevel(logging.WARN)
	machine, err := client.New(ctx, *address, logger,
		client.WithDialOptions(rpc.WithEntityCredentials(*apiKeyID,
			rpc.Credentials{Type: rpc.CredentialsTypeAPIKey, Payload: *apiKey})))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() {
		if err := machine.Close(ctx); err != nil {
			logger.Warnf("closing machine connection: %v", err)
		}
	}()
	mot, err := motion.FromProvider(machine, "motion")
	if err != nil {
		return err
	}
	grip, err := gripper.FromProvider(machine, *gripperName)
	if err != nil {
		return err
	}
	poses, err := loadPoses(*out)
	if err != nil {
		return err
	}
	fsCfg, err := machine.FrameSystemConfig(ctx)
	if err != nil {
		return fmt.Errorf("frame system: %w", err)
	}
	// Collision allows may only name frames that carry geometry; the planner
	// refuses any other name (world, geometry-less frames like grip-point).
	var frames []string
	for _, part := range fsCfg.Parts {
		if part.FrameConfig.Geometry() != nil || part.ModelFrame != nil {
			frames = append(frames, part.FrameConfig.Name())
		}
	}

	// glass is the held glass's model while one is in the claws, nil otherwise.
	var glass *referenceframe.LinkInFrame
	stdin := bufio.NewReader(os.Stdin)

	// move plans a move, checks the path, and executes exactly that plan.
	// confirm asks before moving and prints what the path does.
	move := func(goal spatialmath.Pose, linear, confirm bool) {
		cons := constraints(frames, linear)
		var ws *referenceframe.WorldState
		if glass != nil {
			var err error
			ws, err = referenceframe.NewWorldState(nil, []*referenceframe.LinkInFrame{glass})
			if err != nil {
				fmt.Printf("  glass model: %v\n", err)
				return
			}
			for _, f := range glassTouches {
				cons.CollisionSpecification[0].Allows = append(cons.CollisionSpecification[0].Allows,
					motionplan.CollisionSpecificationAllowedFrameCollisions{Frame1: heldGlassFrame, Frame2: f})
			}
		}
		resp, err := mot.DoCommand(ctx, map[string]any{motion.DoPlan: motion.MoveReq{
			ComponentName: gripPoint,
			Destination:   referenceframe.NewPoseInFrame(referenceframe.World, goal),
			WorldState:    ws,
			Constraints:   cons,
			Extra:         map[string]any{"timeout": 15.0},
		}})
		if err != nil {
			fmt.Printf("  no plan: %v\n", err)
			return
		}
		traj, ok := resp[motion.DoPlan].(motionplan.Trajectory)
		if !ok {
			fmt.Printf("  unexpected plan response %T; not moving\n", resp[motion.DoPlan])
			return
		}
		var armPath [][]float64
		for _, step := range traj {
			armPath = append(armPath, step["arm"])
		}
		change, err := pathCheck(armPath)
		if err != nil {
			fmt.Printf("  refused, not moving: %v. Get there in shorter hops.\n", err)
			return
		}
		if confirm {
			fmt.Printf("  plan: %d waypoints; largest joint changes (deg) J1..J6: %.0f %.0f %.0f %.0f %.0f %.0f\n",
				len(traj), change[0], change[1], change[2], change[3], change[4], change[5])
			fmt.Print("  Enter to go, anything else to skip: ")
			if ans, _ := stdin.ReadString('\n'); strings.TrimSpace(ans) != "" {
				return
			}
		}
		if _, err := mot.DoCommand(ctx, map[string]any{motion.DoExecute: toWire(traj), motion.DoExecuteCheckStart: 0.02}); err != nil {
			fmt.Printf("  move failed: %v\n", err)
		}
	}

	fmt.Println(help)
	fmt.Print(`
before you start:
  1. the coffee queue is paused ({"cancel": true})
  2. the portafilter is out of the claws
  3. a hand is on the e-stop
press Enter when all three are true (Ctrl-C to stop): `)
	if _, err := stdin.ReadString('\n'); err != nil {
		return err
	}
	fmt.Print("is there a glass in the claws right now? [y/N] ")
	if ans, _ := stdin.ReadString('\n'); strings.HasPrefix(strings.ToLower(strings.TrimSpace(ans)), "y") {
		cur, err := machine.TransformPose(ctx, referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewZeroPose()), referenceframe.World, nil)
		if err != nil {
			return err
		}
		if glass, err = glassLink(cur.Pose(), *glassDiameter, *glassHeight); err != nil {
			return err
		}
		fmt.Println("  modelling the glass, centred on the claws (hold it at mid-height)")
	}
	step := 0
	for step < len(teachSteps) {
		if _, done := poses[teachSteps[step].name]; !done {
			break
		}
		step++
	}
	showStep := func() {
		if step >= len(teachSteps) {
			fmt.Println("\nall guided poses are saved (go NAME / save NAME still work); q to quit.")
			return
		}
		s := teachSteps[step]
		fmt.Printf("\n=== step %d/%d: %s ===\n  %s\n\n", step+1, len(teachSteps), s.name, s.instructions)
	}
	save := func(name string, p spatialmath.Pose) bool {
		poses[name] = savedPose{PoseName: name, PoseValue: toValue(p)}
		if err := writePoses(*out, poses); err != nil {
			fmt.Printf("  save failed: %v\n", err)
			return false
		}
		fmt.Printf("  saved %s to %s\n", name, *out)
		return true
	}
	showStep()
	for {
		cur, err := machine.TransformPose(ctx, referenceframe.NewPoseInFrame(gripPoint, spatialmath.NewZeroPose()), referenceframe.World, nil)
		if err != nil {
			return err
		}
		pose := cur.Pose()
		pt := pose.Point()
		ov := pose.Orientation().OrientationVectorDegrees()
		dir := r3.Vector{X: ov.OX, Y: ov.OY, Z: ov.OZ}.Normalize()
		label := "done"
		if step < len(teachSteps) {
			label = teachSteps[step].name
		}
		if glass != nil {
			label += " +glass"
		}
		fmt.Printf("[%s] grip-point (%.1f, %.1f, %.1f) pointing (%.2f, %.2f, %.2f) > ", label, pt.X, pt.Y, pt.Z, dir.X, dir.Y, dir.Z)

		line, err := stdin.ReadString('\n')
		if err != nil {
			return err
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		cmd := fields[0]
		arg := ""
		if len(fields) > 1 {
			arg = fields[1]
		}
		amount := func(def, limit float64) (float64, bool) {
			v := def
			if arg != "" {
				if _, err := fmt.Sscanf(arg, "%f", &v); err != nil {
					fmt.Println("  not a number:", arg)
					return 0, false
				}
			}
			if v <= 0 || v > limit {
				fmt.Printf("  must be between 0 and %.0f\n", limit)
				return 0, false
			}
			return v, true
		}

		translations := map[string]r3.Vector{
			"x+": {X: 1}, "x-": {X: -1}, "y+": {Y: 1}, "y-": {Y: -1}, "z+": {Z: 1}, "z-": {Z: -1},
			"f": dir, "b": dir.Mul(-1),
		}
		if d, ok := translations[cmd]; ok {
			if mm, ok := amount(5, maxJogMM); ok {
				move(spatialmath.NewPose(pt.Add(d.Mul(mm)), pose.Orientation()), true, false)
			}
			continue
		}

		horizontal := dir.Cross(r3.Vector{Z: 1})
		switch cmd {
		case "td", "tu", "yl", "yr", "rl", "rr":
			deg, ok := amount(5, maxRotateDeg)
			if !ok {
				continue
			}
			var axis r3.Vector
			switch cmd {
			case "td", "tu":
				if horizontal.Norm() < 0.05 {
					fmt.Println("  the claws point straight up or down; tilt is undefined there")
					continue
				}
				axis = horizontal.Normalize()
				if cmd == "td" {
					deg = -deg
				}
			case "yl", "yr":
				axis = r3.Vector{Z: 1}
				if cmd == "yr" {
					deg = -deg
				}
			case "rl", "rr":
				axis = dir
				if cmd == "rl" {
					deg = -deg
				}
			}
			move(spatialmath.NewPose(pt, rotate(pose.Orientation(), axis, deg)), false, false)
		case "open":
			if err := grip.Open(ctx, nil); err != nil {
				fmt.Printf("  open failed: %v\n", err)
			}
		case "close":
			if _, err := grip.Grab(ctx, nil); err != nil {
				fmt.Printf("  close failed: %v\n", err)
			}
		case "p":
			v := toValue(pose)
			raw, _ := json.Marshal(v)
			fmt.Printf("  %s\n", raw)
		case "save":
			if arg == "" {
				fmt.Println("  save NAME")
				continue
			}
			save(arg, pose)
		case "ok":
			if step >= len(teachSteps) {
				fmt.Println("  no guided step left; use save NAME")
				continue
			}
			if save(teachSteps[step].name, pose) {
				step++
				showStep()
			}
		case "skip":
			if step < len(teachSteps) {
				step++
			}
			showStep()
		case "step":
			showStep()
		case "ls":
			for n, p := range poses {
				raw, _ := json.Marshal(p.PoseValue)
				fmt.Printf("  %s %s\n", n, raw)
			}
		case "to":
			if len(fields) != 4 {
				fmt.Println("  to X Y Z   (world mm)")
				continue
			}
			var target r3.Vector
			if _, err := fmt.Sscanf(strings.Join(fields[1:], " "), "%f %f %f", &target.X, &target.Y, &target.Z); err != nil {
				fmt.Println("  to X Y Z   (world mm)")
				continue
			}
			if d := target.Sub(pt).Norm(); d > maxHopMM {
				fmt.Printf("  refused: %.0f mm away (limit %.0f); go in shorter hops\n", d, maxHopMM)
				continue
			}
			fmt.Printf("  planned move to (%.0f, %.0f, %.0f), %.0f mm away, keeping the claws' orientation\n",
				target.X, target.Y, target.Z, target.Sub(pt).Norm())
			move(spatialmath.NewPose(target, pose.Orientation()), false, true)
		case "go":
			p, ok := poses[arg]
			if !ok {
				fmt.Println("  no saved pose", arg)
				continue
			}
			goal := fromValue(p.PoseValue)
			if d := goal.Point().Sub(pt).Norm(); d > maxHopMM {
				fmt.Printf("  refused: %s is %.0f mm away (limit %.0f); go in shorter hops (to X Y Z)\n", arg, d, maxHopMM)
				continue
			}
			fmt.Printf("  planned move to %s, %.0f mm away\n", arg, goal.Point().Sub(pt).Norm())
			move(goal, false, true)
		case "glass":
			switch arg {
			case "on":
				g, err := glassLink(pose, *glassDiameter, *glassHeight)
				if err != nil {
					fmt.Printf("  glass model: %v\n", err)
					continue
				}
				glass = g
				fmt.Println("  modelling a glass centred on the claws (hold it at mid-height)")
			case "off":
				glass = nil
				fmt.Println("  no glass modelled")
			default:
				fmt.Println("  glass on | glass off")
			}
		case "q":
			return nil
		case "h", "help", "?":
			fmt.Println(help)
		default:
			fmt.Println("  unknown command (h for help)")
		}
	}
}
