package coffee

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.viam.com/rdk/logging"
)

const machineActivityFile = "machine-activity"

type machineActivityStore struct {
	mu   sync.Mutex
	last time.Time
	path string
}

func newMachineActivityStore(logger logging.Logger) *machineActivityStore {
	a := &machineActivityStore{}

	dir := os.Getenv("VIAM_MODULE_DATA")
	if dir == "" {
		logger.Warnf("keepalive: VIAM_MODULE_DATA is unset — machine activity will be tracked in " +
			"memory only and a reconfigure will trigger one extra purge")
		return a
	}
	a.path = filepath.Join(dir, machineActivityFile)

	raw, err := os.ReadFile(a.path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warnf("keepalive: reading %s: %v — treating the machine as long idle", a.path, err)
		}
		return a
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
	if err != nil {
		logger.Warnf("keepalive: %s holds %q, which is not an RFC3339 time: %v — treating the "+
			"machine as long idle", a.path, string(raw), err)
		return a
	}

	a.last = t
	logger.Infof("keepalive: last machine activity was %s (loaded from %s)", t.Format(time.RFC3339), a.path)
	return a
}

func (a *machineActivityStore) get() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last
}

func (a *machineActivityStore) record(logger logging.Logger, t time.Time) {
	a.mu.Lock()
	a.last = t
	path := a.path
	a.mu.Unlock()

	if path == "" {
		return
	}
	if err := os.WriteFile(path, []byte(t.Format(time.RFC3339)), 0o644); err != nil {
		logger.Warnf("keepalive: persisting machine activity to %s: %v", path, err)
	}
}

func (s *beanjaminCoffee) purgeHold() time.Duration {
	if s.cfg.KeepAlive == nil {
		return time.Duration(defaultKeepAliveHoldSec * float64(time.Second))
	}
	return s.cfg.KeepAlive.hold()
}

// Only the two linear moves may allow filterCoffeeButtonCollisions. An
// allowed-collision entry covers the whole trajectory, not the neighbourhood of
// its goal, so carrying it on the free-planned approach or the trip home would
// let the planner route the portafilter through the machine.
func (s *beanjaminCoffee) purgeSteps() []Step {
	hold := s.purgeHold()
	return []Step{
		{PoseName: filterPosePurgeApproach, PoseSwitch: s.filterSw},
		{PoseName: filterPosePurgePress, PoseSwitch: s.filterSw, Pause: hold,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: filterCoffeeButtonCollisions, Speed: speedSlow},
		{PoseName: filterPosePurgeApproach, PoseSwitch: s.filterSw,
			LinearConstraint: defaultApproachConstraint, AllowedCollisions: filterCoffeeButtonCollisions, Speed: speedSlow},
		{PoseName: filterPoseHome, PoseSwitch: s.filterSw},
	}
}

const keepAlivePurgeTimeout = 2 * time.Minute

const keepAlivePurgeWarningDelay = 5 * time.Second

const keepAlivePurgeAnnouncement = "Heads up — I'm about to move to keep the coffee machine warm. Please stand clear."

const keepAlivePurgeAndScanAnnouncement = "Heads up — I'm about to move to keep the coffee machine warm and look around the station. Please stand clear."

type keepAliveState struct {
	now          time.Time
	lastActivity time.Time
	busy         bool
	paused       bool
	queued       int
}

func shouldPurge(w *keepAliveWindow, threshold time.Duration, st keepAliveState) (bool, string) {
	if !w.contains(st.now) {
		return false, "outside the keep-alive window"
	}
	if st.busy {
		return false, "a sequence is already running"
	}
	if st.paused {
		return false, "the queue is paused"
	}
	if st.queued > 0 {
		return false, fmt.Sprintf("%d order(s) queued — one will reset the machine's timer", st.queued)
	}
	if idle := st.now.Sub(st.lastActivity); idle < threshold {
		return false, fmt.Sprintf("machine used %s ago, threshold is %s", idle.Round(time.Second), threshold)
	}
	return true, ""
}

func (s *beanjaminCoffee) purge(ctx, cancelCtx context.Context) error {
	return s.announcedPurge(ctx, cancelCtx, keepAlivePurgeAnnouncement)
}

