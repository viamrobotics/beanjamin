package coffee

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"beanjamin/coffee/order"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
)

// TestCancelStopsAndNothingElse pins the contract that cancel is a stop, not a
// recovery: it halts the arm, pauses the queue and announces, while leaving the
// portafilter state flags and the scene exactly as the
// interruption found them, so they keep describing the real world until the
// operator has put it right and proceeds.
func TestCancelStopsAndNothingElse(t *testing.T) {
	s, speech := newTestCoffee(t, nil)

	var stops atomic.Int32
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		stops.Add(1)
		return nil
	}
	s.arm = a

	// Stand in for an in-flight order: the portafilter is locked in the machine
	// with grounds in it, and a sequence is running.
	s.portafilterInMachine.Store(true)
	s.portafilterHasGrounds.Store(true)
	s.setStep(stepBrewing)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "test sequence")

	// Play the sequence goroutine: unwind once the shared context is cancelled.
	// Capture it first, since signalCancel swaps in a fresh one.
	seqCtx := s.lease.cancelCtx
	go func() {
		<-seqCtx.Done()
		s.lease.release()
	}()

	resp, err := s.cancel(context.Background())
	if err != nil {
		t.Fatalf("cancel error: %v", err)
	}

	if resp["cancelled"] != true || resp["queue"] != "paused" {
		t.Errorf("resp = %v, want cancelled=true queue=paused", resp)
	}
	if got := stops.Load(); got != 1 {
		t.Errorf("arm.Stop called %d times, want 1", got)
	}
	if !s.lease.isPaused() {
		t.Error("queue should be paused after cancel")
	}
	if !s.portafilterInMachine.Load() || !s.portafilterHasGrounds.Load() {
		t.Error("cancel must not clear the portafilter state flags — a later fault log reads them")
	}
	if said := speech.calls(); len(said) != 1 || said[0] != cancelAnnouncement {
		t.Errorf("speech = %v, want one cancelAnnouncement", said)
	}
	if step, _ := s.currentStep.Load().(string); step != "" {
		t.Errorf("current_step = %q, want cleared", step)
	}
}

// TestCloseStopsTheArmAndWaitsForTheHolder: a rebuild constructs the
// replacement only after Close returns, so Close must halt the trajectory and
// wait for the old order to let go of the arm, or the two instances could race
// for it.
func TestCloseStopsTheArmAndWaitsForTheHolder(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.queueStop = make(chan struct{})
	s.iceBoard = nil // Close's ice-pin path is TestCloseDrivesThePinLow's

	var stops atomic.Int32
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		stops.Add(1)
		return nil
	}
	s.arm = a

	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "order queue")
	seqCtx := s.lease.cancelCtx
	var released atomic.Bool
	go func() {
		<-seqCtx.Done()
		time.Sleep(20 * time.Millisecond)
		released.Store(true)
		s.lease.release()
	}()

	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := stops.Load(); got != 1 {
		t.Errorf("arm.Stop called %d times, want 1", got)
	}
	if !released.Load() {
		t.Error("Close returned before the holder released the arm")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Errorf("second Close: %v, want a no-op", err)
	}
}

// TestCloseIdleLeavesTheArmAlone: with nothing running there is no trajectory
// to halt and nothing to wait for.
func TestCloseIdleLeavesTheArmAlone(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.queueStop = make(chan struct{})
	s.iceBoard = nil
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		t.Error("Close must not stop the arm when nothing holds it")
		return nil
	}
	s.arm = a
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestCancelIdlePausesSilently covers cancel with nothing running: there is
// nothing to stop and nothing to say, and the arm is never touched, but the
// queue still pauses — an idle cancel is a pause button.
func TestCancelIdlePausesSilently(t *testing.T) {
	s, speech := newTestCoffee(t, nil)

	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		t.Error("cancel must not stop the arm when nothing is running")
		return nil
	}
	s.arm = a
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	resp, err := s.cancel(context.Background())
	if err != nil {
		t.Fatalf("cancel error: %v", err)
	}
	if resp["cancelled"] != false || resp["queue"] != "paused" {
		t.Errorf("resp = %v, want cancelled=false queue=paused", resp)
	}
	if !s.lease.isPaused() {
		t.Error("an idle cancel must pause the queue")
	}
	if said := speech.calls(); len(said) != 0 {
		t.Errorf("speech = %v, want silence", said)
	}
}

