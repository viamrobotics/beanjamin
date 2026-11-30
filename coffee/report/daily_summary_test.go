package report

import (
	"strings"
	"testing"
	"time"

	"go.viam.com/rdk/logging"
)

func TestSummarizeOrders(t *testing.T) {
	rows := []OrderRow{
		{Drink: "espresso", OrderOK: true, DurationMs: 120000},
		{Drink: "espresso", OrderOK: true, Beans: "decaf", DurationMs: 140000},
		{Drink: "iced_latte", OrderOK: true, DurationMs: 220000},
		// A genuine fault, and an operator cancel that must not be counted as one.
		{Drink: "espresso", FailedStep: "Locking portafilter", DurationMs: 30000},
		{Drink: "lungo", OperatorCancelled: true, FailedStep: "Grinding", DurationMs: 5000},
	}

	sum := SummarizeOrders(rows)

	for _, tc := range []struct {
		name      string
		got, want int
	}{
		{"attempted", sum.attempted, 5},
		{"succeeded", sum.succeeded, 3},
		{"faulted", sum.faulted, 1},
		{"cancelled", sum.cancelled, 1},
		{"beans[decaf]", sum.beans["decaf"], 1},
		{"len(beans)", len(sum.beans), 1},
		// espresso was ordered 3 times but only 2 of them succeeded.
		{"drinks[espresso].ordered", sum.drinks["espresso"].attempts, 3},
		{"drinks[espresso].succeeded", sum.drinks["espresso"].succeeded, 2},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	if avg, ok := sum.drinks["espresso"].avgBrew(); !ok || avg != 130*time.Second {
		t.Errorf("espresso avgBrew() = (%v, %v), want (2m10s, true)", avg, ok)
	}
	if avg, ok := sum.drinks["iced_latte"].avgBrew(); !ok || avg != 220*time.Second {
		t.Errorf("iced_latte avgBrew() = (%v, %v), want (3m40s, true)", avg, ok)
	}
	if avg, ok := sum.drinks["lungo"].avgBrew(); ok {
		t.Errorf("lungo avgBrew() = (%v, true), want ok=false", avg)
	}

	if len(sum.failedSteps) != 1 || sum.failedSteps["Locking portafilter"] != 1 {
		t.Errorf("failedSteps = %v, want one %q entry", sum.failedSteps, "Locking portafilter")
	}

	if want := 480 * time.Second; sum.successfulBrewTotal != want {
		t.Errorf("brewTotal = %v, want %v", sum.successfulBrewTotal, want)
	}
	if got, want := sum.successRate(), 60.0; got != want {
		t.Errorf("successRate() = %v, want %v", got, want)
	}
}

func TestSummarizeOrdersEmpty(t *testing.T) {
	sum := SummarizeOrders(nil)
	if sum.attempted != 0 {
		t.Errorf("attempted = %d, want 0", sum.attempted)
	}
	if got := sum.successRate(); got != 0 {
		t.Errorf("successRate() = %v, want 0", got)
	}
	if avg, ok := sum.drinks["espresso"].avgBrew(); ok {
		t.Errorf("avgBrew() on an absent drink = (%v, true), want ok=false", avg)
	}
}

func TestSummarizeOrdersZeroRow(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{{}})
	if sum.attempted != 1 || sum.succeeded != 0 || sum.faulted != 1 {
		t.Errorf("attempted/succeeded/faulted = %d/%d/%d, want 1/0/1",
			sum.attempted, sum.succeeded, sum.faulted)
	}
	if sum.drinks["unknown"].attempts != 1 {
		t.Errorf("drinks = %v, want one \"unknown\" entry", sum.drinks)
	}
	if sum.failedSteps["an unknown step"] != 1 {
		t.Errorf("failedSteps = %v, want one \"an unknown step\" entry", sum.failedSteps)
	}
}