func (s *beanjaminCoffee) announcedPurge(ctx, cancelCtx context.Context, announcement string) error {
	if err := s.speaker.SayAlways(ctx, announcement); err != nil {
		s.logger.Warnf("keepalive: purge announcement failed: %v", err)
	}
	select {
	case <-time.After(keepAlivePurgeWarningDelay):
	case <-ctx.Done():
		return fmt.Errorf("keepalive: cancelled during the pre-purge warning: %w", ctx.Err())
	case <-cancelCtx.Done():
		return errors.New("keepalive: cancelled during the pre-purge warning")
	}

	if err := s.runSteps(ctx, cancelCtx, "keepalive_purge", s.purgeSteps()...); err != nil {
		homeStep := Step{PoseName: filterPoseHome, PoseSwitch: s.filterSw}
		if homeErr := s.executeStep(ctx, cancelCtx, homeStep); homeErr != nil {
			s.logger.Warnf("keepalive: returning to home after a failed purge: %v", homeErr)
		}
		return err
	}

	s.incrementSensorReading(ctx, s.usageSensor, "drip tray", "drip_tray_brews", 1)
	s.recordMachineActivity()
	return nil
}

func (s *beanjaminCoffee) runPurge(ctx context.Context) error {
	cancelCtx, err := s.lease.claimAutomated("keepalive purge")
	if err != nil {
		return fmt.Errorf("keepalive: %w", err)
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "keepalive purge")()

	s.setStep(stepKeepAlive)
	defer s.setStep("")

	announcement := keepAlivePurgeAnnouncement
	if s.cfg.DiagnosticScan != nil {
		announcement = keepAlivePurgeAndScanAnnouncement
	}
	purgeCtx, cancel := context.WithTimeout(ctx, keepAlivePurgeTimeout)
	err = s.announcedPurge(purgeCtx, cancelCtx, announcement)
	cancel()
	if err != nil {
		return err
	}

	// The scan runs on the same lease, straight from the purge's home pose; an
	// order arriving meanwhile stops it (preemptDiagnosticScan).
	if s.cfg.DiagnosticScan != nil {
		s.diagnosticScan(ctx, cancelCtx, "keepalive")
	}
	return nil
}

func (s *beanjaminCoffee) recordMachineActivity() {
	if s.machineActivity == nil {
		return
	}
	s.machineActivity.record(s.logger, time.Now())
}

func (s *beanjaminCoffee) keepAliveLoop(w *keepAliveWindow) {
	ka := s.cfg.KeepAlive
	interval := ka.checkInterval()
	threshold := ka.idleThreshold()
	s.logger.Infof("keepalive: purging the group head when the machine has been idle %s; checking "+
		"every %s inside %s-%s %s", threshold, interval, ka.AutoStart, ka.End, ka.Timezone)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.queueStop:
			s.logger.Infof("keepalive: shutting down")
			return
		case <-ticker.C:
		}

		st := keepAliveState{
			now:          time.Now(),
			lastActivity: s.machineActivity.get(),
			busy:         s.lease.busy(),
			paused:       s.lease.isPaused(),
			queued:       s.queue.Len(),
		}
		ok, why := shouldPurge(w, threshold, st)
		if !ok {
			s.logger.Debugf("keepalive: skipping this tick — %s", why)
			continue
		}

		idle := st.now.Sub(st.lastActivity).Round(time.Second)
		s.logger.Infof("keepalive: machine idle %s — purging the group head to hold brew temperature", idle)
		err := s.runPurge(context.Background())
		if errors.Is(err, errArmBusy) || errors.Is(err, errQueuePaused) || errors.Is(err, errServiceClosed) {
			s.logger.Debugf("keepalive: skipping this tick — %v", err)
			continue
		}
		if err != nil {
			s.logger.Errorf("keepalive: purge failed, the machine may drop out of brew temperature: %v", err)
			s.notifyKeepAliveFailureSlack(err)
			continue
		}
	}
}

func (s *beanjaminCoffee) notifyKeepAliveFailureSlack(purgeErr error) {
	if s.slackNotifier == nil {
		return
	}
	text := fmt.Sprintf(":warning: Keep-alive purge failed — the espresso machine may drop out of "+
		"brew temperature and the next order could brew cold. Error: %v", purgeErr)
	logger := s.logger
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notifySlackTimeout)
		defer cancel()
		if _, err := s.slackNotifier.Send(ctx, text, nil); err != nil {
			logger.Warnf("keepalive: slack notify failed: %v", err)
		}
	}()
}
