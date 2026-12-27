package coffee

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/testutils/inject"
)

func TestClassifyGripper(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{}} // zero cfg → default thresholds 430/685
	cases := []struct {
		pos  float64
		want gripperState
	}{
		{pos: 0, want: gripperClosed},    // below band
		{pos: 510, want: gripperHolding}, // object in band
		{pos: 850, want: gripperOpen},    // above band
	}
	for _, tc := range cases {
		if got := s.classifyGripper(tc.pos); got != tc.want {
			t.Errorf("classifyGripper(%.0f) = %s, want %s", tc.pos, got, tc.want)
		}
	}
}

func TestGrabAndVerifyHolding(t *testing.T) {
	cases := []struct {
		name              string
		successiveReads   []float64
		badResp           bool
		doErr             error
		timeoutSec        float64
		wantErr           bool
		wantErrGripMissed bool
		wantOpenCalled    bool
	}{
		{name: "holding", successiveReads: []float64{520}},
		{name: "miss reopens", successiveReads: []float64{357, 850}, wantErr: true, wantErrGripMissed: true, wantOpenCalled: true},
		// Order 66936cfa: the jaws snagged at 755 with the cup still between them.
		{name: "snagged open reopens", successiveReads: []float64{755, 850}, wantErr: true, wantErrGripMissed: true, wantOpenCalled: true},
		{name: "reopen fails not miss", successiveReads: []float64{357}, timeoutSec: 0.001, wantErr: true, wantOpenCalled: true},
		{name: "read error not miss", doErr: errors.New("boom"), wantErr: true},
		{name: "malformed resp", badResp: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads, opened := 0, false
			g := inject.NewGripper("g")
			g.GrabFunc = func(context.Context, map[string]any) (bool, error) { return true, nil }
			g.OpenFunc = func(context.Context, map[string]any) error { opened = true; return nil }
			g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
				reads++
				if tc.doErr != nil {
					return nil, tc.doErr
				}
				if tc.badResp {
					return map[string]any{}, nil
				}
				return map[string]any{"pos": tc.successiveReads[min(reads-1, len(tc.successiveReads)-1)]}, nil
			}
			s := &beanjaminCoffee{
				cfg:     &Config{GripperOpenTimeoutSec: tc.timeoutSec},
				gripper: g,
				logger:  logging.NewTestLogger(t),
			}
			err := s.grabAndVerifyHolding(context.Background(), "cup")
			if (err != nil) != tc.wantErr {
				t.Fatalf("grabAndVerifyHolding err = %v, wantErr = %v", err, tc.wantErr)
			}
			if got := errors.Is(err, errGripMissed); got != tc.wantErrGripMissed {
				t.Errorf("errors.Is(err, errGripMissed) = %v, want %v (err=%v)", got, tc.wantErrGripMissed, err)
			}
			if err != nil && !strings.Contains(err.Error(), "grab the cup") {
				t.Errorf("grabAndVerifyHolding err = %v, want it to name the cup", err)
			}
			if opened != tc.wantOpenCalled {
				t.Errorf("Open called = %v, want %v", opened, tc.wantOpenCalled)
			}
		})
	}
}

