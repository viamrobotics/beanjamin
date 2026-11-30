package coffee

import (
	"testing"
	"time"

	"go.viam.com/rdk/motionplan/armplanning"
)

func TestWithPlanTimeout(t *testing.T) {
	t.Run("nil options get armplanning defaults under our timeout", func(t *testing.T) {
		opts := withPlanTimeout(nil)
		if opts == nil {
			t.Fatal("withPlanTimeout(nil) = nil, want defaults")
		}
		if opts.Timeout != motionPlanTimeout.Seconds() {
			t.Errorf("Timeout = %v, want %v", opts.Timeout, motionPlanTimeout.Seconds())
		}
		if want := armplanning.NewBasicPlannerOptions().CollisionBufferMM; opts.CollisionBufferMM != want {
			t.Errorf("CollisionBufferMM = %v, want armplanning's default %v", opts.CollisionBufferMM, want)
		}
	})

	t.Run("caller options keep their settings but lose the 300s default", func(t *testing.T) {
		opts := withPlanTimeout(freeMovePlannerOptions())
		if opts.CollisionBufferMM != freeMoveCollisionBufferMM {
			t.Errorf("CollisionBufferMM = %v, want %v", opts.CollisionBufferMM, freeMoveCollisionBufferMM)
		}
		if opts.Timeout != motionPlanTimeout.Seconds() {
			t.Errorf("Timeout = %v, want %v", opts.Timeout, motionPlanTimeout.Seconds())
		}
	})

	t.Run("timeout is at most fifteen seconds", func(t *testing.T) {
		if motionPlanTimeout > 15*time.Second {
			t.Errorf("motionPlanTimeout = %v, want no more than 15s", motionPlanTimeout)
		}
	})
}

func TestWithPlanTimeoutRefusesPartialPlans(t *testing.T) {
	asked := armplanning.NewBasicPlannerOptions()
	asked.ReturnPartialPlan = true
	if withPlanTimeout(asked).ReturnPartialPlan {
		t.Error("withPlanTimeout kept ReturnPartialPlan; PlanMotion would then return a plan short of its goals with a nil error")
	}
	if withPlanTimeout(nil).ReturnPartialPlan {
		t.Error("withPlanTimeout(nil) set ReturnPartialPlan")
	}
}

func TestPlanDuration(t *testing.T) {
	if got := planDuration(nil); got != 0 {
		t.Errorf("planDuration(nil) = %v, want 0", got)
	}
	if got, want := planDuration(&armplanning.PlanMeta{Duration: 1234567 * time.Nanosecond}), time.Millisecond; got != want {
		t.Errorf("planDuration = %v, want %v", got, want)
	}
}

// TestPourConstraintDisablesCBiRRT pins pourConstraint below the 10mm/10°
// threshold at which armplanning lets cBiRTT plan between waypoints: its
// free-form detours are what swing a full cup off the glass mid-pour.
func TestPourConstraintDisablesCBiRRT(t *testing.T) {
	if tightest := min(pourConstraint.LineToleranceMm, pourConstraint.OrientationToleranceDegs); tightest >= 10 {
		t.Errorf("pourConstraint tightest tolerance = %v, want < 10 so cBiRTT stays disabled", tightest)
	}
	if pourConstraint.LineToleranceMm != 5 {
		t.Errorf("pourConstraint.LineToleranceMm = %v, want 5", pourConstraint.LineToleranceMm)
	}
}

// TestDoorSweepConstraintDisablesCBiRRT pins doorSweepConstraint below the
// 10mm/10° cBiRTT threshold: a free-form detour mid-sweep pulls the gripper off
// the arc the held handle can follow.
func TestDoorSweepConstraintDisablesCBiRRT(t *testing.T) {
	if tightest := min(doorSweepConstraint.LineToleranceMm, doorSweepConstraint.OrientationToleranceDegs); tightest >= 10 {
		t.Errorf("doorSweepConstraint tightest tolerance = %v, want < 10 so cBiRTT stays disabled", tightest)
	}
}
