package coffee

import (
	"errors"
	"fmt"
	"time"

	"go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"

	"beanjamin/coffee/order"
)

type issueSink interface {
	PushIssueReport(r order.IssueReport)
}

func issueSinkFromDeps(deps resource.Dependencies, name string, logger logging.Logger) (issueSink, error) {
	if name == "" {
		return nil, nil
	}
	sen, err := sensor.FromProvider(deps, name)
	if err != nil {
		return nil, fmt.Errorf("issue sensor %q: %w", name, err)
	}
	sink, ok := sen.(issueSink)
	if !ok {
		return nil, fmt.Errorf("resource %q must be model viam:beanjamin:order-issue-sensor", name)
	}
	logger.Infof("issue sensor %q connected", name)
	return sink, nil
}

var errNoIssueSensor = errors.New("report_issue needs issue_sensor_name to be configured")

func (s *beanjaminCoffee) reportIssue(raw any) (map[string]any, error) {
	if s.issueSink == nil {
		return nil, errNoIssueSensor
	}
	req, err := order.ParseIssueRequest(raw)
	if err != nil {
		return nil, err
	}
	s.issueSink.PushIssueReport(order.IssueReport{IssueRequest: req, ReportedAt: time.Now()})
	s.logger.Warnw("customer reported an issue",
		"order_id", req.OrderID, "issue", req.Issue,
		"severity", req.Severity, "description", req.Description)
	return map[string]any{"reported": true, "order_id": req.OrderID, "severity": req.Severity}, nil
}
