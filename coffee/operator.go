package coffee

import (
	"beanjamin/coffee/speech"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.viam.com/rdk/logging"
)

func (s *beanjaminCoffee) proceedQueue(ctx context.Context) (map[string]any, error) {
	claimCtx, err := s.lease.claimManual("proceed")
	if err != nil {
		return nil, fmt.Errorf("proceed: %w — wait for it to stop, or cancel it first", err)
	}
	endRun := s.startDirectRun(ctx, context.Background(), "proceed")
	sc := s.scene()
	if sc.heldItemAttached {
		s.activeOrderLogger().Warn("proceed: forgetting a held item — if the gripper really is holding something, take it out by hand first")
	}
	if sc.heldMilk != "" {
		s.activeOrderLogger().Warnf("proceed: forgetting that the %s milk is out of the fridge — %s", sc.heldMilk, s.milkPutBackHint(sc.heldMilk))
	}
	if sc.heldSpice != "" {
		s.activeOrderLogger().Warnf("proceed: forgetting that the %s shaker is off the rack — %s", sc.heldSpice, s.spicePutBackHint(sc.heldSpice))
	}
	cleared := clearedState{doorOpenDegs: sc.doorOpenDegs, hotWaterOpenDegs: sc.hotWaterOpenDegs, iceFlapOpen: sc.iceFlapOpen}
	err = s.rebuildScene(ctx, 0, 0, false)
	endRun()
	if err != nil {
		s.lease.release()
		return nil, fmt.Errorf("proceed: %w", err)
	}
	resumed, err := s.resumeQueue(claimCtx)
	if err != nil {
		return nil, fmt.Errorf("proceed: %w", err)
	}
	if cleared.doorOpenDegs != 0 {
		s.logger.Warnf("proceed: forgetting a fridge door recorded open at %.0f° — if it is not actually shut, "+
			"the next plan will route the arm straight through the panel", cleared.doorOpenDegs)
	}
	if cleared.hotWaterOpenDegs != 0 {
		s.logger.Warnf("proceed: forgetting a hot water lever recorded open at %.0f° — if the valve is not actually "+
			"closed, the machine won't heat and the next plan will route the arm through the lever", cleared.hotWaterOpenDegs)
	}
	s.warnIceFlapCleared("proceed", cleared)

	if !resumed {
		s.logger.Info("proceed: frame system rebuilt, queue was not paused")
		return proceedResponse("reset", false, cleared), nil
	}

	s.logger.Info("proceed: frame system rebuilt, queue resumed")
	return proceedResponse("resumed", true, cleared), nil
}

func (s *beanjaminCoffee) resumeQueue(claimCtx context.Context) (wasPaused bool, err error) {
	wasPaused, err = s.lease.releaseAndUnpause(claimCtx)
	if err != nil {
		return false, err
	}
	if err := s.lease.savePause(); err != nil {
		s.logger.Error(err)
	}
	return wasPaused, nil
}

func (s *beanjaminCoffee) pauseQueue(logger logging.Logger) {
	s.lease.pause()
	if err := s.lease.savePause(); err != nil {
		logger.Error(err)
	}
}

// clearedState is what proceed and reset_world forget about the machines the
// arm had left acted on.
type clearedState struct {
	doorOpenDegs, hotWaterOpenDegs float64
	iceFlapOpen                    bool
}

func (s *beanjaminCoffee) warnIceFlapCleared(cmd string, cleared clearedState) {
	if cleared.iceFlapOpen {
		s.logger.Warnf("%s: forgetting that the claws were holding the ice maker's flap open — if they still are, "+
			"jog the arm up off the flap (ice keeps falling until it closes)", cmd)
	}
}

func proceedResponse(status string, resumed bool, cleared clearedState) map[string]any {
	resp := map[string]any{
		"status":             status,
		"resumed":            resumed,
		"frame_system_reset": true,
	}
	if cleared.doorOpenDegs != 0 {
		resp["fridge_door_cleared_degs"] = cleared.doorOpenDegs
	}
	if cleared.hotWaterOpenDegs != 0 {
		resp["hot_water_lever_cleared_degs"] = cleared.hotWaterOpenDegs
	}
	if cleared.iceFlapOpen {
		resp["ice_flap_cleared"] = true
	}
	return resp
}

func (s *beanjaminCoffee) clearQueue() (map[string]any, error) {
	removed, currentID := s.queue.ClearPending()
	for _, o := range removed {
		s.delivery.failIfMaking(o.ID, "canceled")
	}
	s.logger.Infof("cleared %d pending orders from queue (in-flight order kept: %v)", len(removed), currentID != "")
	resp := map[string]any{"status": "cleared", "removed": len(removed), "kept_current": currentID != ""}
	if currentID != "" {
		resp["kept_current_order_id"] = currentID
	}
	return resp, nil
}

