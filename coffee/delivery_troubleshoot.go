package coffee

import (
	"context"
	"fmt"
)

func (s *beanjaminCoffee) requireDeliverySlots() error {
	if s.deliverySlotsVision == nil {
		return fmt.Errorf("delivery cart placement is not configured (set delivery_slots_vision_service_name and delivery_cart_observe_pose_switcher_name)")
	}
	return nil
}

func (s *beanjaminCoffee) detectDeliverySlotCommand(ctx context.Context) (map[string]any, error) {
	if err := s.requireDeliverySlots(); err != nil {
		return nil, err
	}
	cancelCtx, err := s.lease.claimManual("detect_delivery_slot")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "detect_delivery_slot")()
	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return nil, fmt.Errorf("detect_delivery_slot: refresh frame system: %w", err)
	}

	slot, found, err := s.findDeliverySlot(ctx, cancelCtx, 0, returnDetectFailures)
	if err != nil {
		return nil, fmt.Errorf("detect_delivery_slot: %w", err)
	}
	return deliverySlotResponse(slot, found), nil
}

func (s *beanjaminCoffee) placeInDeliveryCartCommand(ctx context.Context, arg any) (map[string]any, error) {
	if err := s.requireDeliverySlots(); err != nil {
		return nil, err
	}
	attachStandIn, label, err := s.deliveryStandIn(arg)
	if err != nil {
		return nil, fmt.Errorf("place_in_delivery_cart: %w", err)
	}
	if s.gripper == nil {
		return nil, fmt.Errorf("place_in_delivery_cart: no gripper configured")
	}
	cancelCtx, err := s.lease.claimManual("place_in_delivery_cart")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "place_in_delivery_cart")()
	if err := s.refreshFrameSystemIfClean(ctx); err != nil {
		return nil, fmt.Errorf("place_in_delivery_cart: refresh frame system: %w", err)
	}
	ctx, done := mergedCancelContext(ctx, cancelCtx)
	defer done()

	if !s.scene().heldItemAttached {
		if err := attachStandIn(ctx); err != nil {
			return nil, fmt.Errorf("place_in_delivery_cart: model held %s: %w", label, err)
		}
	}
	released := false
	defer func() {
		if !released {
			s.detachHeldGeometry()
		}
	}()

	slot, found, err := s.findDeliverySlot(ctx, cancelCtx, 0, returnDetectFailures)
	if err != nil {
		return nil, fmt.Errorf("place_in_delivery_cart: %w", err)
	}
	if !found {
		return deliverySlotResponse(slot, false), nil
	}
	released, err = s.dropHeldInDeliverySlot(ctx, slot, nil)
	if err != nil {
		return nil, fmt.Errorf("place_in_delivery_cart (released=%v): %w", released, err)
	}
	resp := deliverySlotResponse(slot, true)
	resp["placed"] = true
	return resp, nil
}

func (s *beanjaminCoffee) deliveryStandIn(arg any) (func(context.Context) error, string, error) {
	switch arg {
	case true, pickupLabelCup:
		return s.attachConfiguredCupGeometry, pickupLabelCup, nil
	case pickupLabelGlass:
		if s.cfg.GlassDimensions == nil || s.cfg.GlassGrabRelativePose == nil {
			return nil, "", fmt.Errorf("a glass stand-in needs glass_dimensions and glass_grab_relative_pose")
		}
		return s.attachConfiguredGlassGeometry, pickupLabelGlass, nil
	}
	return nil, "", fmt.Errorf("value %v must be true, %q or %q", arg, pickupLabelCup, pickupLabelGlass)
}

func deliverySlotResponse(slot deliverySlot, found bool) map[string]any {
	if !found {
		return map[string]any{"found": false}
	}
	return map[string]any{
		"found":  true,
		"tag_id": slot.tagID,
		"x":      slot.point.X,
		"y":      slot.point.Y,
		"z":      slot.point.Z,
	}
}
