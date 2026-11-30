package report

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"go.viam.com/rdk/logging"

	"beanjamin/coffee/order"
)

// DailySummaryWindow is how far back each digest reaches. A rolling window
// matched to the firing interval is what makes consecutive digests tile: run
// daily and every order is reported exactly once, with no gap for evening
// orders and no order counted twice. A calendar-day window would instead end at
// the moment the digest runs and silently drop anything brewed after it.
const DailySummaryWindow = 24 * time.Hour

// OrderRow is one order-sensor reading, projected flat out of the tabular
// document. The json tags are the single source of truth for the field names:
// DailySummaryStages builds its $project from them by reflection, so a renamed
// field can't leave the query and the decode disagreeing — which would show up
// as a day of zeroed-out counters rather than as an error.
type OrderRow struct {
	Drink             string `json:"drink"`
	CustomerName      string `json:"customer_name"`
	OrderOK           bool   `json:"order_ok"`
	OperatorCancelled bool   `json:"operator_cancelled"`
	FailedStep        string `json:"failed_step"`
	Beans             string `json:"beans"`
	// Decaf is the flag readings carried before beans were their own field;
	// read only to place those older readings (order.LegacyDrink).
	Decaf      bool    `json:"decaf"`
	DurationMs float64 `json:"duration_ms"`
}

// DailySummaryStages projects the OrderRow fields flat, one $project entry per
// json tag. The raw tabular document nests the reading under data.readings,
// which is also why this has to be MQL — SQL can't resolve that path.
func DailySummaryStages() []map[string]any {
	project := map[string]any{"_id": 0}
	for field := range reflect.TypeFor[OrderRow]().Fields() {
		tag := field.Tag.Get("json")
		project[tag] = "$data.readings." + tag
	}
	return []map[string]any{{"$project": project}}
}

