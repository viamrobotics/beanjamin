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

	_ "beanjamin/multiposesexecutionswitch"
)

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

	name                  resource.Name
	logger                logging.Logger
	cfg                   *Config
	filterSw              toggleswitch.Switch
	clawsSw               toggleswitch.Switch
	cameraObserveSw       toggleswitch.Switch
	arm                   arm.Arm
	fsSvc                 framesystem.Service
	speaker               *speech.Speaker
	gripper               gripper.Gripper
	clips                 *clips.Saver
	iceBoard              board.Board
	iceHealth             iceHealth
	slackNotifier         *report.Notifier
	customerDetector      generic.Service
	delivery              *deliveryCart
	deliverySlotsVision   vision.Service
	deliveryCartObserveSw toggleswitch.Switch
	crm                   generic.Service
	machineLogsURL        string
	dataLocationID        string
	primaryOrgID          string
	lease                 armLease
	currentStep           atomic.Value
	run                   *armRun
	settledScene          *sceneState
	faultAlarm            *speech.FaultAlarm
	activeLogger          atomic.Pointer[logging.Logger]
	queue                 *order.Queue
	queueStop             chan struct{}
	closeOnce             sync.Once
	portafilterInMachine  atomic.Bool
	portafilterHasGrounds atomic.Bool
	orderSensorSink       orderSensorSink
	issueSink             issueSink
	usageSensor           sensor.Sensor
	machineActivity       *machineActivityStore
	drinkDurations        *drinkDurationStore
	cupVision             vision.Service
	cupCameraName         string
	iceVision             *icevision.Detector
	glassVision           vision.Service
	glassObserveSw        toggleswitch.Switch
	mugVision             vision.Service
	mugObserveSw          toggleswitch.Switch
	servingSlot           *persistedUint
	dirtyContainerSlot    *persistedUint
	chocolateLever        *persistedUint
	slotDisplays          *slotDisplays

	// nextMugHook is the rack hook the next mug pickup tries first: the one
	// after the hook the last mug came off (mug_rack_hooks).
	nextMugHook atomic.Int64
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

	if frameSystem.Frame(conf.SrcCameraName) == nil {
		return nil, fmt.Errorf("src_camera_name %q not found in frame system — add the camera to the frame system fragment", conf.SrcCameraName)
	}

	if err := checkGrinderShields(frameSystem, conf.beanNames()); err != nil {
		return nil, err
	}
	if conf.CanServeHotChocolate {
		if err := checkChocolateFrames(frameSystem); err != nil {
			return nil, err
		}
	}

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
		servingSlot:        newPersistedUint(logger, servingAreaFrameName, servingSlotFile),
		dirtyContainerSlot: newPersistedUint(logger, dirtyContainerAreaFrameName, dirtyContainerSlotFile),
		chocolateLever:     newPersistedUint(logger, frameChocolateLever, chocolateLeverFile),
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

	if err := s.validateConfiguredPoses(ctx); err != nil {
		cancelFunc()
		return nil, err
	}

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
	s.slotDisplays = newSlotDisplays(deps, conf.ServingSlotDisplays, logger)
	go s.processQueue()
	return s, nil
}

func (s *beanjaminCoffee) Name() resource.Name {
	return s.name
}

const resetCancelWaitTimeout = 30 * time.Second

const cancelAnnouncement = "Stopping the current order. Nothing else will move until an operator says so."

const closeStopTimeout = 5 * time.Second

const closeWaitTimeout = 15 * time.Second

func (s *beanjaminCoffee) Close(ctx context.Context) error {
	s.closeOnce.Do(func() { close(s.queueStop) })
	held := s.lease.shutdown()
	s.closeIcePin()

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
