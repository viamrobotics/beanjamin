package coffee

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
)

type JointLimitDegs struct {
	MinDegs float64 `json:"min_degs"`
	MaxDegs float64 `json:"max_degs"`
}

func applyJointLimits(logger logging.Logger, fs *referenceframe.FrameSystem, overrides map[string]map[string]JointLimitDegs) error {
	for fName, mods := range overrides {
		f := fs.Frame(fName)
		if f == nil {
			return fmt.Errorf("frame %q in input_range_override doesn't exist", fName)
		}

		sm, ok := f.(*referenceframe.SimpleModel)
		if !ok {
			return fmt.Errorf("can only override joints for SimpleModel, not %T (frame %q)", f, fName)
		}

		resolved := make(map[string]referenceframe.Limit, len(mods))
		moveableNames := sm.MoveableFrameNames()
		for key, limit := range mods {
			if limit.MinDegs >= limit.MaxDegs {
				return fmt.Errorf("invalid joint limit for %q joint %q: min_degs (%v) must be < max_degs (%v)", fName, key, limit.MinDegs, limit.MaxDegs)
			}
			matched := false
			for i, name := range moveableNames {
				if key == name || key == strconv.Itoa(i) {
					resolved[name] = referenceframe.Limit{
						Min: limit.MinDegs * math.Pi / 180.0,
						Max: limit.MaxDegs * math.Pi / 180.0,
					}
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("frame %q has no joint matching %q (moveable joints: %v)", fName, key, moveableNames)
			}
		}

		newModel, err := referenceframe.NewModelWithLimitOverrides(sm, resolved)
		if err != nil {
			return fmt.Errorf("override limits on %q: %w", fName, err)
		}
		if err := fs.ReplaceFrame(newModel); err != nil {
			return fmt.Errorf("replace frame %q: %w", fName, err)
		}
		logger.Infof("applied joint limit overrides to frame %q: %v", fName, mods)
	}
	return nil
}

func radToDeg(r float64) float64 { return r * 180 / math.Pi }

func degToRad(d float64) float64 { return d * math.Pi / 180 }

// jointWindow narrows an arm's joint limits, in degrees by joint index (0 is
// the base), for a stretch of moves: planned against a frame system it was
// applied to, a move can only reach goal solutions inside it.
type jointWindow map[int]JointLimitDegs

// apply returns a copy of fs whose arm frame keeps only the part of its limits
// inside w; fs itself is left alone.
func (w jointWindow) apply(fs *referenceframe.FrameSystem, armName string) (*referenceframe.FrameSystem, error) {
	out, err := copyFrameSystem(fs)
	if err != nil {
		return nil, err
	}
	sm, ok := out.Frame(armName).(*referenceframe.SimpleModel)
	if !ok {
		return nil, fmt.Errorf("can only window the joints of a SimpleModel, not %T (frame %q)", out.Frame(armName), armName)
	}
	names, dof := sm.MoveableFrameNames(), sm.DoF()
	resolved := make(map[string]referenceframe.Limit, len(w))
	for j, lim := range w {
		if j < 0 || j >= len(names) || j >= len(dof) {
			return nil, fmt.Errorf("frame %q has no joint %d", armName, j)
		}
		lo, hi := max(dof[j].Min, degToRad(lim.MinDegs)), min(dof[j].Max, degToRad(lim.MaxDegs))
		if lo >= hi {
			return nil, fmt.Errorf("joint %d window %.0f°..%.0f° lies outside its limits %.0f°..%.0f°",
				j+1, lim.MinDegs, lim.MaxDegs, radToDeg(dof[j].Min), radToDeg(dof[j].Max))
		}
		resolved[names[j]] = referenceframe.Limit{Min: lo, Max: hi}
	}
	windowed, err := referenceframe.NewModelWithLimitOverrides(sm, resolved)
	if err != nil {
		return nil, fmt.Errorf("window the joints of %q: %w", armName, err)
	}
	if err := out.ReplaceFrame(windowed); err != nil {
		return nil, fmt.Errorf("replace frame %q: %w", armName, err)
	}
	return out, nil
}

// unwoundWrist is where home's wrist joints (J4 and J6) sit when they are not
// a full turn wound. home is a filter-frame pose, not joints, so the arm can
// stand at home with J4 277° and J6 -231.5° instead of -83° and 128.5°; from
// there the ice station's entry window (every joint within 179° of its start)
// rules out the solutions the station's poses need, and the planner fails
// with no reason given. explainWoundWrist names that cause.
var unwoundWrist = jointWindow{
	3: {MinDegs: -180, MaxDegs: 180},
	5: {MinDegs: -180, MaxDegs: 180},
}

// outside lists the joints of at that lie outside w, e.g. "J4 277°".
func (w jointWindow) outside(at []referenceframe.Input) []string {
	var out []string
	for j := range at {
		lim, ok := w[j]
		if !ok {
			continue
		}
		if d := radToDeg(at[j]); d < lim.MinDegs || d > lim.MaxDegs {
			out = append(out, fmt.Sprintf("J%d %.0f°", j+1, d))
		}
	}
	return out
}

// errWristWound marks a planning failure from a start whose wrist is a full
// turn wound.
var errWristWound = errors.New("the arm's wrist is a full turn wound")

// explainWoundWrist names the likely cause of a planning failure from a start
// whose wrist is a full turn wound (outside unwoundWrist), which the planner
// itself reports only as rejected solutions. Any other error, or a failure
// from an unwound start, is returned unchanged.
func explainWoundWrist(start []referenceframe.Input, err error) error {
	if err == nil || !errors.Is(err, errMotionPlanning) || errors.Is(err, errWristWound) {
		return err
	}
	wound := unwoundWrist.outside(start)
	if len(wound) == 0 {
		return err
	}
	return fmt.Errorf("%w (%s; at home they sit within ±180°), and this move could not be planned from there: "+
		"bring the arm home with its wrist unwound (hand-guide it in the xArm's manual mode with empty claws; "+
		"don't spin the wrist in place at home, the claws swing down past the arm's base) and try again: %w",
		errWristWound, strings.Join(wound, ", "), err)
}

// jointTurnLimit caps how far a planned move may turn each joint away from
// where the move starts: baseDegs for the base (joint index 0), jointDegs for
// every other joint.
type jointTurnLimit struct {
	baseDegs, jointDegs float64
}

// jointTurns is how far each joint gets from start anywhere along positions,
// in degrees.
func jointTurns(start []referenceframe.Input, positions [][]referenceframe.Input) []float64 {
	turns := make([]float64, len(start))
	for _, p := range positions {
		for j := range min(len(p), len(start)) {
			turns[j] = max(turns[j], math.Abs(radToDeg(p[j]-start[j])))
		}
	}
	return turns
}

// check refuses a planned move that turns a joint further than the limit,
// wrapped as a planning failure: nothing has moved yet.
func (l jointTurnLimit) check(name string, start []referenceframe.Input, positions [][]referenceframe.Input) error {
	for j, turn := range jointTurns(start, positions) {
		limit := l.jointDegs
		if j == 0 {
			limit = l.baseDegs
		}
		if turn > limit {
			return fmt.Errorf("%w: the plan for %q turns joint %d by %.0f° (limit %.0f°); refusing it before moving",
				errMotionPlanning, name, j+1, turn, limit)
		}
	}
	return nil
}