// coffeeWithDirtyWorld returns a service whose scene carries the
// mid-cycle mutations an interrupted order leaves behind (a held item, a locked
// filter frame, a staged glass), with the queue running. The frame system it
// returns is the dirty one, so a caller can tell a rebuild from a no-op, and
// the counter reports how many times the injected framesystem service was asked
// for a config. cfgErr, when set, makes every rebuild fail.
func coffeeWithDirtyWorld(t *testing.T, cfgErr error) (*beanjaminCoffee, *referenceframe.FrameSystem, *int) {
	t.Helper()
	s, _ := newTestCoffee(t, nil)

	rebuilds := 0
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		rebuilds++
		if cfgErr != nil {
			return nil, cfgErr
		}
		return &framesystem.Config{}, nil
	}
	s.fsSvc = fsSvc

	dirty := referenceframe.NewEmptyFrameSystem("dirty")
	s.scene().fs = dirty
	s.scene().heldItemAttached = true
	s.scene().filterFrameLocked = true
	s.scene().stagedGlassPlaced = true

	return s, dirty, &rebuilds
}

// pausedCoffeeWithDirtyWorld is coffeeWithDirtyWorld parked where a cancelled
// order leaves it, with the queue paused as well.
func pausedCoffeeWithDirtyWorld(t *testing.T, cfgErr error) (*beanjaminCoffee, *referenceframe.FrameSystem, *int) {
	t.Helper()
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, cfgErr)
	s.lease.pause()
	return s, dirty, rebuilds
}

