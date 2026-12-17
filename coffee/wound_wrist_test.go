package coffee

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.viam.com/rdk/referenceframe"
)

func TestJointWindowOutside(t *testing.T) {
	got := unwoundWrist.outside(degs(11, -25, -27, 277, 99, -231.5))
	if strings.Join(got, ", ") != "J4 277°, J6 -232°" {
		t.Errorf("outside = %v, want J4 and J6 named", got)
	}
	if got := unwoundWrist.outside(degs(11, -25, -27, -83, 99, 128.5)); len(got) != 0 {
		t.Errorf("an unwound home reported outside the window: %v", got)
	}
}

func TestExplainWoundWrist(t *testing.T) {
	wound := degs(11, -25, -27, 277, 99, 128.5)
	planning := fmt.Errorf("%w: Failed to solve the first plan. Rejected solutions before giving up: 0", errMotionPlanning)
	err := explainWoundWrist(wound, planning)
	if !errors.Is(err, errWristWound) || !errors.Is(err, errMotionPlanning) || !strings.Contains(err.Error(), "J4 277°") {
		t.Errorf("err = %v, want the wound wrist named, still a planning failure", err)
	}
	if again := explainWoundWrist(wound, err); again != err {
		t.Errorf("explained twice: %v", again)
	}
	if got := explainWoundWrist(degs(11, -25, -27, -83, 99, 128.5), planning); got != planning {
		t.Errorf("a failure from an unwound wrist became %v", got)
	}
	// A wound wrist alone is no reason to refuse: a move that plans from it
	// runs as before.
	if got := explainWoundWrist(wound, nil); got != nil {
		t.Errorf("a planned move from a wound wrist became %v", got)
	}
	other := errors.New("arm offline")
	if got := explainWoundWrist(wound, other); got != other {
		t.Errorf("a non-planning failure became %v", got)
	}
}

// ice_pull_flap run by hand from a wrist a full turn wound can't reach the
// hover within the entry's window: it fails naming the wound wrist instead
// of the planner's bare "rejected solutions", and nothing moves.
func TestIceEntryFromAWoundWristFailsClearly(t *testing.T) {
	s, f := iceTestCoffee(t)
	f.at = []referenceframe.Input{0.1, -0.4, -0.6, degToRad(200), 1.0, 0}
	end := s.startRun(context.Background(), context.Background(), "ice_pull_flap", false)
	err := s.icePullFlap(context.Background(), context.Background())
	_ = end()
	if !errors.Is(err, errWristWound) || !strings.Contains(err.Error(), "J4 200°") || !strings.HasPrefix(err.Error(), "ice_pull_flap: ") {
		t.Errorf("err = %v, want ice_pull_flap refused naming the wound J4", err)
	}
	if len(f.moves) != 0 {
		t.Errorf("ran %d moves", len(f.moves))
	}
}

func TestWithGlassRefusesWhileAGlassIsStaged(t *testing.T) {
	s := glassSwapService(t)
	s.scene().stagedGlassPlaced = true
	restore, err := s.swapFilterForGlass(context.Background())
	if err == nil {
		restore()
		t.Fatal("with_glass modeled a second glass while one stands staged")
	}
	if !strings.Contains(err.Error(), "ice_regrab_glass") {
		t.Errorf("err = %v, want it to point at ice_regrab_glass", err)
	}
	if s.scene().heldItemAttached || s.scene().fs.Frame(componentFilter) == nil {
		t.Error("the refusal changed the scene")
	}
}
