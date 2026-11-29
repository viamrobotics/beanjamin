// Package coffee registers the viam:beanjamin:coffee generic service, which
// orchestrates a Viam arm through a full espresso brew cycle, together with the
// viam:beanjamin:order-sensor component that records one observability reading
// per completed order attempt.
package coffee

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/components/board"
	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/components/gripper"
	"go.viam.com/rdk/components/sensor"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/robot/framesystem"
	generic "go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/services/vision"

	"beanjamin/coffee/clips"
	"beanjamin/coffee/icevision"
	"beanjamin/coffee/order"
	"beanjamin/coffee/report"
	"beanjamin/coffee/speech"

	// Register the multi-poses-execution-switch model.
	_ "beanjamin/multiposesexecutionswitch"
)

// Model is the viam:beanjamin:coffee model triple, registered as a generic
// service.
var Model = resource.NewModel("viam", "beanjamin", "coffee")

func init() {
	resource.RegisterService(generic.API, Model,
		resource.Registration[resource.Resource, *Config]{
			Constructor: newBeanjaminCoffee,
		},
	)
}

type beanjaminCoffee struct {
	resource.AlwaysRebuild
	// Supplies QueryTabularDataForResource, which reads this machine's own
	// synced tabular data back out of the cloud (daily_summary.go). It
	// authenticates from the VIAM_API_KEY/VIAM_API_KEY_ID env vars, which
	// viam-server only injects when the machine config carries an api-key auth
	// handler — without one the query fails at call time rather than here.
	module.ResourceDataConsumer

	name             resource.Name
	logger           logging.Logger
	cfg              *Config
	filterSw         toggleswitch.Switch
	clawsSw          toggleswitch.Switch
	cameraObserveSw  toggleswitch.Switch // holds the camera observation vantages for cup pickup.
	arm              arm.Arm
	fsSvc            framesystem.Service
	speaker          *speech.Speaker // says nothing when speech_service_name is not configured
	gripper          gripper.Gripper
	clips            *clips.Saver     // saves order clips via cam_storage_mux_name; records pending clips under data_dir
	iceBoard         board.Board      // optional; drives the ice-machine GPIO pin; nil if ice_board_name unset
	iceHealth        iceHealth        // whether iceBoard answered its last probe (ice_health.go)
	slackNotifier    *report.Notifier // optional; viam:notifications:slack; nil if slack_notifier_name unset
	customerDetector generic.Service  // optional; viam:beanjamin:customer-detector; nil if customer_detector_name unset
	delivery         *deliveryCart    // cart heartbeat, docked order, and handover state
	// deliverySlotsVision and deliveryCartObserveSw are nil unless direct-to-cart
	// placement is configured (delivery_slots_vision_service_name).
	deliverySlotsVision   vision.Service
	deliveryCartObserveSw toggleswitch.Switch
	crm                   generic.Service // optional; viam:beanjamin:crm; nil if crm_name unset or not yet up
	machineLogsURL        string          // app.viam.com logs deep-link from VIAM_MACHINE_ID/VIAM_PRIMARY_ORG_ID env; "" when unavailable (e.g. local/test machine)
	dataLocationID        string          // VIAM_LOCATION_ID env; used to build per-order clip data-page links; "" when unavailable
	primaryOrgID          string          // VIAM_PRIMARY_ORG_ID env; scopes app.viam.com deep-links to the owning org; "" when unavailable
	// lease holds running, paused and the shared cancelCtx (arm_lease.go).
	lease       armLease
	currentStep atomic.Value // string: current step label for the active order (debug)
	// run is the arm run of whoever holds the lease (arm_run.go), nil between
	// runs. Only the lease holder touches it.
	run *armRun
	// settledScene is the scene the last run left the cell in, where the next one
	// starts (scene.go). Only the lease holder touches it.
	settledScene *sceneState
	// failedStep holds the step label the most recent order errored at,
	// captured inside prepareDrink before `running` flips false so cancel
	// recovery can't overwrite it. "" when the order succeeded. Reported on
	// the order sensor; reset at the start of each order.
	failedStep atomic.Value
	// faultAlarm raises fault_active in Status() after a genuine fault.
	faultAlarm *speech.FaultAlarm
	// activeLogger holds the order-scoped logger (tagged with order_id) for the
	// order currently being processed; set by processQueue and cleared when it
	// finishes. Entry points that run outside the queue goroutine, such as
	// cancel, read it via activeOrderLogger() so their logs carry the in-flight
	// order's order_id. nil when idle.
	activeLogger atomic.Pointer[logging.Logger]
	queue        *order.Queue
	queueStop    chan struct{}
	closeOnce    sync.Once // guards close(queueStop), so a second Close is a no-op
	// portafilterInMachine is true between releaseFilter and grabFilter:
	// the bayonet holds the filter and the arm is free. A fault's log reports
	// it, since the operator then has to take the filter out by hand.
	portafilterInMachine atomic.Bool
	// portafilterHasGrounds is true once grinding has put grounds in the
	// filter, until cleanPortafilter clears them. A fault's log reports it,
	// since the operator then has to clean the filter by hand.
	portafilterHasGrounds atomic.Bool
	orderSensorSink       orderSensorSink // optional; named order-sensor from deps, nil if unset
	issueSink             issueSink       // optional; issue_sensor_name from deps, nil if unset
	// Optional usage sensor updated during the brew lifecycle (sensor_usage.go).
	// nil when usage_sensor_name is unset, in which case every update is a
	// no-op. Holds all counters keyed by <beans>_grinds, water_used,
	// cleaner_pucks, espresso_cups_used, latte_glasses_used, and
	// successful_consecutive_orders.
	usageSensor sensor.Sensor
	// machineActivity is when water last ran through the espresso machine, driving
	// the keep-alive loop (keepalive.go). nil when keepalive is unconfigured.
	machineActivity *machineActivityStore
	// drinkDurations holds recent successful drinks' durations, behind the
	// expected_wait_sec in Status. nil in tests that build the service by hand.
	drinkDurations *drinkDurationStore
	cupVision      vision.Service // vision service for cup pickup (always configured)
	cupCameraName  string         // SrcCameraName, validated to exist in the frame system
	// iceVision reads the same camera as cupCameraName, held as a resource so
	// the ice-level measurement (coffee/icevision) can read frames directly. The
	// vision pipelines reach it by name through their own services instead.
	iceVision      *icevision.Detector
	glassVision    vision.Service // optional; nil unless CanServeIced
	glassObserveSw toggleswitch.Switch
	mugVision      vision.Service // optional; nil unless CanServeMugDrinks
	mugObserveSw   toggleswitch.Switch
	// servingSlot and dirtyContainerSlot are the round-robin counters for the
	// serving-area and dirty-container-area placements (serving_slots.go), persisted
	// across rebuilds.
	servingSlot        *servingSlotStore
	dirtyContainerSlot *servingSlotStore
	// slotDisplays shows who each serving-area slot's drink is for; nil unless
	// serving_slot_displays is set.
	slotDisplays *slotDisplays
}