// TestProceedRebuildsFrameSystemWhenPaused pins the reset half of proceed:
// resuming from a cancel-induced pause rebuilds the scene from
// the service, so the next order plans against the configured world instead of
// the mutations the cancelled order left behind.
func TestProceedRebuildsFrameSystemWhenPaused(t *testing.T) {
	s, dirty, rebuilds := pausedCoffeeWithDirtyWorld(t, nil)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["status"] != "resumed" || resp["frame_system_reset"] != true {
		t.Errorf("resp = %v, want status=resumed frame_system_reset=true", resp)
	}
	if *rebuilds != 1 {
		t.Errorf("frame system rebuilt %d times, want 1", *rebuilds)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.scene().heldItemAttached || s.scene().filterFrameLocked || s.scene().stagedGlassPlaced {
		t.Errorf("rebuild must clear the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
	if s.lease.busy() {
		t.Error("proceed must hand the arm back after rebuilding")
	}
	if s.lease.isPaused() {
		t.Error("proceed should have lifted the pause")
	}
}

// TestProceedRebuildsFrameSystemWhenNotPaused is the order-failed-on-its-own
// case: nothing cancelled, so the queue never paused, but the failed order still
// left its mutations in the scene and refreshFrameSystemIfClean won't clear them
// for the next order. proceed has to rebuild anyway.
func TestProceedRebuildsFrameSystemWhenNotPaused(t *testing.T) {
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, nil)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["frame_system_reset"] != true {
		t.Errorf("frame_system_reset = %v, want true even when the queue is not paused", resp["frame_system_reset"])
	}
	if resp["resumed"] != false {
		t.Errorf("resumed = %v, want false — there was no pause to release", resp["resumed"])
	}
	if *rebuilds != 1 {
		t.Errorf("frame system rebuilt %d times, want 1", *rebuilds)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.scene().heldItemAttached || s.scene().filterFrameLocked || s.scene().stagedGlassPlaced {
		t.Errorf("rebuild must clear the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
}

// TestProceedTwiceResumesOnce: the first proceed claims the pause, the second
// finds none left. Only one of them may report resumed, or an operator
// double-clicking would release a pause that a cancel between the two clicks
// had just taken.
func TestProceedTwiceResumesOnce(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, nil)
	ctx := context.Background()

	first, err := s.proceedQueue(ctx)
	if err != nil {
		t.Fatalf("first proceed: unexpected error %v", err)
	}
	if first["resumed"] != true {
		t.Errorf("first proceed resumed = %v, want true", first["resumed"])
	}
	second, err := s.proceedQueue(ctx)
	if err != nil {
		t.Fatalf("second proceed: unexpected error %v", err)
	}
	if second["resumed"] != false {
		t.Errorf("second proceed resumed = %v, want false — the first one took the pause", second["resumed"])
	}
}

// TestProceedClearsThePauseItself guards against a queue that silently stops
// making drinks. proceed must clear the pause itself rather than leave it to the
// queue goroutine; otherwise proceed reports success while the pause stays set:
// Status keeps claiming the queue is paused and the keepalive loop keeps
// declining to purge.
func TestProceedClearsThePauseItself(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, nil)

	if _, err := s.proceedQueue(context.Background()); err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if s.lease.isPaused() {
		t.Error("proceed must clear the paused flag, not leave it for the queue goroutine")
	}
}

// TestCancelledManualActionPauseIsReleasable covers the pause nobody is waiting
// on: cancelling an execute_action or a keepalive purge pauses the queue while
// processQueue sits idle between orders, so no consumer is waiting on it.
// proceed still has to be able to release it.
func TestCancelledManualActionPauseIsReleasable(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	// A manual action holds the arm; the operator cancels it, then it unwinds.
	mustClaim(t, s, "test sequence")
	if !s.signalCancel() {
		t.Fatal("signalCancel should report the running sequence")
	}
	s.lease.release()

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["resumed"] != true {
		t.Errorf("resumed = %v, want true — the cancel did pause the queue", resp["resumed"])
	}
	if s.lease.isPaused() {
		t.Error("the queue must not stay paused after proceed released it")
	}
}

// coffeeWithFridge is coffeeWithDirtyWorld on a machine that has a fridge, so a
// rebuild has a real door frame to land at its authored shut transform — the
// only way to tell a cleared angle from one the rebuild put straight back.
// Returns the authored shut pose of the door origin frame to compare against.
func coffeeWithFridge(t *testing.T) (*beanjaminCoffee, spatialmath.Pose) {
	t.Helper()
	s, _, _ := coffeeWithDirtyWorld(t, nil)

	doorLink := referenceframe.NewLinkInFrame(referenceframe.World,
		spatialmath.NewPoseFromPoint(r3.Vector{X: 500}), frameFridgeDoor, nil)
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		return &framesystem.Config{Parts: []*referenceframe.FrameSystemPart{{FrameConfig: doorLink}}}, nil
	}
	s.fsSvc = fsSvc

	shut, err := framesystem.NewFromService(context.Background(), fsSvc, nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := doorBasePose(shut)
	if err != nil {
		t.Fatal(err)
	}
	return s, base
}

// doorOriginPose reads the door origin frame's current transform out of the
// service's scene.
func doorOriginPose(t *testing.T, s *beanjaminCoffee) spatialmath.Pose {
	t.Helper()
	pose, err := doorBasePose(s.scene().fs)
	if err != nil {
		t.Fatal(err)
	}
	return pose
}

// TestProceedClearsTheFridgeDoorAngle: proceed is the operator saying the
// machine has been put right, fridge included, so the recorded swing goes with
// every other mid-cycle mutation and the rebuilt world has a shut door. The
// rebuild is made with the door shut rather than with the recorded swing
// re-applied.
func TestProceedClearsTheFridgeDoorAngle(t *testing.T) {
	s, shut := coffeeWithFridge(t)
	s.scene().doorOpenDegs = 90

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if got, _ := resp["fridge_door_cleared_degs"].(float64); got != 90 {
		t.Errorf("fridge_door_cleared_degs = %v, want 90", resp["fridge_door_cleared_degs"])
	}
	if s.scene().doorOpenDegs != 0 {
		t.Errorf("doorOpenDegs = %v, want 0 — proceed asserts the door is shut", s.scene().doorOpenDegs)
	}
	if got := doorOriginPose(t, s); !spatialmath.PoseAlmostEqual(got, shut) {
		t.Errorf("rebuilt door origin at %v, want the authored shut transform %v", got, shut)
	}
}

// TestProceedRebuildFailureKeepsTheFridgeDoorAngle: a proceed that cannot
// rebuild asserts nothing. The scene still holds the swung door, so the recorded
// angle has to stay with it — dropped here, the next rebuild would quietly shut
// a door this proceed never got to vouch for.
func TestProceedRebuildFailureKeepsTheFridgeDoorAngle(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, errors.New("boom"))
	s.scene().doorOpenDegs = 90

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should fail when the frame system can't be rebuilt")
	}
	if s.scene().doorOpenDegs != 90 {
		t.Errorf("doorOpenDegs = %v, want 90 — a failed proceed must not forget the door", s.scene().doorOpenDegs)
	}
}

// TestProceedOmitsTheFridgeFieldWhenShut keeps the field's presence meaningful:
// it flags the assertion proceed just made about a door that was standing open,
// so a door already shut must not report one.
func TestProceedOmitsTheFridgeFieldWhenShut(t *testing.T) {
	s, _ := coffeeWithFridge(t)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if _, ok := resp["fridge_door_cleared_degs"]; ok {
		t.Errorf("fridge_door_cleared_degs = %v, want the field omitted for a door already shut", resp["fridge_door_cleared_degs"])
	}
}

// TestProceedRefusesWhileASequenceRuns covers the ownership gate: a cancelled
// sequence that has not unwound yet is still planning against the scene, so
// proceed must not swap it out from under it.
func TestProceedRefusesWhileASequenceRuns(t *testing.T) {
	s, dirty, rebuilds := pausedCoffeeWithDirtyWorld(t, nil)
	mustClaim(t, s, "test sequence")

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should refuse while a sequence is still running")
	}
	if *rebuilds != 0 {
		t.Errorf("frame system rebuilt %d times, want 0", *rebuilds)
	}
	if s.scene().fs != dirty {
		t.Error("a refused proceed must leave the scene alone")
	}
	if !s.lease.isPaused() {
		t.Error("a refused proceed must not unpause the queue")
	}
}

