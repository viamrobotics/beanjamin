package coffee

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type planTagsContract struct {
	StepTagPrefix      string `json:"stepTagPrefix"`
	MotionTagPrefix    string `json:"motionTagPrefix"`
	PlanningSuccessTag string `json:"planningSuccessTag"`
	PlanningFailureTag string `json:"planningFailureTag"`
	Stamp              struct {
		UTC       string `json:"utc"`
		Formatted string `json:"formatted"`
	} `json:"stamp"`
}

func loadPlanTagsContract(t *testing.T) planTagsContract {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "contracts", "plan_tags.json"))
	if err != nil {
		t.Fatalf("reading contract: %v", err)
	}
	var c planTagsContract
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decoding contract: %v", err)
	}
	return c
}

func TestPlanRequestTagsMatchWebAppContract(t *testing.T) {
	c := loadPlanTagsContract(t)
	for _, outcome := range []struct{ goTag, contractTag string }{
		{tagPlanningSuccess, c.PlanningSuccessTag},
		{tagPlanningFailure, c.PlanningFailureTag},
	} {
		dir := planRequestTagDir("base", "order-1", "Locking portafilter", "move", outcome.goTag)
		want := filepath.Join("base",
			"tag=order-1",
			"tag="+c.StepTagPrefix+"locking_portafilter",
			"tag="+c.MotionTagPrefix+"move",
			"tag="+outcome.contractTag)
		if dir != want {
			t.Errorf("planRequestTagDir = %q, want %q", dir, want)
		}
	}
	if !strings.HasPrefix(stepTag("Grinding"), c.StepTagPrefix) {
		t.Errorf("stepTag(%q) = %q, want prefix %q", "Grinding", stepTag("Grinding"), c.StepTagPrefix)
	}
}

func TestPlanStampLayoutMatchesWebAppContract(t *testing.T) {
	c := loadPlanTagsContract(t)
	at, err := time.Parse(time.RFC3339Nano, c.Stamp.UTC)
	if err != nil {
		t.Fatalf("parsing contract time: %v", err)
	}
	if got := at.UTC().Format(planStampLayout); got != c.Stamp.Formatted {
		t.Errorf("planStampLayout formats %s as %q, want %q", c.Stamp.UTC, got, c.Stamp.Formatted)
	}
}