func newBeanjaminCoffee(ctx context.Context, deps resource.Dependencies, rawConf resource.Config, logger logging.Logger) (resource.Resource, error) {
	conf, err := resource.NativeConfig[*Config](rawConf)
	if err != nil {
		return nil, err
	}
	if conf.CanServeDecaf {
		logger.Warnf(`can_serve_decaf is deprecated and is read as "bean_options": [{"name": "decaf"}]; move it to bean_options`)
	}
	return NewCoffee(ctx, deps, rawConf.ResourceName(), conf, logger)
}

// switchDep resolves a pose switch by its configured name. configKey names the
// config field in errors so a misconfiguration points at what to edit.
func switchDep(deps resource.Dependencies, configKey, name string) (toggleswitch.Switch, error) {
	res, ok := deps[toggleswitch.Named(name)]
	if !ok {
		return nil, fmt.Errorf("%s: switch %q not found in dependencies", configKey, name)
	}
	sw, ok := res.(toggleswitch.Switch)
	if !ok {
		return nil, fmt.Errorf("%s: resource %q is not a switch", configKey, name)
	}
	return sw, nil
}

// optionalGenericDep resolves an optional generic service. An unset name yields
// (nil, nil) — the feature is simply off — but a name that is set and does not
// resolve fails construction, so a typo surfaces at config time rather than as a
// silently disabled feature.
func optionalGenericDep(deps resource.Dependencies, logger logging.Logger, configKey, name, enables string) (generic.Service, error) {
	if name == "" {
		return nil, nil
	}
	svc, err := generic.FromProvider(deps, name)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", configKey, name, err)
	}
	logger.Infof("%s %q connected%s", configKey, name, enables)
	return svc, nil
}

