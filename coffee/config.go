package coffee

// Coffee service configuration: the Config struct and its validation, the typed
// values it carries (relative poses, container dimensions), and orDefault, which
// the feature files' getters use to resolve configured values to their defaults.

import (
	"fmt"
	"math"
	"regexp"
	"slices"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/components/board"
	"go.viam.com/rdk/components/camera"
	genericcomponent "go.viam.com/rdk/components/generic"
	"go.viam.com/rdk/components/gripper"
	"go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/robot/framesystem"
	generic "go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/services/vision"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/order"
)

// Config is the attribute set of the viam:beanjamin:coffee service. Field
// semantics and defaults are documented in the README; zero-valued tunables
// fall back to the defaults defined next to the feature that reads them.
type Config struct {
	PoseSwitcherName      string `json:"pose_switcher_name"`
	ClawsPoseSwitcherName string `json:"claws_pose_switcher_name"`
	ArmName               string `json:"arm_name"`
	GripperName           string `json:"gripper_name"`
	SpeechServiceName     string `json:"speech_service_name,omitempty"`
	// HasSeparateBrewButtons selects which coffee machine this arm is driving.
	//
	// false (default): a single toggle switch. The claw holds it down for the
	// whole brew, so BrewTimeSec/LungoBrewTimeSec *are* the dose. Requires the
	// coffee_button_approach/_on/_off claw poses.
	//
	// true: one momentary button per shot size. The claw pokes the button for
	// the ordered drink and steps clear; the machine decides the dose, so the
	// brew times only have to outlast its pour. Requires the espresso_button_
	// and lungo_button_ approach/press claw poses.
	HasSeparateBrewButtons bool `json:"has_separate_brew_buttons,omitempty"`

	// BrewTimeSec / LungoBrewTimeSec are the toggle hold duration, or — under
	// has_separate_brew_buttons — how long to wait out a machine-controlled
	// pour, in which case they must be >= its actual pour or the arm reaches
	// in mid-stream. ButtonPressHoldSec applies only to the button machine.
	BrewTimeSec                float64 `json:"brew_time_sec,omitempty"`
	LungoBrewTimeSec           float64 `json:"lungo_brew_time_sec,omitempty"`
	ButtonPressHoldSec         float64 `json:"button_press_hold_sec,omitempty"`
	GrindTimeSec               float64 `json:"grind_time_sec,omitempty"`
	GripperHoldMinPos          float64 `json:"gripper_hold_min_pos,omitempty"`
	GripperHoldMaxPos          float64 `json:"gripper_hold_max_pos,omitempty"`
	GripperOpenTimeoutSec      float64 `json:"gripper_open_timeout_sec,omitempty"`
	SlowMovementVelDegsPerSec  float64 `json:"slow_movement_vel_degs_per_sec,omitempty"`
	SlowMovementAccDegsPerSec2 float64 `json:"slow_movement_acc_degs_per_sec2,omitempty"`
	// SpillagePreventionVelDegsPerSec / SpillagePreventionAccDegsPerSec2 cap the
	// moves that carry something that can spill or scatter (spillagePreventionMoveOptions).
	// Each falls back to its slow-movement counterpart when unset.
	SpillagePreventionVelDegsPerSec  float64 `json:"spillage_prevention_vel_degs_per_sec,omitempty"`
	SpillagePreventionAccDegsPerSec2 float64 `json:"spillage_prevention_acc_degs_per_sec2,omitempty"`
	PortafilterShakeSec              float64 `json:"portafilter_shake_sec,omitempty"`
	// LockOvershootDegs over-rotates the portafilter lock pivot so the filter
	// still reaches the authored angle after the claws slip on its handle under
	// bayonet load, then unwinds back onto it (Step.PivotExtraDegrees).
	// Defaults to 0 — tune it on the machine.
	LockOvershootDegs float64 `json:"lock_overshoot_degs,omitempty"`
	// CoffeeLockedFinalGripRelativePose is the grip point's pose relative to the
	// portafilter-handle frame when grab_filter closes on the locked filter. The
	// claws' coffee_locked_final is derived from it and the filter switch's
	// coffee_locked_final, so re-teaching the lock moves the re-grab with it
	// (handle_relative_pose.go). Required.
	CoffeeLockedFinalGripRelativePose *RelativePose `json:"coffee_locked_final_grip_relative_pose,omitempty"`
	// FilterReleasedGripRelativePose is the grip point's pose relative to the
	// portafilter-handle frame where release_filter backs the open claws off the
	// locked filter, and where grab_filter lines up before closing back in. The
	// claws' filter_released is derived from it the way coffee_locked_final is.
	// Required.
	FilterReleasedGripRelativePose *RelativePose `json:"filter_released_grip_relative_pose,omitempty"`
	SaveMotionRequestsDir          string        `json:"save_motion_requests_dir,omitempty"`
	OrderSensorName                string        `json:"order_sensor_name,omitempty"`
	// IssueSensorName names a viam:beanjamin:order-issue-sensor, where
	// report_issue pushes customer issue reports.
	IssueSensorName string `json:"issue_sensor_name,omitempty"`

	// Optional usage sensor updated during the brew lifecycle via a best-effort
	// read-modify-write: all counters are read with Readings, the changed one is
	// updated, and the full map is written back with DoCommand({"set": {...}}).
	UsageSensorName string `json:"usage_sensor_name,omitempty"`

	CamStorageMuxName string `json:"cam_storage_mux_name,omitempty"`
	DataDir           string `json:"data_dir,omitempty"`
	// BeanOptions lists the beans the machine grinds besides the regular ones,
	// one per extra grinder (e.g. decaf, light_roast). An order picks one
	// through prepare_order's "beans"; omitted, it gets the regular beans.
	BeanOptions []BeanOption `json:"bean_options,omitempty"`
	// CanServeDecaf is the deprecated decaf switch, honored while the fleet
	// fragment moves to bean_options: true means the same as listing decaf
	// there (beanNames). Remove once no config sets it.
	CanServeDecaf bool `json:"can_serve_decaf,omitempty"`

	CanServeIced         bool    `json:"can_serve_iced,omitempty"`
	IceDispenseBoardName string  `json:"ice_board_name,omitempty"`
	IceDispensePinName   string  `json:"ice_pin_name,omitempty"`
	IceDispenseSec       float64 `json:"ice_dispense_sec,omitempty"`
	PourVelDegsPerSec    float64 `json:"pour_vel_degs_per_sec,omitempty"`
	PourAccDegsPerSec2   float64 `json:"pour_acc_degs_per_sec2,omitempty"`

	// IceVisionEnabled watches the glass while ice falls and closes the pin when
	// the surface passes IceStopRowPx, instead of dispensing for a fixed
	// IceDispenseSec (ice_dwell.go). Off by default: the shipping stop row rests
	// on a single observed glass seating, and check_ice_level is how a machine
	// confirms its own value before turning this on.
	IceVisionEnabled bool `json:"ice_vision_enabled,omitempty"`
	// The measurement's pixel geometry. Every one of these is a raw pixel
	// coordinate at the camera's configured resolution — reconfigure the camera
	// to a different frame size and they all silently mean something else.
	// IceStopRowPx is the row the ice surface has to reach; the band scanned is
	// derived from it, never configured above it.
	IceStopRowPx      int     `json:"ice_stop_row_px,omitempty"`
	IceContrastWindow int     `json:"ice_contrast_window,omitempty"`
	IceMinContrast    float64 `json:"ice_min_contrast,omitempty"`
	IceROIX0          int     `json:"ice_roi_x0,omitempty"`
	IceROIX1          int     `json:"ice_roi_x1,omitempty"`
	IceROIY1          int     `json:"ice_roi_y1,omitempty"`
	// The brightness shadow: a second read of the same frame by absolute
	// brightness, logged beside the contrast step and never acted on.
	// IceBrightnessThresh is the row-mean cutoff; unset, the shadow is off, and
	// it deliberately has no default because an absolute cutoff is the one value
	// that does not survive a change in lighting. IceBrightRun is how many
	// consecutive rows must clear it.
	IceBrightnessThresh float64 `json:"ice_brightness_thresh,omitempty"`
	IceBrightRun        int     `json:"ice_bright_run,omitempty"`
	// Dispense loop timing. IceDispenseMaxSec is the ceiling that ends a
	// dispense the measurement never stopped; IceDispenseMinSec holds the pin
	// open before any reading counts, since ice takes seconds to arrive.
	// IceAfterFirstSeenMaxSec is the second ceiling, measured from the first
	// sighting instead of from the pin opening: the absolute one has to clear a
	// whole fill, so only this one is tight enough to bound the overflow when ice
	// is flowing but its surface is never confirmed past the stop row.
	IceDispenseMaxSec       float64 `json:"ice_dispense_max_sec,omitempty"`
	IceDispenseMinSec       float64 `json:"ice_dispense_min_sec,omitempty"`
	IceAfterFirstSeenMaxSec float64 `json:"ice_after_first_seen_max_sec,omitempty"`
	IceCheckIntervalSec     float64 `json:"ice_check_interval_sec,omitempty"`

	// CanServeIcedLatte enables the iced_latte drink: the iced-coffee flow plus
	// a fridge trip for milk (coffee/milk.go). It builds on can_serve_iced — the
	// glass, the ice and the staging area all come from there — and on the
	// fridge-door sweep, so both must be configured alongside it.
	CanServeIcedLatte bool `json:"can_serve_iced_latte,omitempty"`
	// MilkPourSec is how long the bottle is held tilted over the glass: the knob
	// that sets how much milk a latte gets.
	MilkPourSec float64 `json:"milk_pour_sec,omitempty"`

	// Optional Slack notifier (viam:notifications:slack generic service). When
	// set, the coffee service sends a best-effort Slack message via DoCommand
	// for every non-successful order attempt — genuine faults and operator
	// cancels alike. Unset disables notifications.
	SlackNotifierName string `json:"slack_notifier_name,omitempty"`

	// CustomerDetectorName: customer-detector that completed orders are credited
	// to, for "the usual". Unset disables recording.
	CustomerDetectorName string `json:"customer_detector_name,omitempty"`

	// CRMName: viam:beanjamin:crm service credited a loyalty point for every
	// completed drink whose order carries a customer_email. Unset disables it.
	CRMName string `json:"crm_name,omitempty"`

	// ServingSlotDisplays names one viam:character-lcd display (generic
	// component) per serving-area slot, in slot order: entry i shows the
	// customer and drink placed in slot i (slot_displays.go). Unset disables it.
	ServingSlotDisplays []string `json:"serving_slot_displays,omitempty"`

	// DeliveryHeartbeatTimeoutSec is how long the latest delivery-cart
	// heartbeat stays valid. A delivery prepare_order is refused when no
	// heartbeat has arrived within this window, or the latest heartbeat's
	// state is anything other than "running". Pickup orders are unaffected.
	// Defaults to 60 seconds.
	DeliveryHeartbeatTimeoutSec float64 `json:"delivery_heartbeat_timeout_sec,omitempty"`

	// Direct-to-cart placement. With both names set, a delivery order's drink
	// goes into a slot of the docked cart instead of the serving shelf: the arm
	// visits each pose on the observe switch until the slots detector sees an
	// AprilTag, then lowers the drink into the hole beside the closest one. The
	// drink falls back to the shelf when the cart has not docked within
	// delivery_cart_wait_sec, no tag is seen, or the slot cannot be planned.
	DeliveryCartObservePoseSwitcherName string `json:"delivery_cart_observe_pose_switcher_name,omitempty"`
	DeliverySlotsVisionServiceName      string `json:"delivery_slots_vision_service_name,omitempty"`
	// DeliverySlotTagOffsetMm is the hole's distance from its tag along the
	// tag's own +Y axis; negative points the other way. Defaults to 75.
	DeliverySlotTagOffsetMm float64 `json:"delivery_slot_tag_offset_mm,omitempty"`
	// DeliverySlotApproachRelativePose and DeliverySlotReleaseRelativePose are
	// poses of the held container (the held-item frame) relative to the slot
	// point: the drink is carried to the approach pose, lowered in a straight
	// line to the release pose, and released. Their z is the height of the
	// container's bottom above the slot point, so a cup and a taller glass land
	// at the same level, and their orientation is the container's: o_z 1 keeps
	// it upright and theta is the heading the gripper points in (0 = world +X,
	// 90 = world +Y). Both are required with direct-to-cart placement.
	DeliverySlotApproachRelativePose *RelativePose `json:"delivery_slot_approach_relative_pose,omitempty"`
	DeliverySlotReleaseRelativePose  *RelativePose `json:"delivery_slot_release_relative_pose,omitempty"`
	// DeliveryCartWaitSec is how long a ready drink waits for the cart to dock
	// before going to the shelf. Defaults to 30.
	DeliveryCartWaitSec float64 `json:"delivery_cart_wait_sec,omitempty"`
	// DeliverySlotSearchSec is how long the observe poses are retried for a tag
	// once the order is reported ready, while the cart extends its tray.
	// Defaults to 20.
	DeliverySlotSearchSec float64 `json:"delivery_slot_search_sec,omitempty"`

	// Conversational, when true, makes the coffee service speak its own
	// status-narrating lines through speech_service_name — initial
	// greetings, almost-ready prompts, order confirmations, rejection
	// quips, etc. When false (the default), the service stays silent
	// except for the drink-ready announcement at cup handoff, leaving
	// everything else for an external orchestrator (e.g. voice-command)
	// to handle.
	Conversational bool `json:"conversational,omitempty"`

	// Vision-driven cup pickup
	// The fields below configure that pipeline and are required.
	CupVisionServiceName          string        `json:"cup_vision_service_name,omitempty"`
	SrcCameraName                 string        `json:"src_camera_name,omitempty"`
	CupApproachRelativePose       *RelativePose `json:"cup_approach_relative_pose,omitempty"`
	CupGrabRelativePose           *RelativePose `json:"cup_grab_relative_pose,omitempty"`
	CameraObservePoseSwitcherName string        `json:"camera_observe_pose_switcher_name,omitempty"`
	// CupPickupMaxAttempts caps how many full observe-and-grab attempts
	// pickCupDynamic will make per order. Each attempt re-detects, then
	// walks the candidate list (closest first), falling through to the
	// next candidate on planning failures. Defaults to 3.
	CupPickupMaxAttempts int `json:"cup_pickup_max_attempts,omitempty"`
	// CupDimensions is the known cup diameter/height the held cup is modeled
	// from (see ContainerDimensions). Required.
	CupDimensions *ContainerDimensions `json:"cup_dimensions,omitempty"`

	// Glass pickup (iced coffee) mirrors cup pickup but with its own vision
	// service and observe-pose switch, tuned for the taller iced-coffee glass.
	// These fields are required when can_serve_iced is set.
	GlassVisionServiceName       string        `json:"glass_vision_service_name,omitempty"`
	GlassObservePoseSwitcherName string        `json:"glass_observe_pose_switcher_name,omitempty"`
	GlassApproachRelativePose    *RelativePose `json:"glass_approach_relative_pose,omitempty"`
	GlassGrabRelativePose        *RelativePose `json:"glass_grab_relative_pose,omitempty"`
	// GlassDimensions is the known glass diameter/height the held glass is
	// modeled from (see ContainerDimensions). Required when can_serve_iced is set.
	GlassDimensions *ContainerDimensions `json:"glass_dimensions,omitempty"`

	// Mug drinks (Americano, hot water) are served in a mug the arm fetches by
	// its own vision pipeline, mirroring the glass. All required when
	// can_serve_mug_drinks is set except the two serving offsets.
	CanServeMugDrinks          bool                 `json:"can_serve_mug_drinks,omitempty"`
	MugVisionServiceName       string               `json:"mug_vision_service_name,omitempty"`
	MugObservePoseSwitcherName string               `json:"mug_observe_pose_switcher_name,omitempty"`
	MugApproachRelativePose    *RelativePose        `json:"mug_approach_relative_pose,omitempty"`
	MugGrabRelativePose        *RelativePose        `json:"mug_grab_relative_pose,omitempty"`
	MugDimensions              *ContainerDimensions `json:"mug_dimensions,omitempty"`
	// MugHandleDimensions is the known handle box (see HandleDimensions).
	MugHandleDimensions *HandleDimensions `json:"mug_handle_dimensions,omitempty"`
	// MugPickupLiftMm is how far the pickup lifts a grabbed mug straight up
	// before backing out of the mug area. Defaults to defaultMugPickupLiftMm.
	MugPickupLiftMm float64 `json:"mug_pickup_lift_mm,omitempty"`

	// Pour offsets from the center of the staged glass's rim, resolved against
	// the staged glass in the frame system (glass_relative_poses.go). The
	// espresso pair is required when can_serve_iced is set, the milk pair when
	// can_serve_iced_latte is set.
	PourApproachRelativePose     *RelativePose `json:"pour_approach_relative_pose,omitempty"`
	PourRelativePose             *RelativePose `json:"pour_relative_pose,omitempty"`
	MilkPourApproachRelativePose *RelativePose `json:"milk_pour_approach_relative_pose,omitempty"`
	MilkPourRelativePose         *RelativePose `json:"milk_pour_relative_pose,omitempty"`

	// MilkBottleDimensions is the known bottle diameter/height the held bottle is
	// modeled from (see ContainerDimensions), standing on the surface beneath the
	// grip point (milkBottleBox). Shared by every milk. Required when can_serve_iced_latte is set.
	MilkBottleDimensions *ContainerDimensions `json:"milk_bottle_dimensions,omitempty"`
	// MilkOptions lists the milk bottles in the fridge and the spot each stands
	// at; the arm fetches and returns each bottle at its spot's poses. The first
	// is the default for an iced latte that names no milk. Required when
	// can_serve_iced_latte is set.
	MilkOptions []MilkOption `json:"milk_options,omitempty"`

	// SpiceOptions lists the spice shakers on the spice rack and the spot each
	// stands at; an iced latte may be ordered with a dash of one, shaken over
	// the finished drink (coffee/spice.go). Optional: with none listed, no
	// spice is offered. Requires can_serve_iced_latte.
	SpiceOptions []SpiceOption `json:"spice_options,omitempty"`
	// SpiceShakerDimensions is the known shaker diameter/height the held shaker
	// is modeled from, standing on the surface beneath the grip point. Shared by
	// every spice. Required when spice_options is set.
	SpiceShakerDimensions *ContainerDimensions `json:"spice_shaker_dimensions,omitempty"`
	// SpiceShakeApproachRelativePose (the shaker upright above the glass) and
	// SpiceShakeRelativePose (tilted, holes down over the glass) are offsets
	// from the center of the staged glass's rim, like the milk pour pair.
	// Required when spice_options is set.
	SpiceShakeApproachRelativePose *RelativePose `json:"spice_shake_approach_relative_pose,omitempty"`
	SpiceShakeRelativePose         *RelativePose `json:"spice_shake_relative_pose,omitempty"`
	// SpicePourCount is how many times the shaker is tipped over the glass and
	// righted again: the knob that sets how big the dash is. Defaults to 3.
	SpicePourCount int `json:"spice_pour_count,omitempty"`

	// Serving placement offsets are composed onto the serving-area slot anchor
	// when releasing a finished drink onto the served shelf. The same offsets
	// are used for both the hot cup and the iced glass. The approach and grab
	// are required; the retreat, where the gripper backs out to after the
	// release, is optional and defaults to the approach pose.
	ServingApproachRelativePose *RelativePose `json:"serving_approach_relative_pose,omitempty"`
	ServingGrabRelativePose     *RelativePose `json:"serving_grab_relative_pose,omitempty"`
	ServingRetreatRelativePose  *RelativePose `json:"serving_retreat_relative_pose,omitempty"`

	InputRangeOverride map[string]map[string]JointLimitDegs `json:"input_range_override,omitempty"`

	// FakeMode skips AllowedCollision entries that reference gripper
	// sub-geometries (e.g. "gripper:claws") which only exist on the real
	// ufactory gripper. Set true on fake-hardware test machines; leave
	// unset on the real bot.
	FakeMode bool `json:"fake_mode,omitempty"`

	// MaxBatchSize caps how many drinks a single prepare_order call may
	// enqueue via the optional "count" field. Protects the queue from a
	// runaway voice command ("a hundred lattes") and from an LLM
	// hallucinating a huge count. Defaults to 10 when unset or non-positive.
	MaxBatchSize int `json:"max_batch_size,omitempty"`

	// Fridge-door open (coffee/door.go): swing angle, per-step θ increment, and
	// the frame the gripper aims at / tracks / is allowed to touch (the handle
	// ball; its center is the grasp target). The door obstacle frame itself is a
	// fixed constant in door.go.
	DoorOpenAngleDegs       float64 `json:"door_open_angle_degs,omitempty"`
	DoorPivotDegreesPerStep float64 `json:"door_pivot_degrees_per_step,omitempty"`
	DoorGraspFrameName      string  `json:"door_grasp_frame_name,omitempty"`

	// DoorApproachRelativePose is a RelativePose offset composed onto the grasp
	// frame's center to produce the pre-grasp standoff (like
	// cup_approach_relative_pose onto a detected cup centroid — see
	// geom.PoseRelativeTo), but resolved against the live grasp frame. Its
	// orientation is the base grasp orientation, which DoorGraspYawRatio then
	// yaws through the swing. Required to run open_door.
	DoorApproachRelativePose *RelativePose `json:"door_approach_relative_pose,omitempty"`

	// KeepAlive, when set, runs the idle-purge loop (keepalive.go) that holds the
	// machine's 1 CUP button periodically so it never falls out of brew
	// temperature. Requires HasSeparateBrewButtons. Unset disables it.
	KeepAlive *KeepAlive `json:"keepalive,omitempty"`

	// DoorGraspYawRatio turns the grasp orientation about world Z by ratio x
	// theta as the door swings; see defaultDoorGraspYawRatio. A pointer because
	// 0 and negatives are real settings, not "unset".
	DoorGraspYawRatio *float64 `json:"door_grasp_yaw_ratio,omitempty"`

	// Hot water lever (coffee/hot_water.go): the grip point's pose relative to
	// the `hot-water-lever` frame with the lever closed, i.e. where the claws
	// close on it. That frame's origin sits on the dial axis with its local Z
	// along the axis, pointing the way that opens the valve. Setting it enables
	// the open_hot_water and close_hot_water actions.
	HotWaterLeverGripRelativePose *RelativePose `json:"hot_water_lever_grip_relative_pose,omitempty"`
	// HotWaterOpenDegs is how far open_hot_water turns the lever. Defaults to
	// defaultHotWaterOpenDegs.
	HotWaterOpenDegs float64 `json:"hot_water_open_degs,omitempty"`
	// HotWaterPourSec is how long a hot_water order holds the valve open.
	// Defaults to defaultHotWaterPourSec.
	HotWaterPourSec float64 `json:"hot_water_pour_sec,omitempty"`
	// AmericanoHotWaterPourSec is how long an americano's top-up holds the valve
	// open. Defaults to defaultAmericanoHotWaterPourSec.
	AmericanoHotWaterPourSec float64 `json:"americano_hot_water_pour_sec,omitempty"`
}

