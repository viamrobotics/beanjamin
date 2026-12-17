package coffee

import (
	"slices"
	"strings"
	"testing"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/services/vision"
)

func validBaseConfig() *Config {
	return &Config{
		PoseSwitcherName:                  "filter-switch",
		ClawsPoseSwitcherName:             "claws-switch",
		ArmName:                           "arm",
		GripperName:                       "gripper",
		CupVisionServiceName:              "vis",
		SrcCameraName:                     "cam",
		CameraObservePoseSwitcherName:     "observe-switch",
		CupApproachRelativePose:           &RelativePose{},
		CupGrabRelativePose:               &RelativePose{},
		ServingApproachRelativePose:       &RelativePose{},
		ServingGrabRelativePose:           &RelativePose{},
		CoffeeLockedFinalGripRelativePose: &RelativePose{OZ: 1},
		FilterReleasedGripRelativePose:    &RelativePose{OZ: 1},
		CupDimensions:                     &ContainerDimensions{DiameterMm: 80, HeightMm: 95},
	}
}

func validCanServeIcedConfig() *Config {
	cfg := validBaseConfig()
	cfg.CanServeIced = true
	cfg.IceStationBaseJointRangeDegs = &JointLimitDegs{MinDegs: -230, MaxDegs: -60}
	cfg.GlassVisionServiceName = "glass-vis"
	cfg.GlassObservePoseSwitcherName = "glass-observe-switch"
	cfg.GlassApproachRelativePose = &RelativePose{}
	cfg.GlassGrabRelativePose = &RelativePose{}
	cfg.GlassDimensions = &ContainerDimensions{DiameterMm: 70, HeightMm: 140}
	cfg.PourApproachRelativePose = &RelativePose{}
	cfg.PourRelativePose = &RelativePose{}
	return cfg
}

func validCanServeIcedLatteConfig() *Config {
	cfg := validCanServeIcedConfig()
	cfg.CanServeIcedLatte = true
	cfg.DoorApproachRelativePose = &RelativePose{}
	cfg.MilkOptions = testMilks
	cfg.MilkBottleDimensions = &ContainerDimensions{DiameterMm: 90, HeightMm: 250}
	cfg.MilkPourApproachRelativePose = &RelativePose{}
	cfg.MilkPourRelativePose = &RelativePose{}
	return cfg
}

func TestValidate_BaseConfig_Valid(t *testing.T) {
	cfg := validBaseConfig()
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidate_BeanOptions(t *testing.T) {
	cfg := validBaseConfig()
	cfg.BeanOptions = []BeanOption{{Name: "decaf"}, {Name: "light_roast"}}
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("decaf + light_roast should be valid, got %v", err)
	}
	for name, tc := range map[string]struct {
		beans   []BeanOption
		wantErr string
	}{
		"bad name":   {[]BeanOption{{Name: "Light Roast"}}, "lowercase"},
		"empty name": {[]BeanOption{{Name: ""}}, "lowercase"},
		"duplicate":  {[]BeanOption{{Name: "decaf"}, {Name: "decaf"}}, "twice"},
		"regular":    {[]BeanOption{{Name: "regular"}}, "always served"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validBaseConfig()
			cfg.BeanOptions = tc.beans
			if _, _, err := cfg.Validate(""); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestCanServeDecafReadsAsDecafBeans(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CanServeDecaf = true
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("can_serve_decaf should still validate, got %v", err)
	}
	if got := cfg.beanNames(); !slices.Equal(got, []string{"decaf"}) {
		t.Errorf("beanNames = %v, want [decaf]", got)
	}
	cfg.BeanOptions = []BeanOption{{Name: "light_roast"}}
	if got := cfg.beanNames(); !slices.Equal(got, []string{"light_roast", "decaf"}) {
		t.Errorf("beanNames = %v, want [light_roast decaf]", got)
	}
	cfg.BeanOptions = []BeanOption{{Name: "decaf"}}
	if got := cfg.beanNames(); !slices.Equal(got, []string{"decaf"}) {
		t.Errorf("beanNames = %v, want decaf once", got)
	}
	s := &beanjaminCoffee{cfg: &Config{CanServeDecaf: true}}
	if _, err := s.menu().ResolveBeans("decaf"); err != nil {
		t.Errorf("decaf should be orderable under can_serve_decaf: %v", err)
	}
	if !hasPose(s.requiredPoses(), "decaf_grinder_approach") {
		t.Error("can_serve_decaf should still require the decaf grinder poses")
	}
}

func TestValidate_RequiresCupVisionServiceName(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupVisionServiceName = ""
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_vision_service_name") {
		t.Fatalf("expected cup_vision_service_name required error, got %v", err)
	}
}

func TestValidate_RequiresSrcCameraName(t *testing.T) {
	cfg := validBaseConfig()
	cfg.SrcCameraName = ""
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "src_camera_name") {
		t.Fatalf("expected src_camera_name required error, got %v", err)
	}
}

