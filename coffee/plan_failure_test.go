package coffee

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

func TestCollisionReason(t *testing.T) {
	inputs := func(n int) []*referenceframe.LinearInputs { return make([]*referenceframe.LinearInputs, n) }
	for _, tc := range []struct {
		name      string
		err       error
		want      string
		wantNamed bool
	}{
		{
			name: "every solution hits the same part",
			err: fmt.Errorf("plan: %w", &armplanning.IkConstraintError{Count: 4, FailuresByType: map[string][]*referenceframe.LinearInputs{
				"robot constraint: violation between glass and ice-maker-platform_origin geometries": inputs(4),
			}}),
			want:      "every way to reach the target is blocked: glass and ice-maker-platform would collide (100%)",
			wantNamed: true,
		},
		{
			name: "most frequent collision first",
			err: &armplanning.IkConstraintError{Count: 4, FailuresByType: map[string][]*referenceframe.LinearInputs{
				"robot constraint: violation between arm:wrist and table_origin geometries":               inputs(1),
				"obstacle constraint: violation between gripper:claws and fridge-handle-ball: geometries": inputs(3),
			}},
			want:      "every way to reach the target is blocked: gripper:claws and fridge-handle-ball would collide (75%), arm:wrist and table would collide (25%)",
			wantNamed: true,
		},
		{
			name:      "start already in collision",
			err:       errors.New("start: robot constraint: violation between cup and ice-maker-top_origin geometries"),
			want:      "start: cup and ice-maker-top would collide",
			wantNamed: true,
		},
		{
			name: "no collision named",
			err:  errors.New("linear with cbirrt not allowed and no direct solutions found"),
			want: "linear with cbirrt not allowed and no direct solutions found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, named := collisionReason(tc.err)
			if got.Error() != tc.want || named != tc.wantNamed {
				t.Errorf("collisionReason = %q, %v, want %q, %v", got, named, tc.want, tc.wantNamed)
			}
		})
	}
}

func TestChunkFailureNamesTheCollision(t *testing.T) {
	s, _, end := chunkCoffee(t)
	fs := s.scene().fs
	addBox := func(name, parent string, at spatialmath.Pose) {
		t.Helper()
		box, err := spatialmath.NewBox(at, r3.Vector{X: 60, Y: 60, Z: 60}, name)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := referenceframe.NewStaticFrameWithGeometry(name, at, box)
		if err != nil {
			t.Fatal(err)
		}
		if err := fs.AddFrame(frame, fs.Frame(parent)); err != nil {
			t.Fatal(err)
		}
	}
	addBox("glass", componentClaws, spatialmath.NewZeroPose())
	addBox("shelf_origin", referenceframe.World, clawsPose(t, fs, chunkArmB))

	err := s.inChunk("test", func() error {
		recordStepNamed(t, s, "a")
		return s.executeStep(context.Background(), context.Background(),
			Step{PoseName: "b", PoseSwitch: s.clawsSw, LinearConstraint: defaultApproachConstraint})
	})
	if !errors.Is(err, errMotionPlanning) {
		t.Fatalf("inChunk = %v, want a planning error", err)
	}
	for _, want := range []string{`at "b", motion 2 of 2`, "and shelf would collide"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("inChunk = %v, want it to say %q", err, want)
		}
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
}
