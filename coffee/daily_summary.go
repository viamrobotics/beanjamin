package coffee

import (
	"context"
	"fmt"
	"time"

	"go.viam.com/rdk/module"

	"beanjamin/coffee/report"
)

// dailySummaryTimeout caps the cloud query plus the Slack send. Cron jobs run
// in singleton mode, so a wedged digest would suppress every later firing until
// it returns.
const dailySummaryTimeout = 60 * time.Second

func (s *beanjaminCoffee) sendDailySummary(ctx context.Context) (map[string]any, error) {
	if s.slackNotifier == nil {
		return nil, fmt.Errorf("send_daily_summary requires slack_notifier_name to be configured")
	}
	if s.cfg.OrderSensorName == "" {
		return nil, fmt.Errorf("send_daily_summary requires order_sensor_name to be configured (it names the component the digest queries)")
	}

	ctx, cancel := context.WithTimeout(ctx, dailySummaryTimeout)
	defer cancel()

	now := time.Now()
	windowStart := now.Add(-report.DailySummaryWindow)

	raw, err := s.QueryTabularDataForResource(ctx, s.cfg.OrderSensorName,
		&module.QueryTabularDataOptions{
			TimeBack:         report.DailySummaryWindow,
			AdditionalStages: report.DailySummaryStages(),
		})
	if err != nil {
		return nil, fmt.Errorf("querying today's orders from %q: %w", s.cfg.OrderSensorName, err)
	}

	sum := report.SummarizeOrders(report.DecodeOrderRows(raw, s.logger))
	streak, hasStreak := s.consecutiveSuccesses(ctx)

	s.logger.Infof("daily summary: %d orders between %s and %s",
		sum.Attempted(), windowStart.Format(time.RFC3339), now.Format(time.RFC3339))

	if err := report.PostDailySummary(ctx, s.slackNotifier, sum, streak, hasStreak, windowStart, now); err != nil {
		return nil, err
	}
	return map[string]any{"orders": float64(sum.Attempted()), "sent": true}, nil
}

func (s *beanjaminCoffee) consecutiveSuccesses(ctx context.Context) (int, bool) {
	if s.usageSensor == nil {
		return 0, false
	}
	readings, err := s.usageSensor.Readings(ctx, nil)
	if err != nil {
		s.logger.Warnf("usage sensor daily summary: read failed: %v", err)
		return 0, false
	}
	streak, ok := numericReading(readings["successful_consecutive_orders"])
	if !ok {
		return 0, false
	}
	return int(streak), true
}