func (s *beanjaminCoffee) resetWorld(ctx context.Context) (map[string]any, error) {
	cancelled := s.signalCancel()
	if err := s.lease.savePause(); err != nil {
		s.logger.Error(err)
	}
	if cancelled {
		if err := s.waitForIdle(ctx, resetCancelWaitTimeout); err != nil {
			return nil, fmt.Errorf("reset_world: %w", err)
		}
	}

	claimCtx, err := s.lease.claimManual("reset_world")
	if err != nil {
		return nil, fmt.Errorf("reset_world: another sequence started before reset could take over — try again: %w", err)
	}

	removed := s.queue.Clear()
	s.delivery.failActive("reset")

	s.portafilterInMachine.Store(false)
	s.portafilterHasGrounds.Store(false)
	endRun := s.startDirectRun(ctx, context.Background(), "reset_world")
	cleared := clearedState{iceFlapOpen: s.scene().iceFlapOpen}
	err = s.rebuildScene(ctx, 0, 0, false)
	endRun()
	if err != nil {
		s.lease.release()
		return nil, fmt.Errorf("reset_world: %w", err)
	}

	unpaused, err := s.resumeQueue(claimCtx)
	if err != nil {
		return nil, fmt.Errorf("reset_world: %w", err)
	}

	s.warnIceFlapCleared("reset_world", cleared)
	s.logger.Infof("reset_world: cancelled=%v cleared=%d unpaused=%v frame_system_reset=true",
		cancelled, removed, unpaused)
	resp := map[string]any{
		"status":    "reset",
		"cancelled": cancelled,
		"cleared":   removed,
		"unpaused":  unpaused,
	}
	if cleared.iceFlapOpen {
		resp["ice_flap_cleared"] = true
	}
	return resp, nil
}

func (s *beanjaminCoffee) signalCancel() bool {
	s.lease.mu.Lock()
	defer s.lease.mu.Unlock()
	s.lease.paused = true
	if s.lease.holder == "" {
		return false
	}
	s.lease.cancelFunc()
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	return true
}

func (s *beanjaminCoffee) waitForIdle(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for s.lease.busy() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for sequence to stop", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func (s *beanjaminCoffee) cancel(ctx context.Context) (map[string]any, error) {
	cancelled := s.signalCancel()
	logger := s.activeOrderLogger()

	if cancelled && s.arm != nil {
		if err := s.arm.Stop(ctx, nil); err != nil {
			logger.Warnf("cancel: failed to stop the arm: %v", err)
		}
	}
	saveErr := s.lease.savePause()

	if cancelled {
		if err := s.waitForIdle(ctx, resetCancelWaitTimeout); err != nil {
			return nil, fmt.Errorf("cancel: %w", errors.Join(err, saveErr))
		}
		if err := s.speaker.SayAlways(ctx, cancelAnnouncement); err != nil {
			logger.Warnf("cancel: failed to announce cancellation: %v", err)
		}
	}

	s.currentStep.Store("")
	if cancelled {
		logger.Info("cancel: sequence stopped and queue paused — " + recoverByHand)
	} else {
		logger.Info("cancel: nothing was running — queue paused, send 'proceed' to resume")
	}
	if saveErr != nil {
		return nil, fmt.Errorf("cancel: everything has stopped; %w", saveErr)
	}
	return map[string]any{
		"status":    "cancelled",
		"cancelled": cancelled,
		"queue":     queueState(s.lease.isPaused()),
	}, nil
}

func (s *beanjaminCoffee) cancelOrder(ctx context.Context, v any) (map[string]any, error) {
	id, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("cancel_order value must be an order ID string, got %T", v)
	}
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("cancel_order requires a non-empty order ID")
	}

	order, err := s.queue.Remove(id)
	if err != nil {
		return nil, fmt.Errorf("cancel_order %s: %w", id, err)
	}

	s.delivery.failIfMaking(order.ID, "canceled")

	remaining := s.queue.Len()
	s.logger.Infof("cancel_order: dropped queued order %s (%s for %s) — %d order(s) still queued",
		order.ID, order.Drink, order.CustomerName, remaining)

	if err := s.speaker.Say(ctx, speech.OrderCancelled(order.Label(), order.DisplayName())); err != nil {
		s.logger.Warnf("cancel_order: failed to announce cancellation: %v", err)
	}

	return map[string]any{
		"status":        "cancelled",
		"order_id":      order.ID,
		"customer_name": order.CustomerName,
		"drink":         order.WireDrink(),
		"remaining":     float64(remaining),
	}, nil
}

const recoverByHand = "put the machine back to its starting state by hand (a clean portafilter held in the claws, nothing else in the gripper, the fridge door shut), then send 'proceed'"

func queueState(paused bool) string {
	if paused {
		return "paused"
	}
	return "running"
}