// orDefault returns v when it is positive, otherwise def. It backs the
// "configured tunable or default constant" pattern used by the numeric getters.
func orDefault[T ~int | ~float64](v, def T) T {
	if v > 0 {
		return v
	}
	return def
}

// RelativePose is a 6-DoF offset (translation in millimeters + orientation as
// OrientationVectorDegrees) composed onto a runtime point. Used for
// cup_approach_relative_pose and cup_grab_relative_pose under dynamic cup
// pickup, where the offset is applied to the detected cup centroid rather
// than being a world-frame pose. Kept here (not on the pose switch) so that
// switch-aware tooling (e.g. the test card) doesn't try to drive the arm to
// these as if they were world-frame goals. If a similar offset concept turns
// up in another model later, this can move to a shared package.
type RelativePose struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Z     float64 `json:"z"`
	OX    float64 `json:"o_x"`
	OY    float64 `json:"o_y"`
	OZ    float64 `json:"o_z"`
	Theta float64 `json:"theta"`
}

// mugRelativePoseZToleranceMm is how far mug_approach_relative_pose.z may be
// from mug_grab_relative_pose.z: the move between them must stay level.
const mugRelativePoseZToleranceMm = 0.5

// relativePoseToSpatial converts a Config RelativePose into a spatialmath.Pose
// suitable for geom.PoseRelativeTo. Translation is millimeters; orientation is
// OrientationVectorDegrees.
func relativePoseToSpatial(r *RelativePose) spatialmath.Pose {
	return spatialmath.NewPose(
		r3.Vector{X: r.X, Y: r.Y, Z: r.Z},
		&spatialmath.OrientationVectorDegrees{OX: r.OX, OY: r.OY, OZ: r.OZ, Theta: r.Theta},
	)
}