func TestRankedCounts(t *testing.T) {
	got := rankedCounts(map[string]int{"lungo": 2, "espresso": 5, "americano": 2})
	want := "• espresso — 5\n• americano — 2\n• lungo — 2"
	if got != want {
		t.Errorf("rankedCounts() =\n%s\nwant\n%s", got, want)
	}
	if got := rankedCounts(map[string]int{}); got != "" {
		t.Errorf("rankedCounts(empty) = %q, want empty", got)
	}
}

func TestRankedLists_EscapeKeys(t *testing.T) {
	if got, want := rankedCounts(map[string]int{"<!channel>": 1}), "• &lt;!channel&gt; — 1"; got != want {
		t.Errorf("rankedCounts() = %q, want %q", got, want)
	}
	if got, want := rankedDrinks(map[string]drinkStats{"<!here>": {attempts: 1}}), "• &lt;!here&gt; — 1"; got != want {
		t.Errorf("rankedDrinks() = %q, want %q", got, want)
	}
}

func TestRankedDrinks(t *testing.T) {
	got := rankedDrinks(map[string]drinkStats{
		// Ordered most, so it ranks first despite being the quickest.
		"espresso": {attempts: 5, succeeded: 4, successfulBrewTotal: 8 * time.Minute},
		// Ties with americano on count, so the name breaks it.
		"lungo": {attempts: 2, succeeded: 2, successfulBrewTotal: 5 * time.Minute},
		// Every attempt failed: a count, but no invented timing.
		"americano": {attempts: 2},
	})
	want := strings.Join([]string{
		"• espresso — 5 _(avg 2m0s)_",
		"• americano — 2",
		"• lungo — 2 _(avg 2m30s)_",
	}, "\n")
	if got != want {
		t.Errorf("rankedDrinks() =\n%s\nwant\n%s", got, want)
	}
	if got := rankedDrinks(map[string]drinkStats{}); got != "" {
		t.Errorf("rankedDrinks(empty) = %q, want empty", got)
	}
}

func TestDailySummaryStagesMatchOrderRow(t *testing.T) {
	stages := DailySummaryStages()
	if len(stages) != 1 {
		t.Fatalf("got %d stages, want 1", len(stages))
	}
	project, ok := stages[0]["$project"].(map[string]any)
	if !ok {
		t.Fatalf("stage is not a $project: %#v", stages[0])
	}
	fields := []string{"drink", "customer_name", "order_ok", "operator_cancelled", "failed_step", "beans", "decaf", "duration_ms"}
	for _, field := range fields {
		want := "$data.readings." + field
		if got := project[field]; got != want {
			t.Errorf("$project[%q] = %v, want %q", field, got, want)
		}
	}
	if len(project) != len(fields)+1 {
		t.Errorf("$project has %d keys, want %d: %#v", len(project), len(fields)+1, project)
	}
}

func TestDecodeOrderRows(t *testing.T) {
	logger := logging.NewTestLogger(t)
	raw := []map[string]any{
		{"drink": "espresso", "order_ok": true, "duration_ms": float64(60000)},
		// duration_ms arriving as an integer from BSON must still decode.
		{"drink": "lungo", "order_ok": true, "duration_ms": int64(30000)},
		// A structurally wrong reading is dropped rather than failing the digest.
		{"drink": "espresso", "order_ok": "yes please"},
	}
	rows := DecodeOrderRows(raw, logger)
	if len(rows) != 2 {
		t.Fatalf("decoded %d rows, want 2: %#v", len(rows), rows)
	}
	if rows[0].Drink != "espresso" || rows[0].DurationMs != 60000 {
		t.Errorf("rows[0] = %#v", rows[0])
	}
	if rows[1].DurationMs != 30000 {
		t.Errorf("rows[1].DurationMs = %v, want 30000", rows[1].DurationMs)
	}
}