func TestValidate_RequiresCameraObservePoseSwitcher(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CameraObservePoseSwitcherName = ""
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "camera_observe_pose_switcher_name") {
		t.Fatalf("expected camera_observe_pose_switcher_name required error, got %v", err)
	}
}

func TestValidate_RequiresCupApproachRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupApproachRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_approach_relative_pose") {
		t.Fatalf("expected cup_approach_relative_pose required error, got %v", err)
	}
}

func TestValidate_RequiresCupGrabRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupGrabRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_grab_relative_pose") {
		t.Fatalf("expected cup_grab_relative_pose required error, got %v", err)
	}
}

func TestValidate_RequiresServingApproachRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.ServingApproachRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "serving_approach_relative_pose") {
		t.Fatalf("expected serving_approach_relative_pose required error, got %v", err)
	}
}

func TestValidate_RequiresServingGrabRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.ServingGrabRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "serving_grab_relative_pose") {
		t.Fatalf("expected serving_grab_relative_pose required error, got %v", err)
	}
}

func TestValidate_RequiresFilterReleasedGripRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.FilterReleasedGripRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "filter_released_grip_relative_pose") {
		t.Fatalf("expected filter_released_grip_relative_pose required error, got %v", err)
	}
}

func TestValidate_RequiresCoffeeLockedFinalGripRelativePose(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CoffeeLockedFinalGripRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "coffee_locked_final_grip_relative_pose") {
		t.Fatalf("expected coffee_locked_final_grip_relative_pose required error, got %v", err)
	}
}

func TestValidate_RejectsNegativeMaxAttempts(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupPickupMaxAttempts = -1
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_pickup_max_attempts") {
		t.Fatalf("expected cup_pickup_max_attempts error, got %v", err)
	}
}

func TestValidate_RequiresCupDimensions(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupDimensions = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_dimensions") {
		t.Fatalf("expected cup_dimensions required error, got %v", err)
	}
}

func TestValidate_RejectsNonPositiveCupDiameter(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupDimensions = &ContainerDimensions{DiameterMm: 0, HeightMm: 95}
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_dimensions.diameter_mm") {
		t.Fatalf("expected cup_dimensions.diameter_mm error, got %v", err)
	}
}

func TestValidate_RejectsNonPositiveCupHeight(t *testing.T) {
	cfg := validBaseConfig()
	cfg.CupDimensions = &ContainerDimensions{DiameterMm: 80, HeightMm: -1}
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "cup_dimensions.height_mm") {
		t.Fatalf("expected cup_dimensions.height_mm error, got %v", err)
	}
}

func TestValidate_IgnoresGlassDimensionsWhenNotServingIced(t *testing.T) {
	cfg := validBaseConfig()
	cfg.GlassDimensions = nil
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidate_CanServeIced_RequiresGlassDimensions(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.GlassDimensions = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "glass_dimensions") {
		t.Fatalf("expected glass_dimensions required error, got %v", err)
	}
}

func TestValidate_CanServeIced_RejectsNonPositiveGlassDimensions(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.GlassDimensions = &ContainerDimensions{DiameterMm: 70, HeightMm: 0}
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "glass_dimensions.height_mm") {
		t.Fatalf("expected glass_dimensions.height_mm error, got %v", err)
	}
}