// ContainerDimensions is the operator-supplied size of a picked-up container
// (cup or glass), configured as cup_dimensions / glass_dimensions. It defines
// the held-item bounding box: width = depth = DiameterMm and height = HeightMm,
// centered on the grasp centroid (the point the gripper is sent to). The grasp
// centroid itself is unaffected — only the collision/visualization geometry
// comes from here. Round containers (cups/glasses) are well approximated by a
// square-footprint box of the rim diameter, and a known size centered on the
// grasp point avoids a partially-observed point cloud under-reading or skewing
// the box. Every container the arm carries is tracked as a held item
// (held_geometry.go), so these dimensions are required.
type ContainerDimensions struct {
	DiameterMm float64 `json:"diameter_mm"`
	HeightMm   float64 `json:"height_mm"`
}

// boxDims converts a diameter/height override into axis-aligned box extents:
// width and depth both equal the diameter (a square footprint approximating the
// round container), height equals the height.
func (d *ContainerDimensions) boxDims() r3.Vector {
	return r3.Vector{X: d.DiameterMm, Y: d.DiameterMm, Z: d.HeightMm}
}

// HandleDimensions is the known size of a mug's handle box: how far it sticks
// out from the body (depth) and its width along the body's wall.
type HandleDimensions struct {
	DepthMm float64 `json:"depth_mm"`
	WidthMm float64 `json:"width_mm"`
}

