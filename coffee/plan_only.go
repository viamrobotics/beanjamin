package coffee

import (
	"math"
	"time"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

// dryRun collects what a plan_only execute_action would have done: each
// planned move with how far it turns every joint from its start and how low
// the arm's flange gets, the gripper actions and the waits, in order. Nothing
// is handed to the arm or the gripper.
type dryRun struct {
	arm   string
	steps []any
}

func (d *dryRun) record(m move) {
	entry := map[string]any{}
	if m.positions != nil {
		entry["move"] = m.name
		entry["waypoints"] = len(m.positions)
		entry["max_joint_change_degs"] = roundedDegs(jointTurns(m.start, m.positions))
		entry["end_joints_degs"] = roundedDegs(jointDegs(m.positions[len(m.positions)-1]))
		if m.scene != nil {
			if z, ok := minFlangeZ(m.scene.fs, d.arm, m.positions); ok {
				entry["min_flange_z_mm"] = math.Round(z)
			}
		}
	}
	switch m.gripper {
	case openGripperAction:
		entry["gripper"] = "open"
	case closeGripperAction:
		entry["gripper"] = "close"
	case noGripperAction:
	}
	if m.run != nil {
		entry["not_run"] = m.name
	}
	if m.sleep > 0 && m.positions == nil && m.gripper == noGripperAction {
		entry["wait"] = m.name
		entry["wait_sec"] = m.sleep.Round(time.Millisecond).Seconds()
	}
	if len(entry) > 0 {
		d.steps = append(d.steps, entry)
	}
}

func jointDegs(joints []referenceframe.Input) []float64 {
	out := make([]float64, len(joints))
	for i, j := range joints {
		out[i] = radToDeg(j)
	}
	return out
}

func roundedDegs(degs []float64) []any {
	out := make([]any, len(degs))
	for i, d := range degs {
		out[i] = math.Round(d*10) / 10
	}
	return out
}

// minFlangeZ is the lowest world height the end of the arm's own chain (its
// flange) reaches at any of positions.
func minFlangeZ(fs *referenceframe.FrameSystem, arm string, positions [][]referenceframe.Input) (float64, bool) {
	if fs == nil || fs.Frame(arm) == nil {
		return 0, false
	}
	lowest, found := math.Inf(1), false
	for _, p := range positions {
		inputs := referenceframe.NewZeroInputs(fs)
		inputs[arm] = p
		tf, err := fs.Transform(inputs.ToLinearInputs(), referenceframe.NewPoseInFrame(arm, spatialmath.NewZeroPose()), referenceframe.World)
		if err != nil {
			return 0, false
		}
		lowest, found = math.Min(lowest, tf.(*referenceframe.PoseInFrame).Pose().Point().Z), true
	}
	return lowest, found
}