func TestValidate_CanServeIcedLatte_Valid(t *testing.T) {
	cfg := validCanServeIcedLatteConfig()
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidate_CanServeIcedLatte_RequiresCanServeIced(t *testing.T) {
	cfg := validCanServeIcedLatteConfig()
	cfg.CanServeIced = false
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "can_serve_iced") {
		t.Fatalf("expected can_serve_iced required error, got %v", err)
	}
}

func TestValidate_CanServeIcedLatte_RequiresDoorApproachRelativePose(t *testing.T) {
	cfg := validCanServeIcedLatteConfig()
	cfg.DoorApproachRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "door_approach_relative_pose") {
		t.Fatalf("expected door_approach_relative_pose required error, got %v", err)
	}
}

func TestValidate_CanServeIcedLatte_RequiresMilkFields(t *testing.T) {
	tests := []struct {
		field string
		clear func(*Config)
	}{
		{"milk_options", func(c *Config) { c.MilkOptions = nil }},
		{"milk_bottle_dimensions", func(c *Config) { c.MilkBottleDimensions = nil }},
		{"milk_bottle_dimensions.height_mm", func(c *Config) { c.MilkBottleDimensions = &ContainerDimensions{DiameterMm: 90} }},
		{"milk_pour_approach_relative_pose", func(c *Config) { c.MilkPourApproachRelativePose = nil }},
		{"milk_pour_relative_pose", func(c *Config) { c.MilkPourRelativePose = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			cfg := validCanServeIcedLatteConfig()
			tt.clear(cfg)
			_, _, err := cfg.Validate("")
			if err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("expected %s error, got %v", tt.field, err)
			}
		})
	}
}

func TestValidate_IgnoresMilkFieldsWhenNotServingLatte(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.MilkBottleDimensions = nil
	cfg.MilkOptions = nil
	cfg.MilkPourApproachRelativePose = nil
	cfg.MilkPourRelativePose = nil
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidate_AppendsCupDeps(t *testing.T) {
	cfg := validBaseConfig()
	req, _, err := cfg.Validate("")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	wantVis := vision.Named("vis").String()
	wantCam := camera.Named("cam").String()
	var sawVision, sawCamera, sawObserveSwitch bool
	for _, d := range req {
		if d == wantVis {
			sawVision = true
		}
		if d == wantCam {
			sawCamera = true
		}
		if d == "observe-switch" {
			sawObserveSwitch = true
		}
	}
	if !sawVision {
		t.Fatalf("expected vision dep in required deps, got %v", req)
	}
	if !sawCamera {
		t.Fatalf("expected camera dep in required deps, got %v", req)
	}
	if !sawObserveSwitch {
		t.Fatalf("expected cup observe switch dep in required deps, got %v", req)
	}
}

func TestValidate_CanServeIced_Valid(t *testing.T) {
	cfg := validCanServeIcedConfig()
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestValidate_CanServeIced_RequiresIceStationBaseRange(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.IceStationBaseJointRangeDegs = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "ice_station_base_joint_range_degs") {
		t.Fatalf("expected ice_station_base_joint_range_degs required error, got %v", err)
	}
}

func TestValidate_IceStationBaseRangeMustBeOneTurn(t *testing.T) {
	for name, r := range map[string]JointLimitDegs{
		"empty":     {MinDegs: -60, MaxDegs: -60},
		"inverted":  {MinDegs: -60, MaxDegs: -230},
		"full turn": {MinDegs: -270, MaxDegs: 90},
	} {
		cfg := validCanServeIcedConfig()
		cfg.IceStationBaseJointRangeDegs = &r
		if _, _, err := cfg.Validate(""); err == nil || !strings.Contains(err.Error(), "ice_station_base_joint_range_degs") {
			t.Errorf("%s range %v: err = %v, want it refused", name, r, err)
		}
		station := validBaseConfig()
		station.IceStationBaseJointRangeDegs = &r
		if _, _, err := station.Validate(""); err == nil || !strings.Contains(err.Error(), "ice_station_base_joint_range_degs") {
			t.Errorf("%s range %v without can_serve_iced: err = %v, want it refused", name, r, err)
		}
	}
}

func TestValidate_IceStationWithoutIcedDrinks(t *testing.T) {
	cfg := validBaseConfig()
	cfg.IceStationBaseJointRangeDegs = &JointLimitDegs{MinDegs: -230, MaxDegs: -60}
	if _, _, err := cfg.Validate(""); err != nil {
		t.Fatalf("the ice station alone (for testing its actions) was refused: %v", err)
	}
}

func TestValidate_IceDwellSecRange(t *testing.T) {
	for _, sec := range []float64{-1, maxIceDwellSec + 1} {
		cfg := validBaseConfig()
		cfg.IceDwellSec = sec
		if _, _, err := cfg.Validate(""); err == nil || !strings.Contains(err.Error(), "ice_dwell_sec") {
			t.Errorf("ice_dwell_sec %v: err = %v, want it refused", sec, err)
		}
	}
}

func TestValidate_CanServeIced_RequiresGlassVisionServiceName(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.GlassVisionServiceName = ""
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "glass_vision_service_name") {
		t.Fatalf("expected glass_vision_service_name required error, got %v", err)
	}
}