// validate checks a required HandleDimensions: present, with a positive depth
// and width. field is the JSON config key for error messages.
func (h *HandleDimensions) validate(path, field string) error {
	if h == nil {
		return resource.NewConfigValidationFieldRequiredError(path, field)
	}
	if h.DepthMm <= 0 {
		return fmt.Errorf("%s: %s.depth_mm must be > 0", path, field)
	}
	if h.WidthMm <= 0 {
		return fmt.Errorf("%s: %s.width_mm must be > 0", path, field)
	}
	return nil
}

// validate checks a required ContainerDimensions: it must be present, with a
// positive diameter and height. field is the JSON config key for error messages.
func (d *ContainerDimensions) validate(path, field string) error {
	if d == nil {
		return resource.NewConfigValidationFieldRequiredError(path, field)
	}
	if d.DiameterMm <= 0 {
		return fmt.Errorf("%s: %s.diameter_mm must be > 0", path, field)
	}
	if d.HeightMm <= 0 {
		return fmt.Errorf("%s: %s.height_mm must be > 0", path, field)
	}
	return nil
}

// SpotOption is one container the arm fetches from a fixed spot by name: a milk
// bottle in the fridge (milk_options) or a spice shaker on the rack
// (spice_options).
type SpotOption struct {
	// Name is what prepare_order asks for it by, e.g. "oat" or "cinnamon".
	Name string `json:"name"`
	// Spot is where the container stands, e.g. "left". Its poses on the claws
	// switch are named after the spot, not the content — milk_<spot>_approach
	// and milk_<spot>_grab, or spice_<spot>_approach and spice_<spot>_grab — so
	// renaming a milk or spice or moving it to another spot is a config change,
	// with no poses to re-teach.
	Spot string `json:"spot"`
}