func TestOpenAndVerifyOpen(t *testing.T) {
	stuck := errors.New("gripper did not move")
	cases := []struct {
		name                  string
		successiveReads       []float64
		doErr                 error
		timeoutSec            float64
		openErr               error
		setErr                error
		grabErr               error
		wantErr               bool
		wantErrGripperNotOpen bool
		wantReads             int
		wantSets              int
		wantGrabs             int
		wantOpens             int
	}{
		{name: "open on first read", successiveReads: []float64{850}, wantReads: 1, wantOpens: 1},
		{name: "opens slowly", successiveReads: []float64{357, 500, 850}, timeoutSec: 5, wantReads: 3, wantOpens: 1},
		// Orders 3cd8054b and 260531ab: the force-control open was accepted but the jaws stayed shut.
		{name: "stuck shut recovers in position mode", successiveReads: []float64{357, 850}, timeoutSec: 0.001, wantReads: 2, wantSets: 1, wantOpens: 1},
		// Order 028d7e42: the position-mode retry left the jaws shut too.
		{name: "stuck through position mode recovers after a grab", successiveReads: []float64{357, 357, 850}, timeoutSec: 0.001, wantReads: 3, wantSets: 1, wantGrabs: 1, wantOpens: 2},
		{name: "never opens", successiveReads: []float64{357}, timeoutSec: 0.001, wantErr: true, wantErrGripperNotOpen: true, wantReads: 3, wantSets: 1, wantGrabs: 1, wantOpens: 2},
		{name: "position-mode retry errors recovers after a grab", successiveReads: []float64{357, 850}, timeoutSec: 0.001, setErr: errors.New("bus"), wantReads: 2, wantSets: 1, wantGrabs: 1, wantOpens: 2},
		{name: "grab errors", successiveReads: []float64{357}, timeoutSec: 0.001, grabErr: errors.New("bus"), wantErr: true, wantErrGripperNotOpen: true, wantReads: 2, wantSets: 1, wantGrabs: 1, wantOpens: 1},
		// Order 44f8c46e: a driver that detects the ignored open fails the Open itself.
		{name: "open errors recovers in position mode", openErr: stuck, successiveReads: []float64{850}, wantReads: 1, wantSets: 1, wantOpens: 1},
		{name: "open errors never opens", openErr: stuck, successiveReads: []float64{357}, timeoutSec: 0.001, wantErr: true, wantErrGripperNotOpen: true, wantReads: 1, wantSets: 1, wantGrabs: 1, wantOpens: 2},
		{name: "read error not stuck", doErr: errors.New("boom"), wantErr: true, wantErrGripperNotOpen: false, wantReads: 1, wantOpens: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opens, grabs, reads, sets := 0, 0, 0, 0
			g := inject.NewGripper("g")
			g.OpenFunc = func(context.Context, map[string]any) error { opens++; return tc.openErr }
			g.GrabFunc = func(context.Context, map[string]any) (bool, error) { grabs++; return false, tc.grabErr }
			g.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
				if _, ok := cmd["set"]; ok {
					sets++
					return map[string]any{}, tc.setErr
				}
				reads++
				if tc.doErr != nil {
					return nil, tc.doErr
				}
				return map[string]any{"pos": tc.successiveReads[min(reads-1, len(tc.successiveReads)-1)]}, nil
			}
			s := &beanjaminCoffee{
				cfg:     &Config{GripperOpenTimeoutSec: tc.timeoutSec},
				gripper: g,
				logger:  logging.NewTestLogger(t),
			}
			err := s.openAndVerifyOpen(context.Background(), "let go of the cup")
			if (err != nil) != tc.wantErr {
				t.Fatalf("openAndVerifyOpen err = %v, wantErr = %v", err, tc.wantErr)
			}
			if got := errors.Is(err, errGripperNotOpen); got != tc.wantErrGripperNotOpen {
				t.Errorf("errors.Is(err, errGripperNotOpen) = %v, want %v (err=%v)", got, tc.wantErrGripperNotOpen, err)
			}
			if err != nil && !strings.Contains(err.Error(), "let go of the cup") {
				t.Errorf("openAndVerifyOpen err = %v, want it to say what the open was for", err)
			}
			if opens != tc.wantOpens {
				t.Errorf("Open called %d times, want %d", opens, tc.wantOpens)
			}
			if grabs != tc.wantGrabs {
				t.Errorf("Grab called %d times, want %d", grabs, tc.wantGrabs)
			}
			if sets != tc.wantSets {
				t.Errorf("position-mode set called %d times, want %d", sets, tc.wantSets)
			}
			if reads != tc.wantReads {
				t.Errorf("position reads = %d, want %d", reads, tc.wantReads)
			}
		})
	}
}

func TestOpenAndVerifyOpenHonorsCancel(t *testing.T) {
	g := inject.NewGripper("g")
	g.OpenFunc = func(context.Context, map[string]any) error { return nil }
	g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"pos": 357.0}, nil // never opens
	}
	s := &beanjaminCoffee{
		cfg:     &Config{GripperOpenTimeoutSec: 60},
		gripper: g,
		logger:  logging.NewTestLogger(t),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.openAndVerifyOpen(ctx, "let go of the cup"); !errors.Is(err, context.Canceled) {
		t.Errorf("openAndVerifyOpen err = %v, want context.Canceled", err)
	}
}

func TestNormalizeGripperAtStart(t *testing.T) {
	cases := []struct {
		name            string
		successiveReads []float64
		wantErr         bool
		wantGrab        bool
	}{
		{name: "already closed", successiveReads: []float64{357}, wantGrab: false},
		{name: "open self-heals", successiveReads: []float64{850, 357}, wantGrab: true},
		{name: "jammed", successiveReads: []float64{850, 520}, wantErr: true, wantGrab: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := inject.NewGripper("g")
			var grabbed bool
			g.GrabFunc = func(context.Context, map[string]any) (bool, error) {
				grabbed = true
				return true, nil
			}
			i := 0
			g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
				pos := tc.successiveReads[i]
				if i < len(tc.successiveReads)-1 {
					i++
				}
				return map[string]any{"pos": pos}, nil
			}
			s := &beanjaminCoffee{cfg: &Config{}, gripper: g, logger: logging.NewTestLogger(t)}
			err := s.normalizeGripperAtStart(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("normalizeGripperAtStart err = %v, wantErr = %v", err, tc.wantErr)
			}
			if grabbed != tc.wantGrab {
				t.Errorf("Grab called = %v, want %v", grabbed, tc.wantGrab)
			}
		})
	}
}
