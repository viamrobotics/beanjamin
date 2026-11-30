package coffee

import (
	"testing"
	"time"

	"go.viam.com/rdk/testutils/inject"
)

func TestPurgeStepsCollisionScope(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{
		HasSeparateBrewButtons: true,
		KeepAlive:              &KeepAlive{AutoStart: "07:45", End: "17:00", Timezone: "UTC"},
	}}
	steps := s.purgeSteps()

	if len(steps) != 4 {
		t.Fatalf("purgeSteps returned %d steps, want 4 (approach, press, retreat, home)", len(steps))
	}

	tests := []struct {
		name          string
		step          Step
		wantPose      string
		wantLinear    bool
		wantCollision bool
	}{
		{"approach", steps[0], filterPosePurgeApproach, false, false},
		{"press", steps[1], filterPosePurgePress, true, true},
		{"retreat", steps[2], filterPosePurgeApproach, true, true},
		{"home", steps[3], filterPoseHome, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.step.PoseName != tt.wantPose {
				t.Errorf("PoseName = %q, want %q", tt.step.PoseName, tt.wantPose)
			}
			if gotLinear := tt.step.LinearConstraint != nil; gotLinear != tt.wantLinear {
				t.Errorf("has LinearConstraint = %v, want %v", gotLinear, tt.wantLinear)
			}
			gotCollision := len(tt.step.AllowedCollisions) > 0
			if gotCollision != tt.wantCollision {
				t.Errorf("has AllowedCollisions = %v, want %v — a free-planned move must not "+
					"allow coffee-machine-buffer-front, the allowance covers the whole trajectory",
					gotCollision, tt.wantCollision)
			}
		})
	}

	if steps[1].Pause != s.cfg.KeepAlive.hold() {
		t.Errorf("press Pause = %v, want the configured hold %v", steps[1].Pause, s.cfg.KeepAlive.hold())
	}
	if steps[0].Pause != 0 || steps[2].Pause != 0 || steps[3].Pause != 0 {
		t.Errorf("approach/retreat/home Pause = %v/%v/%v, want 0",
			steps[0].Pause, steps[2].Pause, steps[3].Pause)
	}
}

func TestPurgeStepsWithoutKeepAliveConfigured(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{HasSeparateBrewButtons: true}}

	steps := s.purgeSteps()
	if len(steps) != 4 {
		t.Fatalf("purgeSteps returned %d steps, want 4", len(steps))
	}
	want := time.Duration(defaultKeepAliveHoldSec * float64(time.Second))
	if steps[1].Pause != want {
		t.Errorf("press Pause = %v, want the default hold %v", steps[1].Pause, want)
	}
}

func TestKeepAlivePurgeActionRegistration(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantHas bool
	}{
		{"button machine, keepalive off", &Config{HasSeparateBrewButtons: true}, true},
		{"button machine, keepalive on", &Config{HasSeparateBrewButtons: true, KeepAlive: validKeepAlive()}, true},
		{"toggle machine", &Config{HasSeparateBrewButtons: false}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &beanjaminCoffee{cfg: tt.cfg}
			if _, gotHas := s.actionFuncs()["keepalive_purge"]; gotHas != tt.wantHas {
				t.Errorf("keepalive_purge registered = %v, want %v", gotHas, tt.wantHas)
			}
		})
	}
}

func TestPurgeStepsUseFilterSwitch(t *testing.T) {
	filterSw := &inject.Switch{}
	clawsSw := &inject.Switch{}
	s := &beanjaminCoffee{
		cfg: &Config{
			HasSeparateBrewButtons: true,
			KeepAlive:              &KeepAlive{AutoStart: "07:45", End: "17:00", Timezone: "UTC"},
		},
		filterSw: filterSw,
		clawsSw:  clawsSw,
	}
	for i, step := range s.purgeSteps() {
		if step.PoseSwitch != filterSw {
			t.Errorf("step %d (%s) reads from the wrong switch, want the filter switch", i, step.PoseName)
		}
	}
}