func TestDailySummaryBlocks(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	now := time.Date(2026, 9, 14, 17, 30, 0, 0, loc)
	windowStart := now.Add(-DailySummaryWindow)

	sum := SummarizeOrders([]OrderRow{
		{Drink: "espresso", OrderOK: true, Beans: "decaf", DurationMs: 120000},
		{Drink: "lungo", FailedStep: "Grinding"},
	})
	blocks := dailySummaryBlocks(sum, 12, true, windowStart, now)

	if len(blocks) != 7 {
		t.Fatalf("got %d blocks, want 7: %#v", len(blocks), blocks)
	}
	for i, b := range blocks {
		if _, ok := b.(map[string]any); !ok {
			t.Errorf("block %d is %T, want map[string]any", i, b)
		}
	}

	text := func(i int) string {
		return blocks[i].(map[string]any)["text"].(map[string]any)["text"].(string)
	}

	drinks := text(4)
	if !strings.Contains(drinks, "espresso — 1 _(avg 2m0s)_") {
		t.Errorf("drinks section missing the per-drink average:\n%s", drinks)
	}
	if !strings.Contains(drinks, "lungo — 1\n") && !strings.HasSuffix(drinks, "lungo — 1") {
		t.Errorf("drinks section should show lungo with no timing:\n%s", drinks)
	}

	footer := blocks[6].(map[string]any)["elements"].([]any)[0].(map[string]any)["text"].(string)
	want := ":clock3: Sun 5:30 PM – Mon 5:30 PM EDT  ·  <" + beanjaminAppURL + "|order a coffee>"
	if footer != want {
		t.Errorf("footer = %q, want %q", footer, want)
	}
}

func TestDigestRendering(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{
		{Drink: "espresso", OrderOK: true, DurationMs: 120000},
		{Drink: "espresso", OrderOK: true, Beans: "decaf", DurationMs: 140000},
		{Drink: "iced_latte", OrderOK: true, DurationMs: 220000},
		{Drink: "espresso", FailedStep: "Locking portafilter"},
		{Drink: "lungo", OperatorCancelled: true},
	})

	if got, want := headlineStats(sum), ":clock3: 8m0s brewing  ·  :white_check_mark: 3/5 succeeded  ·  :coffee: 5 orders"; got != want {
		t.Errorf("headlineStats() =\n%s\nwant\n%s", got, want)
	}

	wantTable := strings.Join([]string{
		"```",
		"Succeeded                 3",
		"Faulted                   1",
		"Cancelled by operator     1",
		"───────────────────────────",
		"Total                     5",
		"```",
	}, "\n")
	if got := outcomeTable(sum); got != wantTable {
		t.Errorf("outcomeTable() =\n%s\nwant\n%s", got, wantTable)
	}

	if got, want := asideStats(sum, 12, true), ":sleeping: 1 decaf  ·  :fire: 12 in a row"; got != want {
		t.Errorf("asideStats() = %q, want %q", got, want)
	}
}

func TestSummarizeOrdersLegacyDecaf(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{
		{Drink: "decaf", Decaf: true, OrderOK: true},
		{Drink: "decaf_lungo", Decaf: true, OrderOK: true},
		{Drink: "espresso", OrderOK: true},
	})
	if sum.beans["decaf"] != 2 {
		t.Errorf("beans[decaf] = %d, want 2", sum.beans["decaf"])
	}
	if sum.drinks["espresso"].attempts != 2 || sum.drinks["lungo"].attempts != 1 {
		t.Errorf("legacy decaf drinks should fold into espresso and lungo, got %v", sum.drinks)
	}
	if _, ok := sum.drinks["decaf"]; ok {
		t.Error(`"decaf" should no longer appear as a drink`)
	}
}

func TestAsideStatsBeans(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{
		{Drink: "espresso", Beans: "decaf"},
		{Drink: "lungo", Beans: "light_roast"},
		{Drink: "iced_latte", Beans: "light_roast"},
		{Drink: "espresso", Beans: "regular"},
	})
	if got, want := asideStats(sum, 0, false), ":beans: 2 light roast  ·  :sleeping: 1 decaf"; got != want {
		t.Errorf("asideStats() = %q, want %q", got, want)
	}
}

