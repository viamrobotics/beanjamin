package coffee

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/testutils/inject"

	"beanjamin/coffee/order"
)

func restarted(t *testing.T) *beanjaminCoffee {
	t.Helper()
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.paused, s.lease.pauseFile = loadPause(logging.NewTestLogger(t))
	return s
}

func TestPauseSurvivesRestartUntilResumed(t *testing.T) {
	ctx := context.Background()
	pauses := map[string]func(*testing.T, *beanjaminCoffee){
		"idle cancel": func(t *testing.T, s *beanjaminCoffee) {
			if _, err := s.cancel(ctx); err != nil {
				t.Fatalf("cancel: %v", err)
			}
		},
		"order fault": func(t *testing.T, s *beanjaminCoffee) {
			s.gripper = faultingGripper()
			if err := s.prepareDrink(ctx, s.lease.cancelCtx, order.NewOrder("espresso", "Alice", "", "")); err == nil {
				t.Fatal("prepareDrink should fail on the unreadable gripper")
			}
		},
		"reset_world that failed": func(t *testing.T, s *beanjaminCoffee) {
			fsSvc := inject.NewFrameSystemService("fs")
			fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
				return nil, errors.New("boom")
			}
			s.fsSvc = fsSvc
			if _, err := s.resetWorld(ctx); err == nil {
				t.Fatal("reset_world should fail when the frame system can't be rebuilt")
			}
		},
	}
	resumes := map[string]func(*beanjaminCoffee) (map[string]any, error){
		"proceed":     func(s *beanjaminCoffee) (map[string]any, error) { return s.proceedQueue(ctx) },
		"reset_world": func(s *beanjaminCoffee) (map[string]any, error) { return s.resetWorld(ctx) },
	}
	for pauseName, pause := range pauses {
		for resumeName, resume := range resumes {
			t.Run(pauseName+", then "+resumeName, func(t *testing.T) {
				t.Setenv("VIAM_MODULE_DATA", t.TempDir())
				first := restarted(t)
				if first.lease.isPaused() {
					t.Fatal("a machine that was never paused must start running")
				}
				pause(t, first)

				restarted(t)
				again := restarted(t)
				if _, err := again.claimArm("order queue", true); !errors.Is(err, errQueuePaused) {
					t.Fatalf("queue claim after two restarts: err = %v, want errQueuePaused", err)
				}
				st, err := again.Status(ctx)
				if err != nil {
					t.Fatalf("Status: %v", err)
				}
				if st["is_paused"] != true {
					t.Errorf("is_paused = %v, want true", st["is_paused"])
				}

				if _, err := resume(again); err != nil {
					t.Fatalf("%s: %v", resumeName, err)
				}
				if restarted(t).lease.isPaused() {
					t.Errorf("%s must clear the saved pause too", resumeName)
				}
			})
		}
	}
}

func TestUnknownPauseStartsPaused(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"VIAM_MODULE_DATA unset": "",
		"directory missing":      filepath.Join(t.TempDir(), "missing"),
		"not a directory":        notADir,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("VIAM_MODULE_DATA", dir)
			s := restarted(t)
			if !s.lease.isPaused() {
				t.Fatal("the queue must start paused when the saved state can't be read")
			}
			if resp, err := s.proceedQueue(context.Background()); err != nil || resp["resumed"] != true {
				t.Errorf("proceed = %v, %v, want it to resume the queue", resp, err)
			}
		})
	}
}

func TestCancelReportsAnUnsavedPause(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.lease.pauseFile = filepath.Join(t.TempDir(), "missing", queuePausedFile)

	if _, err := s.cancel(context.Background()); err == nil {
		t.Error("cancel must report that the pause could not be saved")
	}
	if !s.lease.isPaused() {
		t.Error("the queue must be paused even though the pause could not be saved")
	}
}

func TestCancelDuringResumeKeepsThePause(t *testing.T) {
	ctx := context.Background()
	for name, resume := range map[string]func(*beanjaminCoffee) (map[string]any, error){
		"proceed":     func(s *beanjaminCoffee) (map[string]any, error) { return s.proceedQueue(ctx) },
		"reset_world": func(s *beanjaminCoffee) (map[string]any, error) { return s.resetWorld(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("VIAM_MODULE_DATA", t.TempDir())
			s := restarted(t)
			s.pauseQueue(s.logger)
			fsSvc := inject.NewFrameSystemService("fs")
			fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
				s.signalCancel()
				return &framesystem.Config{}, nil
			}
			s.fsSvc = fsSvc

			if _, err := resume(s); !errors.Is(err, errCancelled) {
				t.Errorf("err = %v, want errCancelled", err)
			}
			if s.lease.busy() {
				t.Error("the arm must be handed back")
			}
			if !s.lease.isPaused() || !restarted(t).lease.isPaused() {
				t.Error("a cancel sent while the queue was being resumed must keep it paused")
			}
		})
	}
}

func TestRestartMidOrderStartsPaused(t *testing.T) {
	o := order.NewOrder("espresso", "Alice", "", "")
	for name, stop := range map[string]func(*beanjaminCoffee){
		"crash": func(*beanjaminCoffee) {},
		"shutdown": func(s *beanjaminCoffee) {
			s.lease.shutdown()
			s.endOrder(s.logger)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("VIAM_MODULE_DATA", t.TempDir())
			first := restarted(t)
			first.beginOrder(first.logger, o)
			if first.lease.isPaused() {
				t.Fatal("the queue must not read as paused while an order runs")
			}
			stop(first)

			again := restarted(t)
			if !again.lease.isPaused() {
				t.Fatal("a service that stopped mid-order must start paused")
			}
			if _, err := again.proceedQueue(context.Background()); err != nil {
				t.Fatalf("proceed: %v", err)
			}
			if restarted(t).lease.isPaused() {
				t.Error("proceed must clear the interrupted order too")
			}
		})
	}
}

func TestRestartAfterAnOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		during func(*beanjaminCoffee)
		paused bool
	}{
		"finished":  {during: func(*beanjaminCoffee) {}},
		"faulted":   {during: func(s *beanjaminCoffee) { s.pauseOnFault(s.logger, errors.New("boom")) }, paused: true},
		"cancelled": {during: func(s *beanjaminCoffee) { s.signalCancel() }, paused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("VIAM_MODULE_DATA", t.TempDir())
			s := restarted(t)
			s.beginOrder(s.logger, order.NewOrder("espresso", "Alice", "", ""))
			tc.during(s)
			s.endOrder(s.logger)
			if got := restarted(t).lease.isPaused(); got != tc.paused {
				t.Errorf("paused after a restart = %v, want %v", got, tc.paused)
			}
		})
	}
}