// TestProceedRebuildFailureKeepsQueuePaused: when the world can't be rebuilt the
// queue stays paused rather than starting the next order against a frame system
// that no longer matches the machine.
func TestProceedRebuildFailureKeepsQueuePaused(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, errors.New("boom"))

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should fail when the frame system can't be rebuilt")
	}
	if s.lease.busy() {
		t.Error("a failed rebuild must still hand the arm back")
	}
	if !s.lease.isPaused() {
		t.Error("queue should still be paused after a failed rebuild")
	}
}

// TestResetWorldRefusesWhileASequenceHoldsTheArm covers the ownership gate: a
// cancelled sequence that never unwinds is still planning against the scene, so
// reset_world must give up without clearing the queue, the portafilter flags,
// the door angle or the frame system — and must not release a gate it never
// held.
func TestResetWorldRefusesWhileASequenceHoldsTheArm(t *testing.T) {
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.queue.Enqueue(order.Order{ID: "next", Drink: "espresso"})
	s.portafilterInMachine.Store(true)
	s.portafilterHasGrounds.Store(true)
	s.scene().doorOpenDegs = 90
	mustClaim(t, s, "test sequence")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.resetWorld(ctx); err == nil {
		t.Fatal("reset_world should fail while a sequence is still running")
	}
	if *rebuilds != 0 {
		t.Errorf("frame system rebuilt %d times, want 0", *rebuilds)
	}
	if s.scene().fs != dirty {
		t.Error("a refused reset_world must leave the scene alone")
	}
	if !s.scene().heldItemAttached || !s.scene().filterFrameLocked || !s.scene().stagedGlassPlaced {
		t.Errorf("a refused reset_world must keep the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
	if got := s.queue.Len(); got != 1 {
		t.Errorf("queue Len = %d, want 1 — a refused reset_world must not clear the queue", got)
	}
	if !s.portafilterInMachine.Load() || !s.portafilterHasGrounds.Load() {
		t.Error("a refused reset_world must keep the portafilter state flags")
	}
	if s.scene().doorOpenDegs != 90 {
		t.Errorf("doorOpenDegs = %v, want 90", s.scene().doorOpenDegs)
	}
	if !s.lease.busy() {
		t.Error("reset_world released a running gate it never claimed")
	}
}

// TestResetWorldHoldsTheGateWhileRebuilding pins that the frame-system swap
// happens with the arm claimed, so no keepalive purge or manual action can plan
// against a half-rebuilt world, and that the gate is handed back afterwards.
// The world is reset from under a running sequence to cover the cancel-then-
// claim ordering as well.
func TestResetWorldHoldsTheGateWhileRebuilding(t *testing.T) {
	s, dirty, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "test sequence")
	seqCtx := s.lease.cancelCtx
	go func() {
		<-seqCtx.Done()
		s.lease.release()
	}()

	var claimedDuringRebuild, heldDuringRebuild bool
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		heldDuringRebuild = s.lease.busy()
		_, competeErr := s.lease.claimManual("competing sequence")
		claimedDuringRebuild = competeErr == nil
		return &framesystem.Config{}, nil
	}
	s.fsSvc = fsSvc

	resp, err := s.resetWorld(context.Background())
	if err != nil {
		t.Fatalf("reset_world error: %v", err)
	}
	if resp["cancelled"] != true || resp["unpaused"] != true {
		t.Errorf("resp = %v, want cancelled=true unpaused=true", resp)
	}
	if !heldDuringRebuild || claimedDuringRebuild {
		t.Errorf("rebuild ran with gate held=%v, competing claim succeeded=%v — want held and refused",
			heldDuringRebuild, claimedDuringRebuild)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.lease.busy() {
		t.Error("reset_world must hand the arm back after rebuilding")
	}
}

// TestResetWorldReleasesTheGateOnRebuildFailure: a failed rebuild must not leave
// the running gate claimed, or every later sequence would be refused as busy.
func TestResetWorldReleasesTheGateOnRebuildFailure(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, errors.New("boom"))
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if _, err := s.resetWorld(context.Background()); err == nil {
		t.Fatal("reset_world should fail when the frame system can't be rebuilt")
	}
	if s.lease.busy() {
		t.Error("a failed reset_world must still hand the arm back")
	}
	if !s.lease.isPaused() {
		t.Error("queue should still be paused after a failed rebuild")
	}
}

