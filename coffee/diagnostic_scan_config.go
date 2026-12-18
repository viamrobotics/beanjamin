package coffee

import (
	"fmt"
	"regexp"
	"time"

	"go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/services/vision"
)

// DiagnosticScan, when set, has the arm look around the station after each
// keep-alive purge (and on {"diagnostic_scan": true}) and publish what it sees (diagnostic_scan.go): how many cups
// and glasses are left, what sits on the trays, and frames of every viewpoint
// for tuning later metrics. An order that arrives mid-scan stops it.
type DiagnosticScan struct {
	// SensorName is the viam:beanjamin:diagnostics-sensor each scan's reading
	// is pushed to.
	SensorName string `json:"sensor_name"`
	// PoseSwitcherName holds the scan's own viewpoints (Viewpoints[].Pose).
	// Required when Viewpoints is set.
	PoseSwitcherName string `json:"pose_switcher_name,omitempty"`
	// CountCups counts the cups from every cup observe pose with the cup
	// vision service, as cups_available.
	CountCups bool `json:"count_cups,omitempty"`
	// CountGlasses counts the glasses the same way, as glasses_available.
	// Requires can_serve_iced (the glass vision service and observe poses).
	CountGlasses bool `json:"count_glasses,omitempty"`
	// Viewpoints are visited in order after the container counts.
	Viewpoints []ScanViewpoint `json:"viewpoints,omitempty"`
	// TimeoutSec bounds a whole scan; unset is defaultScanTimeout.
	TimeoutSec float64 `json:"timeout_sec,omitempty"`
}

// ScanViewpoint is one stop of the scan: a pose on the scan's pose switcher
// where a frame is saved and, with a vision service, the objects it detects are
// counted into Metric. Viewpoints sharing a Metric add up, with objects seen
// from more than one of them counted once.
type ScanViewpoint struct {
	Pose              string `json:"pose"`
	VisionServiceName string `json:"vision_service_name,omitempty"`
	Metric            string `json:"metric,omitempty"`
}

const (
	metricCupsAvailable    = "cups_available"
	metricGlassesAvailable = "glasses_available"
	defaultScanTimeout     = 5 * time.Minute
)

// scanReadingKeys are the reading's own fields, which a metric must not shadow.
var scanReadingKeys = map[string]bool{
	"scan_id": true, "trigger": true, "scan_complete": true, "interrupted_by": true,
	"started_at": true, "ended_at": true, "duration_ms": true,
	"viewpoints_planned": true, "viewpoints_done": true, "errors": true,
}

var metricNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (d *DiagnosticScan) timeout() time.Duration {
	if d == nil || d.TimeoutSec <= 0 {
		return defaultScanTimeout
	}
	return time.Duration(d.TimeoutSec * float64(time.Second))
}

// validateDiagnosticScan checks diagnostic_scan and returns the dependencies it
// adds.
func validateDiagnosticScan(cfg *Config, path string) ([]string, error) {
	d := cfg.DiagnosticScan
	if d == nil {
		return nil, nil
	}
	path += ".diagnostic_scan"
	if d.SensorName == "" {
		return nil, fmt.Errorf("%s: sensor_name is required", path)
	}
	if d.TimeoutSec < 0 {
		return nil, fmt.Errorf("%s: timeout_sec must be >= 0", path)
	}
	if d.CountGlasses && !cfg.CanServeIced {
		return nil, fmt.Errorf("%s: count_glasses requires can_serve_iced (the glass vision service and observe poses)", path)
	}
	if !d.CountCups && !d.CountGlasses && len(d.Viewpoints) == 0 {
		return nil, fmt.Errorf("%s: nothing to scan — set count_cups, count_glasses or viewpoints", path)
	}
	deps := []string{sensor.Named(d.SensorName).String()}
	if len(d.Viewpoints) > 0 {
		if d.PoseSwitcherName == "" {
			return nil, fmt.Errorf("%s: pose_switcher_name is required with viewpoints", path)
		}
		deps = append(deps, d.PoseSwitcherName)
	}
	for i, vp := range d.Viewpoints {
		at := fmt.Sprintf("%s.viewpoints[%d]", path, i)
		if vp.Pose == "" {
			return nil, fmt.Errorf("%s: pose is required", at)
		}
		if (vp.VisionServiceName == "") != (vp.Metric == "") {
			return nil, fmt.Errorf("%s: vision_service_name and metric must be set together", at)
		}
		if vp.Metric == "" {
			continue
		}
		if !metricNamePattern.MatchString(vp.Metric) {
			return nil, fmt.Errorf("%s: metric %q must be snake_case", at, vp.Metric)
		}
		if scanReadingKeys[vp.Metric] || vp.Metric == metricCupsAvailable || vp.Metric == metricGlassesAvailable {
			return nil, fmt.Errorf("%s: metric %q is reserved", at, vp.Metric)
		}
		deps = append(deps, vision.Named(vp.VisionServiceName).String())
	}
	return deps, nil
}