func TestTopCustomers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		customers map[string]int
		want      string
	}{
		{"nobody named", map[string]int{}, ""},
		{"a clear winner", map[string]int{"Alice": 5, "Bob": 2}, "Alice — 5"},
		{"one customer", map[string]int{"Alice": 1}, "Alice — 1"},
		{"a tie", map[string]int{"Bob": 3, "Alice": 3, "Carol": 1}, "Alice, Bob — 3 each"},
		{"everyone tied", map[string]int{"Bob": 1, "Alice": 1}, "Alice, Bob — 1 each"},
		{"mention escaped", map[string]int{"<!channel>": 2}, "&lt;!channel&gt; — 2"},
		{"tied mentions escaped", map[string]int{"<!here>": 1, "A & B": 1}, "&lt;!here&gt;, A &amp; B — 1 each"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := topCustomers(tc.customers); got != tc.want {
				t.Errorf("topCustomers() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSummarizeOrdersSkipsAnonymous(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{
		{Drink: "espresso", CustomerName: "Alice", OrderOK: true, DurationMs: 60000},
		{Drink: "espresso", CustomerName: "", OrderOK: true, DurationMs: 60000},
		{Drink: "espresso", CustomerName: "   ", OrderOK: true, DurationMs: 60000},
		{Drink: "lungo", CustomerName: "Alice", FailedStep: "Grinding"},
	})

	if sum.attempted != 4 {
		t.Errorf("attempted = %d, want 4", sum.attempted)
	}
	if len(sum.namedCustomers) != 1 || sum.namedCustomers["Alice"] != 2 {
		t.Errorf("customers = %v, want only Alice with 2", sum.namedCustomers)
	}
	if got, want := topCustomers(sum.namedCustomers), "Alice — 2"; got != want {
		t.Errorf("topCustomers() = %q, want %q", got, want)
	}
}

func TestAsideStatsAllAnonymous(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{{Drink: "espresso", OrderOK: true, DurationMs: 60000}})
	if got := asideStats(sum, 0, false); got != "" {
		t.Errorf("asideStats() = %q, want empty", got)
	}
}

func TestAsideStatsOmitted(t *testing.T) {
	sum := SummarizeOrders([]OrderRow{{Drink: "espresso", OrderOK: true, DurationMs: 60000}})
	if got := asideStats(sum, 0, false); got != "" {
		t.Errorf("asideStats() = %q, want empty", got)
	}
	if got, want := asideStats(sum, 4, true), ":fire: 4 in a row"; got != want {
		t.Errorf("asideStats() = %q, want %q", got, want)
	}

	blocks := dailySummaryBlocks(sum, 0, false, time.Now(), time.Now())
	if len(blocks) != 5 {
		t.Errorf("got %d blocks, want 5 (no aside, no faults): %#v", len(blocks), blocks)
	}
}

func TestDailySummaryWindowTiles(t *testing.T) {
	run := time.Date(2026, 9, 14, 17, 30, 0, 0, time.UTC)
	previous := run.Add(-24 * time.Hour)
	if got := run.Add(-DailySummaryWindow); !got.Equal(previous) {
		t.Errorf("window starts at %v, want the previous daily run at %v", got, previous)
	}
}

func TestDailySummaryBlocksNoOrders(t *testing.T) {
	now := time.Now()
	blocks := dailySummaryBlocks(SummarizeOrders(nil), 7, true, now, now)
	if len(blocks) != 3 {
		t.Fatalf("got %d blocks, want 3: %#v", len(blocks), blocks)
	}
	if !strings.Contains(dailySummaryText(SummarizeOrders(nil)), "No orders") {
		t.Error("fallback text does not say there were no orders")
	}
}
