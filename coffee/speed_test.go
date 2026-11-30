package coffee

import "testing"

func TestBuildMoveOptions(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	if got := buildMoveOptions(nil); got != nil {
		t.Errorf("buildMoveOptions(nil) = %+v, want the arm default", got)
	}
	slow := buildMoveOptions(s.slowMoveOptions())
	if slow == nil || slow.MaxVelRads <= 0 || slow.MaxAccRads <= 0 {
		t.Errorf("slow tier = %+v, want velocity and acceleration caps", slow)
	}
}

func TestPickupRetreatSpeed(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	if got := s.cupPickupTarget().retreatSpeed; got != speedArmDefault {
		t.Errorf("cup retreat speed = %v, want the arm default", got)
	}
	if got := s.glassPickupTarget().retreatSpeed; got != speedSlow {
		t.Errorf("glass retreat speed = %v, want the slow tier", got)
	}
}

func TestContactStepsAreSlow(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	for label, seq := range map[string][]Step{
		"grind": s.grindSteps(grinderPoses("regular"), grinderButtonCollisions("regular")),
		"purge": s.purgeSteps(),
	} {
		for _, st := range seq {
			if st.LinearConstraint != nil && st.Speed == speedArmDefault {
				t.Errorf("%s: constrained step %q has no explicit speed", label, st.PoseName)
			}
		}
	}
}

func TestSpillagePreventionMoveOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		want StepMoveOptions
	}{
		{"defaults", Config{}, StepMoveOptions{
			MaxVelDegsPerSec: defaultSlowMovementVelDegsPerSec, MaxAccDegsPerSec2: defaultSlowMovementAccDegsPerSec2}},
		{"follows slow tier", Config{SlowMovementVelDegsPerSec: 60, SlowMovementAccDegsPerSec2: 150},
			StepMoveOptions{MaxVelDegsPerSec: 60, MaxAccDegsPerSec2: 150}},
		{"configured", Config{SlowMovementVelDegsPerSec: 60, SlowMovementAccDegsPerSec2: 150,
			SpillagePreventionVelDegsPerSec: 40, SpillagePreventionAccDegsPerSec2: 25},
			StepMoveOptions{MaxVelDegsPerSec: 40, MaxAccDegsPerSec2: 25}},
		{"velocity only", Config{SlowMovementVelDegsPerSec: 60, SlowMovementAccDegsPerSec2: 150,
			SpillagePreventionVelDegsPerSec: 40},
			StepMoveOptions{MaxVelDegsPerSec: 40, MaxAccDegsPerSec2: 150}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			s, _ := newTestCoffee(t, &cfg)
			if got := *s.spillagePreventionMoveOptions(); got != tc.want {
				t.Errorf("spillagePreventionMoveOptions() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestGrindStepsSpeeds(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	steps := s.grindSteps(grinderPoses("regular"), grinderButtonCollisions("regular"))
	want := []moveSpeed{speedArmDefault, speedSlow, speedSlow, speedSpillagePrevention, speedSpillagePrevention}
	if len(steps) != len(want) {
		t.Fatalf("grindSteps has %d steps, want %d", len(steps), len(want))
	}
	for i, st := range steps {
		if st.Speed != want[i] {
			t.Errorf("step %d (%q) speed = %v, want %v", i, st.PoseName, st.Speed, want[i])
		}
	}
}

func TestMoveOptionsResolvesEachTier(t *testing.T) {
	s, _ := newTestCoffee(t, &Config{SlowMovementAccDegsPerSec2: 150, SpillagePreventionAccDegsPerSec2: 25})
	if got := s.moveOptions(speedArmDefault); got != nil {
		t.Errorf("arm default = %+v, want nil", got)
	}
	for _, tc := range []struct {
		speed moveSpeed
		want  *StepMoveOptions
	}{
		{speedSlow, s.slowMoveOptions()},
		{speedSpillagePrevention, s.spillagePreventionMoveOptions()},
		{speedPour, s.pourMoveOptions()},
	} {
		if got := s.moveOptions(tc.speed); got == nil || *got != *tc.want {
			t.Errorf("moveOptions(%v) = %+v, want %+v", tc.speed, got, *tc.want)
		}
	}
}