// MilkOption is one milk in the fridge (an entry in milk_options).
type MilkOption = SpotOption

// SpiceOption is one spice shaker on the rack (an entry in spice_options).
type SpiceOption = SpotOption

// spotOptionNames returns the names in opts, in config order.
func spotOptionNames(opts []SpotOption) []string {
	names := make([]string, len(opts))
	for i, o := range opts {
		names[i] = o.Name
	}
	return names
}

// milkNames returns the names in milk_options, the default first.
func (c *Config) milkNames() []string { return spotOptionNames(c.MilkOptions) }

// spiceNames returns the names in spice_options, in config order.
func (c *Config) spiceNames() []string { return spotOptionNames(c.SpiceOptions) }

// validateMilkOptions checks milk_options: at least one milk, each a valid
// spot option (validateSpotOptions).
func validateMilkOptions(path string, milks []MilkOption) error {
	if len(milks) == 0 {
		return resource.NewConfigValidationFieldRequiredError(path, "milk_options")
	}
	return validateSpotOptions(path, "milk_options", milks, milkApproachPose, clawPoseMilkPourApproach, clawPoseMilkPour)
}

// validateSpotOptions checks a list of spot options: every name and spot given
// once, in lowercase letters, digits and underscores — the spot is spliced
// into pose names (approachPose) and the name is sent by clients. Two
// containers can't share a spot, and no spot may name its approach pose after
// one of the reserved glass-relative poses (e.g. a milk spot "pour" would send
// the fetch to milk_pour_approach, over the glass, instead of the fridge).
func validateSpotOptions(path, field string, opts []SpotOption, approachPose func(spot string) string, reserved ...string) error {
	names := make(map[string]bool, len(opts))
	spots := make(map[string]bool, len(opts))
	for _, o := range opts {
		for _, f := range []struct {
			key, value string
			seen       map[string]bool
		}{{"name", o.Name, names}, {"spot", o.Spot, spots}} {
			if !milkIDPattern.MatchString(f.value) {
				return fmt.Errorf("%s: %s %s %q must be lowercase letters, digits and underscores", path, field, f.key, f.value)
			}
			if f.seen[f.value] {
				return fmt.Errorf("%s: %s lists %s %q twice", path, field, f.key, f.value)
			}
			f.seen[f.value] = true
		}
		if p := approachPose(o.Spot); slices.Contains(reserved, p) {
			return fmt.Errorf("%s: %s spot %q is reserved: its pose %q is a pose over the glass", path, field, o.Spot, p)
		}
	}
	return nil
}

var milkIDPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// BeanOption is one grinder's beans besides the regular ones (an entry in
// bean_options).
type BeanOption struct {
	// Name identifies the beans, e.g. "decaf" or "light_roast". The grinder's
	// poses on the filter switch are named after it — <name>_grinder_approach
	// and <name>_grinder_activate — and so is its button shield frame, with
	// hyphens for underscores: <name>-grinder-button-shield.
	Name string `json:"name"`
}

// validateBeanOptions checks bean_options: every name a usable id, none twice,
// and none the regular beans, which every machine grinds without being listed.
func validateBeanOptions(path string, beans []BeanOption) error {
	seen := make(map[string]bool, len(beans))
	for _, b := range beans {
		if !milkIDPattern.MatchString(b.Name) {
			return fmt.Errorf("%s: bean_options name %q must be lowercase letters, digits and underscores", path, b.Name)
		}
		if b.Name == order.BeansRegular {
			return fmt.Errorf("%s: bean_options must not list %q: the regular beans are always served", path, b.Name)
		}
		if seen[b.Name] {
			return fmt.Errorf("%s: bean_options lists %q twice", path, b.Name)
		}
		seen[b.Name] = true
	}
	return nil
}

// beanNames returns the bean_options names, in config order, plus decaf when
// only the deprecated can_serve_decaf asks for it.
func (cfg *Config) beanNames() []string {
	names := make([]string, 0, len(cfg.BeanOptions)+1)
	for _, b := range cfg.BeanOptions {
		names = append(names, b.Name)
	}
	if cfg.CanServeDecaf && !slices.Contains(names, beansDecaf) {
		names = append(names, beansDecaf)
	}
	return names
}

// beansDecaf is the bean_options name the deprecated can_serve_decaf stands for.
const beansDecaf = "decaf"

// validatePourPair checks a required staged-glass-relative pour pair
// (<name>_approach_relative_pose / <name>_relative_pose): both must be present.
// They may sit at different offsets — the tilt between them translates as it
// rotates (executePivot).
func validatePourPair(path, name string, approach, pour *RelativePose) error {
	approachField, pourField := name+"_approach_relative_pose", name+"_relative_pose"
	return requireFields(path, approachField, approach, pourField, pour)
}

// requireFields returns a field-required error for the first empty value in
// pairs, which alternate config key and value. It keeps Validate's long runs of
// presence checks readable as the lists of field names they really are.
func requireFields(path string, pairs ...any) error {
	for i := 0; i < len(pairs); i += 2 {
		field := pairs[i].(string)
		switch v := pairs[i+1].(type) {
		case string:
			if v == "" {
				return resource.NewConfigValidationFieldRequiredError(path, field)
			}
		case *RelativePose:
			if v == nil {
				return resource.NewConfigValidationFieldRequiredError(path, field)
			}
		default:
			return fmt.Errorf("%s: requireFields: unsupported type %T for %q", path, v, field)
		}
	}
	return nil
}

