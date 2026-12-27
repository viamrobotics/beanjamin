package coffee

import (
	"beanjamin/coffee/order"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.viam.com/rdk/testutils/inject"
)

func freshLease(s *beanjaminCoffee) {
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.lease.holder = ""
	s.lease.paused = false
}

func mustClaim(t *testing.T, s *beanjaminCoffee, who string) {
	t.Helper()
	if s.lease.cancelCtx == nil {
		s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	}
	if _, err := s.lease.claimManual(who); err != nil {
		t.Fatalf("claim(%q): %v", who, err)
	}
}

func TestClaimRefusesWhileHeld(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)

	if _, err := s.lease.claimManual("keepalive purge"); err != nil {
		t.Fatalf("first claim should take the free arm: %v", err)
	}
	_, err := s.lease.claimManual("reset_world")
	if !errors.Is(err, errArmBusy) {
		t.Fatalf("second claim err = %v, want errArmBusy", err)
	}
	if !strings.Contains(err.Error(), "keepalive purge") {
		t.Errorf("err = %q, want it to name the holder", err)
	}
	s.lease.release()
	if _, err := s.lease.claimManual("reset_world"); err != nil {
		t.Fatalf("claim should succeed again once the arm is released: %v", err)
	}
}

func TestStatusNamesTheArmHolder(t *testing.T) {
	s := newStatusService(t, &Config{})
	mustClaim(t, s, "execute_action open_door")
	resp, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if resp["arm_holder"] != "execute_action open_door" || resp["is_busy"] != true {
		t.Errorf("arm_holder = %v, is_busy = %v; want the holder's name and true", resp["arm_holder"], resp["is_busy"])
	}

	s.lease.release()
	resp, err = s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if resp["arm_holder"] != "" || resp["is_busy"] != false {
		t.Errorf("arm_holder = %v, is_busy = %v; want empty and false", resp["arm_holder"], resp["is_busy"])
	}
}

func TestClaimHandsBackTheContextACancelFires(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)

	ctx, err := s.lease.claimManual("execute_action open_door")
	if err != nil {
		t.Fatalf("claim should take the free arm: %v", err)
	}
	if !s.signalCancel() {
		t.Fatal("signalCancel should report the running sequence")
	}
	if ctx.Err() == nil {
		t.Fatal("the claimed context must be cancelled")
	}

	s.lease.release()
	next, err := s.lease.claimManual("reset_world")
	if err != nil {
		t.Fatalf("claim after the cancel should take the free arm: %v", err)
	}
	if next.Err() != nil {
		t.Error("the next claim must get the fresh, live context")
	}
}

func TestClaimWaitsForTheCancelLock(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	want := s.lease.cancelCtx

	s.lease.mu.Lock()
	got := make(chan context.Context, 1)
	go func() {
		ctx, _ := s.lease.claimManual("reset_world")
		got <- ctx
	}()

	time.Sleep(50 * time.Millisecond)
	tookArm := s.lease.holder != ""
	s.lease.mu.Unlock()
	if tookArm {
		t.Fatal("claim took the arm without holding mu — a cancel could land before it hands back cancelCtx")
	}

	select {
	case ctx := <-got:
		if ctx != want {
			t.Error("claim should hand back the cancelCtx current at the moment it took the arm")
		}
	case <-time.After(time.Second):
		t.Fatal("claim never finished after the lock was released")
	}
}

func TestSignalCancelPausesWhenIdle(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	before := s.lease.cancelCtx

	if s.signalCancel() {
		t.Error("signalCancel on an idle arm should report that nothing was running")
	}
	if !s.lease.isPaused() {
		t.Fatal("signalCancel on an idle arm must still pause the queue")
	}
	if s.lease.cancelCtx != before || before.Err() != nil {
		t.Error("with nothing running there is no context to cancel or replace")
	}
}

func TestPauseBlocksOnlyAutomatedClaims(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	s.lease.pause()

	if _, err := s.lease.claimAutomated("order queue"); !errors.Is(err, errQueuePaused) {
		t.Fatalf("automated claim while paused: err = %v, want errQueuePaused", err)
	}
	if s.lease.busy() {
		t.Fatal("a refused claim must not take the arm")
	}
	claimCtx, err := s.lease.claimManual("reset_world")
	if err != nil {
		t.Fatalf("manual claim while paused: %v, want it allowed", err)
	}
	if _, err := s.lease.claimAutomated("keepalive purge"); !errors.Is(err, errArmBusy) {
		t.Errorf("automated claim while held: err = %v, want errArmBusy", err)
	}

	if wasPaused, err := s.lease.releaseAndUnpause(claimCtx); err != nil || !wasPaused {
		t.Fatalf("releaseAndUnpause = %v, %v, want it to report the pause it lifted", wasPaused, err)
	}
	if _, err := s.lease.claimAutomated("order queue"); err != nil {
		t.Fatalf("automated claim after proceed: %v", err)
	}
	s.lease.release()
}

func TestRunPurgeYieldsToAPause(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	s.lease.pause()

	if err := s.runPurge(context.Background()); !errors.Is(err, errQueuePaused) {
		t.Fatalf("runPurge while paused: err = %v, want errQueuePaused", err)
	}
	if s.lease.busy() {
		t.Error("a refused purge must not hold the arm")
	}
}

func TestGripperActionsClaimTheArm(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	g := inject.NewGripper("g")
	opened := false
	g.OpenFunc = func(context.Context, map[string]any) error { opened = true; return nil }
	s.gripper = g

	mustClaim(t, s, "order queue")
	if _, err := s.handleOpenGripper(context.Background()); !errors.Is(err, errArmBusy) {
		t.Errorf("open_gripper while held: err = %v, want errArmBusy", err)
	}
	if opened {
		t.Error("open_gripper must not move the gripper while another sequence holds the arm")
	}
	s.lease.release()

	if _, err := s.handleOpenGripper(context.Background()); err != nil {
		t.Fatalf("open_gripper on a free arm: %v", err)
	}
	if !opened || s.lease.busy() {
		t.Errorf("open_gripper should run and hand the arm back: opened=%v busy=%v", opened, s.lease.busy())
	}
}

func TestShutdownRefusesLaterClaims(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	freshLease(s)
	ctx, err := s.lease.claimManual("execute_action open_door")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	s.lease.shutdown()
	if ctx.Err() == nil {
		t.Error("shutdown must cancel the holder's context")
	}
	s.lease.release()

	if _, err := s.lease.claimManual("reset_world"); !errors.Is(err, errServiceClosed) {
		t.Errorf("manual claim after shutdown: err = %v, want errServiceClosed", err)
	}
	if _, err := s.lease.claimAutomated("order queue"); !errors.Is(err, errServiceClosed) {
		t.Errorf("automated claim after shutdown: err = %v, want errServiceClosed", err)
	}
}

func TestPanickingOrderPausesQueue(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	freshLease(s)
	g := inject.NewGripper("g")
	g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
		panic("gripper driver blew up")
	}
	s.gripper = g

	cancelCtx, err := s.lease.claimAutomated("order queue")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	s.safeExecuteOrder(cancelCtx, order.NewOrder("espresso", "Alice", "", ""))
	s.lease.release()

	if !s.lease.isPaused() {
		t.Error("a panicking order must pause the queue")
	}
}