// DecodeOrderRows converts the query's untyped documents into OrderRows through
// a JSON round-trip, so the struct tags do the field mapping. A row that won't
// decode is dropped with a warning rather than failing the digest: one odd
// reading shouldn't cost the whole day's numbers.
func DecodeOrderRows(raw []map[string]any, logger logging.Logger) []OrderRow {
	rows := make([]OrderRow, 0, len(raw))
	for _, doc := range raw {
		encoded, err := json.Marshal(doc)
		if err != nil {
			logger.Warnf("daily summary: skipping an unencodable order reading: %v", err)
			continue
		}
		var row OrderRow
		if err := json.Unmarshal(encoded, &row); err != nil {
			logger.Warnf("daily summary: skipping an unreadable order reading: %v", err)
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

type drinkStats struct {
	attempts            int
	succeeded           int
	successfulBrewTotal time.Duration
}

func (d drinkStats) avgBrew() (time.Duration, bool) {
	if d.succeeded == 0 {
		return 0, false
	}
	return (d.successfulBrewTotal / time.Duration(d.succeeded)).Round(time.Second), true
}

// DaySummary is one window's orders reduced to what the digest prints.
type DaySummary struct {
	attempted           int
	succeeded           int
	faulted             int
	cancelled           int
	beans               map[string]int
	drinks              map[string]drinkStats
	failedSteps         map[string]int
	namedCustomers      map[string]int
	successfulBrewTotal time.Duration
}

// Attempted is how many orders the window holds, whatever their outcome.
func (d DaySummary) Attempted() int {
	return d.attempted
}

func (d DaySummary) successRate() float64 {
	if d.attempted == 0 {
		return 0
	}
	return float64(d.succeeded) / float64(d.attempted) * 100
}

func SummarizeOrders(rows []OrderRow) DaySummary {
	sum := DaySummary{
		beans:          map[string]int{},
		drinks:         map[string]drinkStats{},
		failedSteps:    map[string]int{},
		namedCustomers: map[string]int{},
	}
	for _, row := range rows {
		sum.attempted++
		drink, beans := order.LegacyDrink(row.Drink, row.Beans, row.Decaf)
		if drink == "" {
			drink = "unknown"
		}
		stats := sum.drinks[drink]
		stats.attempts++
		if beans != order.BeansRegular {
			sum.beans[beans]++
		}
		if name := strings.TrimSpace(row.CustomerName); name != "" {
			sum.namedCustomers[name]++
		}

		switch {
		case row.OrderOK:
			sum.succeeded++
			brewed := time.Duration(row.DurationMs) * time.Millisecond
			sum.successfulBrewTotal += brewed
			stats.succeeded++
			stats.successfulBrewTotal += brewed
		case row.OperatorCancelled:
			sum.cancelled++
		default:
			sum.faulted++
			step := row.FailedStep
			if step == "" {
				step = "an unknown step"
			}
			sum.failedSteps[step]++
		}
		sum.drinks[drink] = stats
	}
	return sum
}

// PostDailySummary sends the digest for sum to Slack. streak is the machine's
// current run of successful orders, shown only when hasStreak; windowStart and
// now bound the window the footer names.
func PostDailySummary(ctx context.Context, n *Notifier, sum DaySummary, streak int, hasStreak bool, windowStart, now time.Time) error {
	if _, err := n.Send(ctx, dailySummaryText(sum), dailySummaryBlocks(sum, streak, hasStreak, windowStart, now)); err != nil {
		return fmt.Errorf("sending daily summary to slack: %w", err)
	}
	return nil
}

func dailySummaryText(sum DaySummary) string {
	if sum.attempted == 0 {
		return ":coffee: No orders in the last 24 hours."
	}
	return fmt.Sprintf(":coffee: Last 24 hours: %d orders, %d succeeded, %d faulted, %d cancelled (%.0f%% success).",
		sum.attempted, sum.succeeded, sum.faulted, sum.cancelled, sum.successRate())
}

// dailySummaryBlocks renders the digest as Block Kit: a header, a headline
// stat line, the outcome table, the breakdowns, and a footer naming the window.
// Returned as []any of map[string]any so it serializes through the
// structpb-backed DoCommand wire format, which rejects []map[string]any as a
// list value. streak is the machine's current run of successful orders, shown
// only when hasStreak.
func dailySummaryBlocks(sum DaySummary, streak int, hasStreak bool, windowStart, now time.Time) []any {
	blocks := []any{
		map[string]any{
			"type": "header",
			"text": map[string]any{
				"type":  "plain_text",
				"text":  ":coffee: Orders in the last 24 hours",
				"emoji": true,
			},
		},
	}

	if sum.attempted == 0 {
		blocks = append(blocks, map[string]any{
			"type": "section",
			"text": map[string]any{"type": "mrkdwn", "text": "No orders in the last 24 hours."},
		})
		return append(blocks, dailySummaryFooter(windowStart, now))
	}

	blocks = append(blocks, mrkdwnSection(headlineStats(sum)))
	blocks = append(blocks, mrkdwnSection(outcomeTable(sum)))

	if aside := asideStats(sum, streak, hasStreak); aside != "" {
		blocks = append(blocks, mrkdwnSection(aside))
	}

	blocks = append(blocks, mrkdwnSection(":coffee: *Drinks*\n"+rankedDrinks(sum.drinks)))

	if len(sum.failedSteps) > 0 {
		blocks = append(blocks, mrkdwnSection(":x: *Faults by step*\n"+rankedCounts(sum.failedSteps)))
	}

	return append(blocks, dailySummaryFooter(windowStart, now))
}

func mrkdwnSection(text string) map[string]any {
	return map[string]any{
		"type": "section",
		"text": map[string]any{"type": "mrkdwn", "text": text},
	}
}

func headlineStats(sum DaySummary) string {
	orders := "orders"
	if sum.attempted == 1 {
		orders = "order"
	}
	return fmt.Sprintf(":clock3: %s brewing  ·  :white_check_mark: %d/%d succeeded  ·  :coffee: %d %s",
		sum.successfulBrewTotal.Round(time.Second), sum.succeeded, sum.attempted, sum.attempted, orders)
}

func asideStats(sum DaySummary, streak int, hasStreak bool) string {
	var parts []string
	if regulars := topCustomers(sum.namedCustomers); regulars != "" {
		parts = append(parts, ":trophy: "+regulars)
	}
	for _, beans := range rankedKeys(sum.beans, func(n int) int { return n }) {
		emoji := ":beans:"
		if beans == "decaf" {
			emoji = ":sleeping:"
		}
		parts = append(parts, fmt.Sprintf("%s %d %s", emoji, sum.beans[beans], strings.ReplaceAll(beans, "_", " ")))
	}
	if hasStreak {
		parts = append(parts, fmt.Sprintf(":fire: %d in a row", streak))
	}
	return strings.Join(parts, "  ·  ")
}

func topCustomers(customers map[string]int) string {
	if len(customers) == 0 {
		return ""
	}
	names := rankedKeys(customers, func(n int) int { return n })
	top := customers[names[0]]

	tied := []string{escapeSlackMrkdwn(names[0])}
	for _, name := range names[1:] {
		if customers[name] != top {
			break
		}
		tied = append(tied, escapeSlackMrkdwn(name))
	}

	if len(tied) > 1 {
		return fmt.Sprintf("%s — %d each", strings.Join(tied, ", "), top)
	}
	return fmt.Sprintf("%s — %d", tied[0], top)
}

func outcomeTable(sum DaySummary) string {
	rows := []struct {
		label string
		count int
	}{
		{"Succeeded", sum.succeeded},
		{"Faulted", sum.faulted},
		{"Cancelled by operator", sum.cancelled},
	}

	width := 0
	for _, r := range rows {
		width = max(width, len(r.label))
	}

	var b strings.Builder
	b.WriteString("```\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "%-*s  %4d\n", width, r.label, r.count)
	}
	fmt.Fprintf(&b, "%s\n", strings.Repeat("─", width+6))
	fmt.Fprintf(&b, "%-*s  %4d\n", width, "Total", sum.attempted)
	b.WriteString("```")
	return b.String()
}

const beanjaminAppURL = "https://beanjamin_viam.viamapplications.com/"

func dailySummaryFooter(windowStart, now time.Time) map[string]any {
	return map[string]any{
		"type": "context",
		"elements": []any{map[string]any{
			"type": "mrkdwn",
			"text": fmt.Sprintf(":clock3: %s – %s  ·  <%s|order a coffee>",
				windowStart.Format("Mon 3:04 PM"), now.Format("Mon 3:04 PM MST"), beanjaminAppURL),
		}},
	}
}

func rankedKeys[V any](m map[string]V, count func(V) int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ci, cj := count(m[keys[i]]), count(m[keys[j]])
		if ci != cj {
			return ci > cj
		}
		return keys[i] < keys[j]
	})
	return keys
}

func rankedCounts(counts map[string]int) string {
	keys := rankedKeys(counts, func(n int) int { return n })
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = fmt.Sprintf("• %s — %d", escapeSlackMrkdwn(k), counts[k])
	}
	return strings.Join(lines, "\n")
}

func rankedDrinks(drinks map[string]drinkStats) string {
	keys := rankedKeys(drinks, func(d drinkStats) int { return d.attempts })
	lines := make([]string, len(keys))
	for i, k := range keys {
		stats := drinks[k]
		lines[i] = fmt.Sprintf("• %s — %d", escapeSlackMrkdwn(k), stats.attempts)
		if avg, ok := stats.avgBrew(); ok {
			lines[i] += fmt.Sprintf(" _(avg %s)_", avg)
		}
	}
	return strings.Join(lines, "\n")
}
