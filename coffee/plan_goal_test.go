package coffee

import (
	"strings"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func sliderPlan(t *testing.T, positions ...float64) (*referenceframe.FrameSystem, motionplan.Plan) {
	t.Helper()
	fs := referenceframe.NewEmptyFrameSystem("test")
	slider, err := referenceframe.NewTranslationalFrame("slider", r3.Vector{X: 1}, referenceframe.Limit{Min: -1000, Max: 1000})
	if err != nil {
		t.Fatalf("new slider frame: %v", err)
	}
	if err := fs.AddFrame(slider, fs.World()); err != nil {
		t.Fatalf("add slider frame: %v", err)
	}
	traj := make([]*referenceframe.LinearInputs, len(positions))
	for i, x := range positions {
		traj[i] = referenceframe.FrameSystemInputs{"slider": {x}}.ToLinearInputs()
	}
	plan, err := motionplan.NewSimplePlanFromTrajectory(traj, fs)
	if err != nil {
		t.Fatalf("new plan: %v", err)
	}
	return fs, plan
}

func sliderGoalRequest(fs *referenceframe.FrameSystem, goal spatialmath.Pose) *armplanning.PlanRequest {
	return &armplanning.PlanRequest{
		FrameSystem: fs,
		Goals: []*armplanning.PlanState{armplanning.NewPlanState(referenceframe.FrameSystemPoses{
			"slider": referenceframe.NewPoseInFrame(referenceframe.World, goal),
		}, nil)},
	}
}

func TestPlanShortOfGoal(t *testing.T) {
	fs, plan := sliderPlan(t, 0, 50, 100)
	tilted := &spatialmath.OrientationVectorDegrees{OZ: 1, Theta: 5}
	tests := []struct {
		name    string
		goal    spatialmath.Pose
		wantErr string
	}{
		{name: "ends on the goal", goal: spatialmath.NewPoseFromPoint(r3.Vector{X: 100})},
		{name: "ends within tolerance", goal: spatialmath.NewPoseFromPoint(r3.Vector{X: 100 + planGoalTolMm/2})},
		{name: "ends short of the goal", goal: spatialmath.NewPoseFromPoint(r3.Vector{X: 105}), wantErr: "mm from the goal"},
		{name: "ends turned from the goal", goal: spatialmath.NewPose(r3.Vector{X: 100}, tilted), wantErr: "° from the goal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := planShortOfGoal(sliderGoalRequest(fs, tt.goal), plan)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("planShortOfGoal = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("planShortOfGoal = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}

	t.Run("no plan", func(t *testing.T) {
		if err := planShortOfGoal(sliderGoalRequest(fs, spatialmath.NewZeroPose()), nil); err == nil {
			t.Fatal("planShortOfGoal(nil plan) = nil, want an error")
		}
	})
}
