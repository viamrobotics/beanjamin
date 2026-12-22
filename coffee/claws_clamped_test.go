package coffee

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// clampedCoffee is the service right after lock_portafilter (or grab_filter):
// the portafilter locked in the group head with the claws closed on it. The
// frame system service fails, so an action that gets past the guard and
// rebuilds the scene stops there instead of moving.
func clampedCoffee(t *testing.T) *beanjaminCoffee {
	t.Helper()
	s, _, _ := coffeeWithDirtyWorld(t, errors.New("no frame system in this test"))
	freshLease(s)
	s.scene().heldItemAttached = false
	s.scene().stagedGlassPlaced = false
	s.scene().filterFrameLocked = true
	s.scene().clawsClamped = true
	return s
}

func wantClampRefusal(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, errClawsClamped) {
		t.Fatalf("%s while clamped: err = %v, want errClawsClamped", what, err)
	}
	if !strings.Contains(err.Error(), "release_filter") {
		t.Errorf("%s while clamped: err = %q, want it to name release_filter as the way out", what, err)
	}
}

func TestClaimArmRefusesWhileClawsClamped(t *testing.T) {
	for _, automated := range []bool{false, true} {
		s := clampedCoffee(t)
		_, err := s.claimArm("keepalive purge", automated)
		wantClampRefusal(t, "claimArm", err)
		if s.lease.busy() {
			t.Errorf("automated=%v: a refused claim must hand the arm back", automated)
		}

		s.scene().clawsClamped = false
		if _, err := s.claimArm("keepalive purge", automated); err != nil {
			t.Errorf("automated=%v: claim with the claws released: %v", automated, err)
		}
	}
}

func TestLockThenGrabFilterIsRefused(t *testing.T) {
	s := clampedCoffee(t)
	_, err := s.executeAction(context.Background(), "grab_filter", actionOptions{})
	wantClampRefusal(t, "execute_action grab_filter", err)
	if s.lease.busy() {
		t.Error("a refused action must hand the arm back")
	}
}

func TestClampedRefusesOtherActions(t *testing.T) {
	for _, name := range []string{"grind_coffee", "tamp_ground", "lock_portafilter", "clean_portafilter"} {
		s := clampedCoffee(t)
		_, err := s.executeAction(context.Background(), name, actionOptions{})
		wantClampRefusal(t, "execute_action "+name, err)
	}
	s := clampedCoffee(t)
	_, err := s.runCupFlow(context.Background(), 1)
	wantClampRefusal(t, "run_cup_flow", err)
	wantClampRefusal(t, "keepalive purge", s.runPurge(context.Background()))
}

func TestClampedAllowsTheWaysOut(t *testing.T) {
	s := clampedCoffee(t)
	_, err := s.executeAction(context.Background(), "release_filter", actionOptions{})
	if err == nil || errors.Is(err, errClawsClamped) || !strings.Contains(err.Error(), "no gripper") {
		t.Errorf("release_filter while clamped: err = %v, want it past the guard (stopping at the missing gripper)", err)
	}

	s = clampedCoffee(t)
	_, err = s.executeAction(context.Background(), "unlock_portafilter", actionOptions{})
	if err == nil || errors.Is(err, errClawsClamped) || !strings.Contains(err.Error(), "unlock filter frame") {
		t.Errorf("unlock_portafilter while clamped: err = %v, want it past the guard (stopping at the rebuild)", err)
	}
	if !s.scene().clawsClamped {
		t.Error("an unlock that failed before leaving the group head must keep the claws clamped")
	}
	if s.lease.busy() {
		t.Error("the action must hand the arm back")
	}
}

func TestGrabFilterNeedsTheFilterReleased(t *testing.T) {
	tests := []struct {
		name          string
		locked, clamp bool
		want          string
	}{
		{"locked and clamped (lock, then grab)", true, true, "release_filter"},
		{"locked and released (lock, release, then grab)", true, false, ""},
		{"never locked", false, false, "lock_portafilter"},
	}
	for _, tc := range tests {
		s := sceneCoffee(t)
		s.scene().filterFrameLocked = tc.locked
		s.scene().clawsClamped = tc.clamp
		err := s.checkFilterReleased()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: err = %v, want nil", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err = %v, want a refusal naming %s", tc.name, err, tc.want)
		}
	}

	// After lock and release, execute_action grab_filter gets past both guards.
	s := clampedCoffee(t)
	s.scene().clawsClamped = false
	_, err := s.executeAction(context.Background(), "grab_filter", actionOptions{})
	if err == nil || errors.Is(err, errClawsClamped) || !strings.Contains(err.Error(), "no gripper") {
		t.Errorf("grab_filter after release: err = %v, want it past the guards (stopping at the missing gripper)", err)
	}
}

// An order runs lock_portafilter then release_filter, and grab_filter then
// unlock_portafilter, inside its own claim: the clamp guard sits on the claim,
// so the phases themselves never meet it.
func TestOrderPhasesAreNotBlockedByTheClamp(t *testing.T) {
	s := clampedCoffee(t)
	if err := s.releaseFilter(context.Background(), context.Background()); errors.Is(err, errClawsClamped) {
		t.Errorf("release_filter phase after lock: %v", err)
	}
	if err := s.unlockPortaFilter(context.Background(), context.Background()); errors.Is(err, errClawsClamped) {
		t.Errorf("unlock_portafilter phase after grab: %v", err)
	}
}

func TestProceedAndResetWorldForgetTheClamp(t *testing.T) {
	for _, op := range []string{"proceed", "reset_world"} {
		s, _, _ := coffeeWithDirtyWorld(t, nil)
		freshLease(s)
		s.scene().clawsClamped = true
		var err error
		if op == "proceed" {
			_, err = s.proceedQueue(context.Background())
		} else {
			_, err = s.resetWorld(context.Background())
		}
		if err != nil {
			t.Fatalf("%s while clamped: %v", op, err)
		}
		if s.scene().clawsClamped {
			t.Errorf("%s must forget the clamp", op)
		}
		if _, err := s.claimArm("execute_action grind_coffee", false); err != nil {
			t.Errorf("claim after %s: %v", op, err)
		}
	}
}

func TestStrandedStateListsTheClamp(t *testing.T) {
	s := sceneCoffee(t)
	s.scene().clawsClamped = true
	if got := s.strandedState(); !slices.Contains(got, "claws closed on the locked portafilter") {
		t.Errorf("strandedState = %v, want the clamp listed", got)
	}
}
