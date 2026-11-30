package coffee

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"go.viam.com/rdk/logging"
)

func TestPlanningFailedBeforeCommit(t *testing.T) {
	planning := fmt.Errorf("%w (descend): no solution", errMotionPlanning)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"planning failure", planning, true},
		{"wrapped planning failure", fmt.Errorf("place: %w", planning), true},
		{"planning failure after commit", afterCommit(fmt.Errorf("retreat: %w", planning)), false},
		{"wrapped after commit", fmt.Errorf("place: %w", afterCommit(planning)), false},
		{"other failure", errors.New("gripper fault"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := planningFailedBeforeCommit(tc.err); got != tc.want {
				t.Errorf("planningFailedBeforeCommit(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestAfterCommitKeepsTheCause(t *testing.T) {
	err := afterCommit(fmt.Errorf("retreat: %w", context.Canceled))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("afterCommit hid the cause: %v", err)
	}
	if err.Error() != "retreat: context canceled" {
		t.Errorf("afterCommit changed the message: %q", err.Error())
	}
}

func TestObserveAtPoseReportsACancelInsteadOfSkipping(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{}, logger: logging.NewTestLogger(t)}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	candidates, err := s.observeAtPose(context.Background(), cancelCtx, &pickupTarget{label: "cup"}, "observe_a", 1, 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("observeAtPose after a cancel = (%v, %v), want a cancellation error", candidates, err)
	}
}
