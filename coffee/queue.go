package coffee

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module/trace"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) processQueue() {
	for {
		select {
		case <-s.queueStop:
			return
		case <-s.queue.Notify():
		}

		for s.queue.Len() > 0 {
			cancelCtx, ok := s.waitForArm()
			if !ok {
				return
			}

			order, ok := s.queue.Start()
			if !ok {
				s.lease.release()
				break
			}

			orderLogger := s.logger.WithFields("order_id", order.ID)

			remaining := s.queue.Len() - 1
			orderLogger.Infof("processing order for %s (%s) — %d order(s) waiting behind it",
				order.CustomerName, order.Drink, remaining)

			s.activeLogger.Store(&orderLogger)
			s.safeExecuteOrder(cancelCtx, order)
			s.activeLogger.Store(nil)
			s.queue.Complete()
			s.currentStep.Store("")
			s.lease.release()
		}
		s.logger.Debugf("queue empty, waiting for new orders")
	}
}

const queueArmPollInterval = 100 * time.Millisecond

func (s *beanjaminCoffee) waitForArm() (context.Context, bool) {
	logged := ""
	for {
		cancelCtx, err := s.lease.claimAutomated("order queue")
		if errors.Is(err, errServiceClosed) {
			return nil, false
		}
		if err == nil {
			if logged == "paused" {
				s.logger.Infof("received 'proceed', resuming queue processing")
			}
			return cancelCtx, true
		}
		reason := "busy"
		if errors.Is(err, errQueuePaused) {
			reason = "paused"
		}
		if reason != logged {
			if reason == "paused" {
				s.logger.Infof("queue paused — send 'proceed' to resume")
			} else {
				s.logger.Infof("next order waits for the arm: %v", err)
			}
			logged = reason
		}
		select {
		case <-s.queueStop:
			return nil, false
		case <-time.After(queueArmPollInterval):
		}
	}
}

func (s *beanjaminCoffee) safeExecuteOrder(cancelCtx context.Context, o order.Order) {
	logger := s.activeOrderLogger()
	ctx, span := trace.StartSpan(context.Background(), "beanjamin::order["+o.ID+"/"+o.Drink+"]")
	videoFrom := time.Now().UTC()
	var execErr error
	startedAt := time.Now()
	s.clips.WritePendingSave(o, videoFrom, logger)
	s.startOrderRecording(ctx, o)

	defer func() {
		if r := recover(); r != nil {
			execErr = fmt.Errorf("panic: %v", r)
			s.lease.pause()
			logger.Errorf("panic while processing order for %s: %v — queue paused; %s. "+
				"The queue will still save video and order reading", o.CustomerName, r, recoverByHand)
		}
		failedStep := ""
		if execErr != nil {
			failedStep, _ = s.currentStep.Load().(string)
		}
		s.finishOrderRecording(o, execErr, failedStep, time.Since(startedAt))
		s.notifyOrderReading(order.Reading{
			Order:             o,
			ExecErr:           execErr,
			FailedStep:        failedStep,
			OperatorCancelled: execErr != nil && cancelCtx.Err() != nil,
			TraceID:           traceIDFromContext(ctx),
			StartedAt:         startedAt,
			EndedAt:           time.Now(),
		})
		if execErr == nil {
			s.incrementSensorReading(ctx, s.usageSensor, "consecutive orders", "successful_consecutive_orders", 1)
			s.drinkDurations.record(logger, o.Drink, time.Since(startedAt))
			s.recordOrderHistory(ctx, o)
			s.creditLoyaltyPoint(ctx, o)
		} else {
			s.setSensorReading(ctx, s.usageSensor, "consecutive orders", "successful_consecutive_orders", 0)
		}
		s.clips.SaveOrderVideoAsync(o, videoFrom, execErr, s.activeOrderLogger())
		span.End()
	}()
	execErr = s.executeQueuedOrder(ctx, cancelCtx, o)
}

func (s *beanjaminCoffee) executeQueuedOrder(ctx, cancelCtx context.Context, order order.Order) error {
	logger := s.activeOrderLogger()
	ctx, span := trace.StartSpan(ctx, "beanjamin::executeQueuedOrder")
	defer span.End()
	waitTime := time.Since(order.EnqueuedAt).Round(time.Second)
	logger.Infof("starting order for %s (%s) — waited %s in queue",
		order.CustomerName, order.Drink, waitTime)

	if err := s.requireIce(ctx, order.Drink); err != nil {
		logger.Errorf("order for %s refused before starting: %v", order.CustomerName, err)
		s.delivery.failIfMaking(order.ID, err.Error())
		return err
	}

	if order.Greeting != "" {
		if err := s.speaker.Say(ctx, order.Greeting); err != nil {
			logger.Warnf("failed to say greeting: %v", err)
		}
	}

	if err := s.prepareDrink(ctx, cancelCtx, order); err != nil {
		logger.Errorf("order for %s failed: %v", order.CustomerName, err)
		s.delivery.failIfMaking(order.ID, err.Error())
		return err
	}

	if order.Completion != "" {
		if err := s.speaker.Say(ctx, order.Completion); err != nil {
			logger.Warnf("failed to say completion: %v", err)
		}
	}

	logger.Infof("order complete for %s", order.CustomerName)
	return nil
}

type orderSensorSink interface {
	PushOrderReading(r order.Reading)
}

func (s *beanjaminCoffee) notifyOrderReading(r order.Reading) {
	if s.orderSensorSink != nil {
		s.orderSensorSink.PushOrderReading(r)
	}
	s.notifyOrderFailureSlack(r)
	s.faultAlarm.ReactToOrderFailure(r)
}

func traceIDFromContext(ctx context.Context) string {
	sc := trace.FromContext(ctx).SpanContext()
	if !sc.HasTraceID() {
		return ""
	}
	return sc.TraceID().String()
}

func (s *beanjaminCoffee) recordOrderHistory(ctx context.Context, order order.Order) {
	if s.customerDetector == nil || order.CustomerEmail == "" {
		return
	}
	if _, err := s.customerDetector.DoCommand(ctx, map[string]any{
		"record_order": map[string]any{
			"email":       order.CustomerEmail,
			"drink":       order.Drink,
			"beans":       order.Beans,
			"fulfillment": order.Fulfillment,
		},
	}); err != nil {
		s.activeOrderLogger().Warnf("failed to record order history for %q: %v", order.CustomerEmail, err)
	}
}

func (s *beanjaminCoffee) creditLoyaltyPoint(ctx context.Context, o order.Order) {
	if s.crm == nil || o.CustomerEmail == "" {
		return
	}
	if _, err := s.crm.DoCommand(ctx, map[string]any{
		"credit_points": map[string]any{
			"email":    o.CustomerEmail,
			"points":   1.0,
			"reason":   "order",
			"order_id": o.ID,
		},
	}); err != nil {
		s.activeOrderLogger().Warnf("failed to credit a loyalty point to %q for order %s: %v", o.CustomerEmail, o.ID, err)
	}
}

func (s *beanjaminCoffee) activeOrderLogger() logging.Logger {
	if l := s.activeLogger.Load(); l != nil {
		return *l
	}
	return s.logger
}
