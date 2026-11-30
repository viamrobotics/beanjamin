package crm

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

const recapTopN = 5

const recapBarWidth = 20

func (c *crm) sendRewardsRecap(ctx context.Context, raw any) (map[string]any, error) {
	if v, ok := raw.(bool); !ok || !v {
		return nil, fmt.Errorf("send_rewards_recap must be true, got %v", raw)
	}
	if c.slack == nil {
		return nil, fmt.Errorf("send_rewards_recap needs slack_notifier_name to be configured and available")
	}
	top := recapRewards(c.store.Rewards())
	ctx, cancel := context.WithTimeout(ctx, notifySlackTimeout)
	defer cancel()
	text, blocks := rewardsRecapText(c.recapHeader, top), rewardsRecapBlocks(c.recapHeader, top, c.rewardsURL)
	if _, err := c.slack.Send(ctx, text, blocks); err != nil {
		return nil, fmt.Errorf("sending rewards recap to Slack: %w", err)
	}
	c.logger.Infof("sent the rewards recap to Slack with %d reward(s)", len(top))
	return map[string]any{"sent": true, "rewards": rewardMaps(top)}, nil
}

func recapRewards(rs []RewardStatus) []RewardStatus {
	open := make([]RewardStatus, 0, len(rs))
	for _, r := range rs {
		if !r.Funded {
			open = append(open, r)
		}
	}
	sort.SliceStable(open, func(i, j int) bool {
		a, b := open[i], open[j]
		ai, bj := a.Contributed*b.PointsRequired, b.Contributed*a.PointsRequired
		if ai != bj {
			return ai > bj
		}
		return a.Contributed > b.Contributed
	})
	return open[:min(len(open), recapTopN)]
}

func percentFunded(r RewardStatus) int {
	return min(r.Contributed*100/r.PointsRequired, 100)
}

func progressBar(r RewardStatus) string {
	filled := min(r.Contributed*recapBarWidth/r.PointsRequired, recapBarWidth)
	return strings.Repeat("█", filled) + strings.Repeat("░", recapBarWidth-filled)
}

func rewardsRecapText(title string, rs []RewardStatus) string {
	if len(rs) == 0 {
		return title + " · no rewards are open right now"
	}
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = fmt.Sprintf("%s %d%%", r.Name, percentFunded(r))
	}
	return title + " · " + strings.Join(parts, ", ")
}

func rewardsRecapBlocks(title string, rs []RewardStatus, rewardsURL string) []any {
	section := func(text string) map[string]any {
		return map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}
	}
	blocks := []any{
		map[string]any{
			"type": "header",
			"text": map[string]any{"type": "plain_text", "text": "☕ " + title, "emoji": true},
		},
	}
	if len(rs) == 0 {
		blocks = append(blocks, section("No rewards are open right now."))
	}
	for _, r := range rs {
		blocks = append(blocks, section(fmt.Sprintf("*%s*\n`%s` *%d%%* · %d / %d points",
			r.Name, progressBar(r), percentFunded(r), r.Contributed, r.PointsRequired)))
	}
	return append(blocks, map[string]any{
		"type": "context",
		"elements": []any{map[string]any{
			"type": "mrkdwn",
			"text": fmt.Sprintf("Every drink earns a point. <%s|Put yours toward a reward>", rewardsURL),
		}},
	})
}
