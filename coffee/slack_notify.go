package coffee

import (
	"context"
	"time"

	"beanjamin/coffee/order"
	"beanjamin/coffee/report"
)

const notifySlackTimeout = 10 * time.Second

func (s *beanjaminCoffee) notifyOrderFailureSlack(r order.Reading) {
	if s.slackNotifier == nil || r.ExecErr == nil {
		return
	}
	text := report.FailureText(r)
	clipURL := ""
	if s.clips.Configured() {
		clipURL = report.ClipDataURL(s.dataLocationID, s.primaryOrgID, r.Order.ID)
	}
	planRequestURL := report.PlanRequestDataURL(s.dataLocationID, s.primaryOrgID, r.Order.ID)
	blocks := report.FailureBlocks(r, s.machineLogsURL, clipURL, planRequestURL)
	logger := s.logger.WithFields("order_id", r.Order.ID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notifySlackTimeout)
		defer cancel()
		resp, err := s.slackNotifier.Send(ctx, text, blocks)
		if err != nil {
			logger.Warnf("slack notifier: failed to send: %v", err)
			return
		}
		logger.Infof("slack notifier: sent failure notification (response: %+v)", resp)
	}()
}