// Validate checks the required fields and any feature-gated requirements (e.g.
// can_serve_iced needs the ice board and glass vision pipeline), and returns the
// required and optional dependency names derived from the configured resources.
func (cfg *Config) Validate(path string) ([]string, []string, error) {
	if err := requireFields(path,
		"pose_switcher_name", cfg.PoseSwitcherName,
		"claws_pose_switcher_name", cfg.ClawsPoseSwitcherName,
		"arm_name", cfg.ArmName,
		"gripper_name", cfg.GripperName,
		// Cup pickup is always vision-driven, so its pipeline is required too.
		"cup_vision_service_name", cfg.CupVisionServiceName,
		"src_camera_name", cfg.SrcCameraName,
		"camera_observe_pose_switcher_name", cfg.CameraObservePoseSwitcherName,
		"cup_approach_relative_pose", cfg.CupApproachRelativePose,
		"cup_grab_relative_pose", cfg.CupGrabRelativePose,
		"serving_approach_relative_pose", cfg.ServingApproachRelativePose,
		"serving_grab_relative_pose", cfg.ServingGrabRelativePose,
		"coffee_locked_final_grip_relative_pose", cfg.CoffeeLockedFinalGripRelativePose,
		"filter_released_grip_relative_pose", cfg.FilterReleasedGripRelativePose,
	); err != nil {
		return nil, nil, err
	}
	if cfg.CupPickupMaxAttempts < 0 {
		return nil, nil, fmt.Errorf("%s: cup_pickup_max_attempts must be >= 0", path)
	}
	if cfg.ButtonPressHoldSec < 0 {
		return nil, nil, fmt.Errorf("%s: button_press_hold_sec must be >= 0", path)
	}
	if cfg.DeliveryHeartbeatTimeoutSec < 0 {
		return nil, nil, fmt.Errorf("%s: delivery_heartbeat_timeout_sec must be >= 0", path)
	}
	if err := validateDeliverySlots(cfg, path); err != nil {
		return nil, nil, err
	}
	// The picked-up cup is always tracked as a held item, and its geometry is
	// modeled from these dimensions, so they must be configured.
	if err := cfg.CupDimensions.validate(path, "cup_dimensions"); err != nil {
		return nil, nil, err
	}

	reqDeps := []string{cfg.PoseSwitcherName, cfg.ClawsPoseSwitcherName, framesystem.PublicServiceName.String(), arm.Named(cfg.ArmName).String(), gripper.Named(cfg.GripperName).String()}

	var optDeps []string
	for _, dep := range []struct {
		name  string
		named func(string) resource.Name
	}{
		{cfg.SpeechServiceName, generic.Named},
		{cfg.OrderSensorName, sensor.Named},
		{cfg.IssueSensorName, sensor.Named},
		{cfg.UsageSensorName, sensor.Named},
		{cfg.CamStorageMuxName, generic.Named},
		{cfg.SlackNotifierName, generic.Named},
		{cfg.CustomerDetectorName, generic.Named},
		{cfg.CRMName, generic.Named},
	} {
		if dep.name != "" {
			optDeps = append(optDeps, dep.named(dep.name).String())
		}
	}
	for i, name := range cfg.ServingSlotDisplays {
		if name == "" {
			return nil, nil, fmt.Errorf("%s: serving_slot_displays[%d] is empty", path, i)
		}
		optDeps = append(optDeps, genericcomponent.Named(name).String())
	}
	reqDeps = append(reqDeps,
		vision.Named(cfg.CupVisionServiceName).String(),
		camera.Named(cfg.SrcCameraName).String(),
		cfg.CameraObservePoseSwitcherName,
	)

	if cfg.DeliverySlotsVisionServiceName != "" {
		reqDeps = append(reqDeps,
			vision.Named(cfg.DeliverySlotsVisionServiceName).String(),
			cfg.DeliveryCartObservePoseSwitcherName,
		)
	}

	// Not gated on can_serve_iced: pulse_ice_pin is an execute_action on every
	// machine, so ice_vision_enabled is reachable — and a band that scans nothing
	// would then ride every dispense to its ceiling with nothing in the logs.
	if err := validateIceVision(cfg, path); err != nil {
		return nil, nil, err
	}

	if cfg.CanServeIced {
		// The glass is fetched by its own vision pipeline, reusing the cup camera.
		if err := requireFields(path,
			"ice_board_name", cfg.IceDispenseBoardName,
			"ice_pin_name", cfg.IceDispensePinName,
			"glass_vision_service_name", cfg.GlassVisionServiceName,
			"glass_observe_pose_switcher_name", cfg.GlassObservePoseSwitcherName,
			"glass_approach_relative_pose", cfg.GlassApproachRelativePose,
			"glass_grab_relative_pose", cfg.GlassGrabRelativePose,
		); err != nil {
			return nil, nil, err
		}
		if err := cfg.GlassDimensions.validate(path, "glass_dimensions"); err != nil {
			return nil, nil, err
		}
		if err := validatePourPair(path, "pour", cfg.PourApproachRelativePose, cfg.PourRelativePose); err != nil {
			return nil, nil, err
		}
		reqDeps = append(reqDeps,
			vision.Named(cfg.GlassVisionServiceName).String(),
			cfg.GlassObservePoseSwitcherName,
		)
	}

	if cfg.CanServeMugDrinks {
		// The mug is fetched by its own vision pipeline, reusing the cup camera.
		if err := requireFields(path,
			"mug_vision_service_name", cfg.MugVisionServiceName,
			"mug_observe_pose_switcher_name", cfg.MugObservePoseSwitcherName,
			"mug_approach_relative_pose", cfg.MugApproachRelativePose,
			"mug_grab_relative_pose", cfg.MugGrabRelativePose,
			// The arm adds the hot water by turning the valve's lever.
			"hot_water_lever_grip_relative_pose", cfg.HotWaterLeverGripRelativePose,
		); err != nil {
			return nil, nil, err
		}
		// The approach and the grab must be level with each other: the jaws move
		// between them open, and any rise or fall could catch the mug's handle.
		if d := math.Abs(cfg.MugApproachRelativePose.Z - cfg.MugGrabRelativePose.Z); d > mugRelativePoseZToleranceMm {
			return nil, nil, fmt.Errorf("%s: mug_approach_relative_pose.z (%.1f) must equal mug_grab_relative_pose.z (%.1f) within %.1f mm: the open jaws move straight between them and must not catch the mug's handle",
				path, cfg.MugApproachRelativePose.Z, cfg.MugGrabRelativePose.Z, mugRelativePoseZToleranceMm)
		}
		if cfg.MugPickupLiftMm < 0 {
			return nil, nil, fmt.Errorf("%s: mug_pickup_lift_mm must be >= 0", path)
		}
		// The shelf retreat leaves the released mug with the jaws open, so it
		// must be level with the drop for the same reason.
		if grab, retreat := cfg.ServingGrabRelativePose, cfg.ServingRetreatRelativePose; retreat == nil {
			if d := math.Abs(cfg.ServingApproachRelativePose.Z - grab.Z); d > mugRelativePoseZToleranceMm {
				return nil, nil, fmt.Errorf("%s: a mug's shelf retreat must stay level with its drop: set serving_retreat_relative_pose with z equal to serving_grab_relative_pose.z (%.1f)",
					path, grab.Z)
			}
		} else if d := math.Abs(retreat.Z - grab.Z); d > mugRelativePoseZToleranceMm {
			return nil, nil, fmt.Errorf("%s: serving_retreat_relative_pose.z (%.1f) must equal serving_grab_relative_pose.z (%.1f) within %.1f mm: the open jaws leave the released mug and must not catch its handle",
				path, retreat.Z, grab.Z, mugRelativePoseZToleranceMm)
		}
		if err := cfg.MugDimensions.validate(path, "mug_dimensions"); err != nil {
			return nil, nil, err
		}
		if err := cfg.MugHandleDimensions.validate(path, "mug_handle_dimensions"); err != nil {
			return nil, nil, err
		}
		reqDeps = append(reqDeps,
			vision.Named(cfg.MugVisionServiceName).String(),
			cfg.MugObservePoseSwitcherName,
		)
	}

	if cfg.CanServeIcedLatte {
		// The milk path is the iced flow plus a fridge trip, so it inherits every
		// iced requirement rather than restating them, and additionally needs the
		// handle offset open_door resolves the fridge grasp against.
		if !cfg.CanServeIced {
			return nil, nil, fmt.Errorf("%s: can_serve_iced_latte requires can_serve_iced (the latte is served in the iced glass, over ice)", path)
		}
		if cfg.DoorApproachRelativePose == nil {
			return nil, nil, fmt.Errorf("%s: can_serve_iced_latte requires door_approach_relative_pose (the milk is fetched from behind the fridge door)", path)
		}
		if err := cfg.MilkBottleDimensions.validate(path, "milk_bottle_dimensions"); err != nil {
			return nil, nil, err
		}
		if err := validatePourPair(path, "milk_pour", cfg.MilkPourApproachRelativePose, cfg.MilkPourRelativePose); err != nil {
			return nil, nil, err
		}
		if err := validateMilkOptions(path, cfg.MilkOptions); err != nil {
			return nil, nil, err
		}
	}

	if len(cfg.SpiceOptions) > 0 {
		// The dash is shaken over the iced latte's staged glass, the only drink
		// that takes one.
		if !cfg.CanServeIcedLatte {
			return nil, nil, fmt.Errorf("%s: spice_options requires can_serve_iced_latte (a dash of spice is only offered on the iced latte)", path)
		}
		if err := cfg.SpiceShakerDimensions.validate(path, "spice_shaker_dimensions"); err != nil {
			return nil, nil, err
		}
		if err := validatePourPair(path, "spice_shake", cfg.SpiceShakeApproachRelativePose, cfg.SpiceShakeRelativePose); err != nil {
			return nil, nil, err
		}
		if err := validateSpotOptions(path, "spice_options", cfg.SpiceOptions, spiceApproachPose,
			clawPoseSpiceShakeApproach, clawPoseSpiceShake); err != nil {
			return nil, nil, err
		}
		if cfg.SpicePourCount < 0 {
			return nil, nil, fmt.Errorf("%s: spice_pour_count must be >= 0", path)
		}
	}

	if cfg.IceDispenseBoardName != "" {
		optDeps = append(optDeps, board.Named(cfg.IceDispenseBoardName).String())
	}

	if cfg.HotWaterPourSec < 0 || cfg.HotWaterPourSec > maxHotWaterPourSec ||
		cfg.AmericanoHotWaterPourSec < 0 || cfg.AmericanoHotWaterPourSec > maxHotWaterPourSec {
		return nil, nil, fmt.Errorf("%s: hot_water_pour_sec and americano_hot_water_pour_sec must be between 0 and %v (the machine stops the pour itself after about 30 s)", path, maxHotWaterPourSec)
	}
	if cfg.HotWaterOpenDegs < 0 || cfg.HotWaterOpenDegs > 90 {
		return nil, nil, fmt.Errorf("%s: hot_water_open_degs must be between 0 and 90", path)
	}

	if err := validateKeepAlive(cfg, path); err != nil {
		return nil, nil, err
	}

	if err := validateBeanOptions(path, cfg.BeanOptions); err != nil {
		return nil, nil, err
	}

	return reqDeps, optDeps, nil
}