// TestClearQueueKeepsInFlightOrder is the regression test for clear_queue
// having wiped the order being brewed along with the backlog: the webapp, which
// renders whatever get_queue returns, lost the in-flight order mid-brew while
// the arm carried on making it.
func TestClearQueueKeepsInFlightOrder(t *testing.T) {
	ctx := context.Background()
	s := newStatusService(t, &Config{})
	s.queue.Enqueue(order.Order{ID: "current", Drink: "espresso", CustomerName: "Bob"})
	s.queue.Enqueue(order.Order{ID: "next", Drink: "lungo", CustomerName: "Cleo"})
	// What processQueue does at the top of every order.
	s.queue.Start()
	s.setStep(stepBrewing)

	res, err := s.DoCommand(ctx, map[string]any{"clear_queue": true})
	if err != nil {
		t.Fatalf("clear_queue error: %v", err)
	}
	if got, _ := res["removed"].(int); got != 1 {
		t.Errorf("removed = %v, want 1 (the backlog only)", res["removed"])
	}
	if kept, _ := res["kept_current"].(bool); !kept {
		t.Errorf("kept_current = %v, want true", res["kept_current"])
	}
	if got, _ := res["kept_current_order_id"].(string); got != "current" {
		t.Errorf("kept_current_order_id = %v, want %q", res["kept_current_order_id"], "current")
	}

	st, err := s.Status(ctx)
	if err != nil {
		t.Fatalf("get_queue error: %v", err)
	}
	orders, _ := st["orders"].([]any)
	if len(orders) != 1 {
		t.Fatalf("orders after clear_queue = %d, want 1 (the in-flight order stays visible)", len(orders))
	}
	order, _ := orders[0].(map[string]any)
	if order["id"] != "current" {
		t.Errorf("surviving order id = %v, want %q", order["id"], "current")
	}

	// Step updates must keep landing on the spared order, so the tracker
	// carries on following the brew instead of freezing.
	s.setStep(stepServing)
	if list := s.queue.List(); len(list) != 1 || list[0].ID != s.queue.CurrentID() || list[0].RawStep != stepServing {
		t.Errorf("queue after setStep = %+v, want only the in-flight order at raw_step %q", list, stepServing)
	}
}

// TestClearQueueOnIdleQueueClearsEverythingPending confirms sparing the
// in-flight order costs nothing when none is running.
func TestClearQueueOnIdleQueueClearsEverythingPending(t *testing.T) {
	s := newStatusService(t, &Config{})
	s.queue.Enqueue(order.Order{ID: "a", Drink: "espresso"})
	s.queue.Enqueue(order.Order{ID: "b", Drink: "espresso"})

	res, err := s.DoCommand(context.Background(), map[string]any{"clear_queue": true})
	if err != nil {
		t.Fatalf("clear_queue error: %v", err)
	}
	if got, _ := res["removed"].(int); got != 2 {
		t.Errorf("removed = %v, want 2", res["removed"])
	}
	if kept, _ := res["kept_current"].(bool); kept {
		t.Error("kept_current = true on an idle queue, want false")
	}
	if got := s.queue.Len(); got != 0 {
		t.Errorf("Len after clear_queue = %d, want 0", got)
	}
}

// TestRewindIsGone pins that rewind is no longer a command: recovery is by hand
// and then proceed.
func TestRewindIsGone(t *testing.T) {
	for _, def := range coffeeCommands {
		if def.key == "rewind" {
			t.Fatal("rewind is still in the DoCommand dispatch table")
		}
	}
}