// visionPickup resolves the vision service and observe-pose switch backing one
// vision-driven pickup (cup or glass). Both share the cup
// camera, so only the per-target pair is resolved here.
func visionPickup(deps resource.Dependencies, logger logging.Logger, label, visionName, switchName, cameraName string) (vision.Service, toggleswitch.Switch, error) {
	vis, err := vision.FromProvider(deps, visionName)
	if err != nil {
		return nil, nil, fmt.Errorf("%s vision service %q: %w", label, visionName, err)
	}
	sw, err := switchDep(deps, label+" observe switch", switchName)
	if err != nil {
		return nil, nil, err
	}
	logger.Infof("%s vision pickup (vision=%q, camera=%q, observe_switch=%q)", label, visionName, cameraName, switchName)
	return vis, sw, nil
}

// NewCoffee builds the coffee service from an already-parsed Config, resolving
// its dependencies and validating the configured poses. On success it has
// started the order-queue consumer (and the keepalive loop, if configured), so
// the returned resource must be Closed to stop them.
func NewCoffee(ctx context.Context, deps resource.Dependencies, name resource.Name, conf *Config, logger logging.Logger) (resource.Resource, error) {
	filterSw, err := switchDep(deps, "pose_switcher_name", conf.PoseSwitcherName)
	if err != nil {
		return nil, err
	}
	clawSw, err := switchDep(deps, "claws_pose_switcher_name", conf.ClawsPoseSwitcherName)
	if err != nil {
		return nil, err
	}

	armComp, err := arm.FromProvider(deps, conf.ArmName)
	if err != nil {
		return nil, fmt.Errorf("arm %q not found in dependencies: %w", conf.ArmName, err)
	}

	gripperComp, err := gripper.FromProvider(deps, conf.GripperName)
	if err != nil {
		return nil, fmt.Errorf("gripper %q not found in dependencies: %w", conf.GripperName, err)
	}

	fsSvc, err := framesystem.FromDependencies(deps)
	if err != nil {
		return nil, fmt.Errorf("frame system service not found in dependencies: %w", err)
	}

	frameSystem, err := framesystem.NewFromService(ctx, fsSvc, nil)
	if err != nil {
		return nil, fmt.Errorf("build initial frame system: %w", err)
	}

	if err := applyJointLimits(logger, frameSystem, conf.InputRangeOverride); err != nil {
		return nil, fmt.Errorf("apply joint limits: %w", err)
	}

	// The camera backs every vision pickup, so it is checked once here.
	if frameSystem.Frame(conf.SrcCameraName) == nil {
		return nil, fmt.Errorf("src_camera_name %q not found in frame system — add the camera to the frame system fragment", conf.SrcCameraName)
	}

	if err := checkGrinderShields(frameSystem, conf.beanNames()); err != nil {
		return nil, err
	}

	// Cup pickup is always vision-driven; the glass pipeline mirrors it behind
	// its feature flag. The milk bottles stand at fixed poses and need no vision.
	cupVision, cameraObserveSw, err := visionPickup(deps, logger, "cup",
		conf.CupVisionServiceName, conf.CameraObservePoseSwitcherName, conf.SrcCameraName)
	if err != nil {
		return nil, err
	}

	var glassVision vision.Service
	var glassObserveSw toggleswitch.Switch
	if conf.CanServeIced {
		if glassVision, glassObserveSw, err = visionPickup(deps, logger, "iced coffee glass",
			conf.GlassVisionServiceName, conf.GlassObservePoseSwitcherName, conf.SrcCameraName); err != nil {
			return nil, err
		}
	}

	var mugVision vision.Service
	var mugObserveSw toggleswitch.Switch
	if conf.CanServeMugDrinks {
		if mugVision, mugObserveSw, err = visionPickup(deps, logger, "mug",
			conf.MugVisionServiceName, conf.MugObservePoseSwitcherName, conf.SrcCameraName); err != nil {
			return nil, err
		}
	}

	var deliverySlotsVision vision.Service
	var deliveryCartObserveSw toggleswitch.Switch
	if conf.DeliverySlotsVisionServiceName != "" {
		if deliverySlotsVision, deliveryCartObserveSw, err = visionPickup(deps, logger, "delivery cart slots",
			conf.DeliverySlotsVisionServiceName, conf.DeliveryCartObservePoseSwitcherName, conf.SrcCameraName); err != nil {
			return nil, err
		}
	}

	// Speech is the one optional dependency a missing resource does not fail on:
	// the service stays usable without a voice.
	var speechRes resource.Resource
	if conf.SpeechServiceName != "" {
		if res, ok := deps[generic.Named(conf.SpeechServiceName)]; ok {
			speechRes = res
			logger.Infof("speech service %q connected", conf.SpeechServiceName)
		} else {
			logger.Warnf("speech service %q configured but not available", conf.SpeechServiceName)
		}
	}
	speaker := speech.NewSpeaker(speechRes, conf.Conversational)

	camStorage, err := optionalGenericDep(deps, logger, "cam_storage_mux_name", conf.CamStorageMuxName, "")
	if err != nil {
		return nil, err
	}
	slackNotifier, err := optionalGenericDep(deps, logger, "slack_notifier_name", conf.SlackNotifierName, "")
	if err != nil {
		return nil, err
	}
	customerDetector, err := optionalGenericDep(deps, logger, "customer_detector_name", conf.CustomerDetectorName, " — order history recording enabled")
	if err != nil {
		return nil, err
	}
	// Unlike the other optional services, a CRM that won't come up must not stop
	// drinks being made; it is an optional dependency, so this service is rebuilt
	// with it once it resolves.
	var crmSvc generic.Service
	if conf.CRMName != "" {
		if crmSvc, err = generic.FromProvider(deps, conf.CRMName); err != nil {
			logger.Warnf("crm_name %q not available, loyalty points won't be credited: %v", conf.CRMName, err)
		} else {
			logger.Infof("crm_name %q connected — loyalty points enabled", conf.CRMName)
		}
	}

	srcCamera, err := camera.FromProvider(deps, conf.SrcCameraName)
	if err != nil {
		return nil, fmt.Errorf("src_camera_name %q: %w", conf.SrcCameraName, err)
	}

	var iceBoard board.Board
	if conf.IceDispenseBoardName != "" {
		if iceBoard, err = board.FromProvider(deps, conf.IceDispenseBoardName); err != nil {
			return nil, fmt.Errorf("ice_board_name %q: %w", conf.IceDispenseBoardName, err)
		}
		logger.Infof("ice board %q connected (pin %q)", conf.IceDispenseBoardName, conf.IceDispensePinName)
	}

	var pendingOrderClipsDir string
	if conf.DataDir != "" {
		pendingOrderClipsDir = filepath.Join(conf.DataDir, "pending-clips")
		if err := os.MkdirAll(pendingOrderClipsDir, 0o755); err != nil {
			return nil, fmt.Errorf("data_dir %q: %w", conf.DataDir, err)
		}
		logger.Infof("cam storage: pending-clip records will be written to %s", pendingOrderClipsDir)
	} else {
		logger.Infof("cam storage: no data_dir configured — pending-clip records disabled (interrupted orders will not be recoverable)")
	}

	issues, err := issueSinkFromDeps(deps, conf.IssueSensorName, logger)
	if err != nil {
		return nil, err
	}

	var sink orderSensorSink
	if conf.OrderSensorName != "" {
		// Same component instance as elsewhere on the robot (not a copy).
		sen, err := sensor.FromProvider(deps, conf.OrderSensorName)
		if err != nil {
			return nil, fmt.Errorf("order sensor %q: %w", conf.OrderSensorName, err)
		}
		s, ok := sen.(orderSensorSink)
		if !ok {
			return nil, fmt.Errorf("resource %q must be model viam:beanjamin:order-sensor", conf.OrderSensorName)
		}
		sink = s
		logger.Infof("order sensor %q connected", conf.OrderSensorName)
	}

	var usageSensor sensor.Sensor
	if conf.UsageSensorName != "" {
		if usageSensor, err = sensor.FromProvider(deps, conf.UsageSensorName); err != nil {
			return nil, fmt.Errorf("usage_sensor_name %q: %w", conf.UsageSensorName, err)
		}
		logger.Infof("usage sensor %q connected", conf.UsageSensorName)
	}

	// Created last: every failure above returns before there is a context to
	// cancel, so only the two checks below have to tear it down.
	cancelCtx, cancelFunc := context.WithCancel(context.Background())

	s := &beanjaminCoffee{
		name:               name,
		logger:             logger,
		cfg:                conf,
		filterSw:           filterSw,
		clawsSw:            clawSw,
		cameraObserveSw:    cameraObserveSw,
		arm:                armComp,
		fsSvc:              fsSvc,
		settledScene:       &sceneState{fs: frameSystem},
		speaker:            speaker,
		faultAlarm:         speech.NewFaultAlarm(speaker, logger),
		iceBoard:           iceBoard,
		slackNotifier:      report.NewNotifier(slackNotifier),
		customerDetector:   customerDetector,
		delivery:           newDeliveryCart(),
		servingSlot:        newServingSlotStore(logger, servingAreaFrameName, servingSlotFile),
		dirtyContainerSlot: newServingSlotStore(logger, dirtyContainerAreaFrameName, dirtyContainerSlotFile),
		crm:                crmSvc,
		machineLogsURL:     report.MachineLogsURL(os.Getenv("VIAM_MACHINE_ID"), os.Getenv("VIAM_PRIMARY_ORG_ID")),
		dataLocationID:     os.Getenv("VIAM_LOCATION_ID"),
		primaryOrgID:       os.Getenv("VIAM_PRIMARY_ORG_ID"),
		clips:              clips.NewSaver(camStorage, pendingOrderClipsDir, logger),
		gripper:            gripperComp,
		lease:              armLease{cancelCtx: cancelCtx, cancelFunc: cancelFunc},
		queue:              order.NewQueue(),
		drinkDurations:     newDrinkDurationStore(logger),
		queueStop:          make(chan struct{}),
		orderSensorSink:    sink,
		issueSink:          issues,
		usageSensor:        usageSensor,
		cupVision:          cupVision,
		cupCameraName:      conf.SrcCameraName,
		iceVision:          icevision.NewDetector(srcCamera, iceVisionParams(conf)),
		glassVision:        glassVision,
		glassObserveSw:     glassObserveSw,
		mugVision:          mugVision,
		mugObserveSw:       mugObserveSw,

		deliverySlotsVision:   deliverySlotsVision,
		deliveryCartObserveSw: deliveryCartObserveSw,
	}

	// Fail fast if the enabled configuration references poses that are missing
	// from (or unset on) the switches, rather than discovering it mid-order.
	if err := s.validateConfiguredPoses(ctx); err != nil {
		cancelFunc()
		return nil, err
	}

	// Started after pose validation so a bad purge pose fails construction rather
	// than surfacing as a failed tick an hour later.
	if conf.KeepAlive != nil {
		window, err := newKeepAliveWindow(conf.KeepAlive)
		if err != nil {
			cancelFunc()
			return nil, fmt.Errorf("keepalive: %w", err)
		}
		s.machineActivity = newMachineActivityStore(logger)
		go s.keepAliveLoop(window)
	}

	if conf.CanServeIced {
		go s.iceHealthLoop()
	}
	// Built last: it blanks the displays in the background, which a construction
	// failure above would leave running.
	s.slotDisplays = newSlotDisplays(deps, conf.ServingSlotDisplays, logger)
	go s.processQueue()
	return s, nil
}