// validateDeliverySlots checks the direct-to-cart placement settings: the
// switch and detector come as a pair, and once set, the approach and release
// poses are required with the release below the approach.
func validateDeliverySlots(cfg *Config, path string) error {
	if (cfg.DeliveryCartObservePoseSwitcherName == "") != (cfg.DeliverySlotsVisionServiceName == "") {
		return fmt.Errorf("%s: delivery_cart_observe_pose_switcher_name and delivery_slots_vision_service_name must be set together", path)
	}
	for _, f := range []struct {
		name string
		v    float64
	}{
		{"delivery_cart_wait_sec", cfg.DeliveryCartWaitSec},
		{"delivery_slot_search_sec", cfg.DeliverySlotSearchSec},
	} {
		if f.v < 0 {
			return fmt.Errorf("%s: %s must be >= 0", path, f.name)
		}
	}
	if cfg.DeliverySlotsVisionServiceName == "" {
		return nil
	}
	if err := requireFields(path,
		"delivery_slot_approach_relative_pose", cfg.DeliverySlotApproachRelativePose,
		"delivery_slot_release_relative_pose", cfg.DeliverySlotReleaseRelativePose,
	); err != nil {
		return err
	}
	// Both offsets are in world axes from the slot, so the descent goes down
	// only if the release sits lower.
	if cfg.DeliverySlotReleaseRelativePose.Z >= cfg.DeliverySlotApproachRelativePose.Z {
		return fmt.Errorf("%s: delivery_slot_release_relative_pose.z (%.0f) must be below delivery_slot_approach_relative_pose.z (%.0f)",
			path, cfg.DeliverySlotReleaseRelativePose.Z, cfg.DeliverySlotApproachRelativePose.Z)
	}
	return nil
}