func TestValidate_CanServeIced_RequiresGlassObserveSwitcher(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.GlassObservePoseSwitcherName = ""
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "glass_observe_pose_switcher_name") {
		t.Fatalf("expected glass_observe_pose_switcher_name required error, got %v", err)
	}
}

func TestValidate_CanServeIced_RequiresGlassApproachRelativePose(t *testing.T) {
	cfg := validCanServeIcedConfig()
	cfg.GlassApproachRelativePose = nil
	_, _, err := cfg.Validate("")
	if err == nil || !strings.Contains(err.Error(), "glass_approach_relative_pose") {
		t.Fatalf("expected glass_approach_relative_pose required error, got %v", err)
	}
}

func TestValidate_CanServeIced_RequiresPourRelativePoses(t *testing.T) {
	for _, tt := range []struct {
		field string
		clear func(*Config)
	}{
		{"pour_approach_relative_pose", func(c *Config) { c.PourApproachRelativePose = nil }},
		{"pour_relative_pose", func(c *Config) { c.PourRelativePose = nil }},
	} {
		t.Run(tt.field, func(t *testing.T) {
			cfg := validCanServeIcedConfig()
			tt.clear(cfg)
			_, _, err := cfg.Validate("")
			if err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("expected %s required error, got %v", tt.field, err)
			}
		})
	}
}

func TestParseCupFlowCount(t *testing.T) {
	cases := []struct {
		name    string
		in      any
		want    int
		wantErr bool
	}{
		{"number", float64(5), 5, false},
		{"true means one", true, 1, false},
		{"zero rejected", float64(0), 0, true},
		{"negative rejected", float64(-2), 0, true},
		{"large count ok", float64(500), 500, false},
		{"wrong type rejected", "3", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCupFlowCount(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got count %d", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

var testMilks = []MilkOption{{Name: "whole", Spot: "left"}, {Name: "oat", Spot: "right"}}

func TestValidate_CanServeIcedLatte_RejectsBadMilkOptions(t *testing.T) {
	for _, milks := range [][]MilkOption{
		{},
		{{Name: "", Spot: "left"}},
		{{Name: "Oat", Spot: "left"}},
		{{Name: "oat", Spot: "top shelf"}},
		{{Name: "oat", Spot: ""}},
		{{Name: "oat", Spot: "left"}, {Name: "oat", Spot: "right"}},
		{{Name: "whole", Spot: "left"}, {Name: "oat", Spot: "left"}},
		{{Name: "oat", Spot: "pour"}}, // milk_pour_approach is the pour pose
	} {
		cfg := validCanServeIcedLatteConfig()
		cfg.MilkOptions = milks
		if _, _, err := cfg.Validate(""); err == nil || !strings.Contains(err.Error(), "milk_options") {
			t.Errorf("milk_options %+v: expected a milk_options error, got %v", milks, err)
		}
	}
}