func (s *beanjaminCoffee) Name() resource.Name {
	return s.name
}

// resetCancelWaitTimeout caps how long cancel and reset_world wait for
// a running sequence to observe its cancelled context and return. Generous
// enough to cover any motion-plan cleanup; if exceeded, something is wedged and
// the operator should look at logs rather than have the command appear to
// "succeed".
const resetCancelWaitTimeout = 30 * time.Second

const cancelAnnouncement = "Stopping the current order. Nothing else will move until an operator says so."

// closeStopTimeout bounds the arm.Stop call Close makes.
const closeStopTimeout = 5 * time.Second

// closeWaitTimeout bounds how long Close waits for the holder of the arm to
// unwind once it is cancelled and the arm stopped. A rebuild constructs the
// replacement only after Close returns, so this is the window in which the old
// instance's order can no longer race the new one for the arm. Shorter than
// resetCancelWaitTimeout so a wedged sequence cannot stall a reconfigure for
// long; past it Close returns an error and the rebuild goes ahead.
const closeWaitTimeout = 15 * time.Second

func (s *beanjaminCoffee) Close(ctx context.Context) error {
	s.closeOnce.Do(func() { close(s.queueStop) })
	held := s.lease.shutdown()
	// Cancelling the sequence context is not the same as closing the ice pin: a
	// rebuild or a crash mid-dispense would otherwise leave the ice machine
	// running until somebody notices.
	s.closeIcePin()

	// Cancelling the context does not by itself halt a trajectory already handed
	// to the arm driver, so stop it where it stands, as cancel does.
	if held && s.arm != nil {
		stopCtx, stopCancel := context.WithTimeout(ctx, closeStopTimeout)
		if err := s.arm.Stop(stopCtx, nil); err != nil {
			s.logger.Warnf("close: failed to stop the arm: %v", err)
		}
		stopCancel()
	}

	var waitErr error
	if held {
		if err := s.waitForIdle(ctx, closeWaitTimeout); err != nil {
			waitErr = fmt.Errorf("close: %w", err)
			s.logger.Errorf("%v; the arm may still be in use by the closing instance", waitErr)
		}
	}
	s.slotDisplays.close()
	return waitErr
}
