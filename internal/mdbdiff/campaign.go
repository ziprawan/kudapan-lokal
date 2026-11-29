package mdbdiff

import (
	"database/sql"
	"fmt"
	"time"
)

const (
	textCategoryCampaignTitle  = 187
	textCategoryCampaignDesc   = 188
	textCategoryCampaignTarget = 237
)

// CampaignEvent represents a single campaign_data record enriched with its
// title (text_data category 187), description (text_data category 188), target
// name (text_data category 237), and Star Piece reward name when applicable.
type CampaignEvent struct {
	CampaignID   int64
	Title        string
	Description  string
	TargetType   int64
	TargetID     int64
	TargetName   string
	EffectType1  int64
	EffectValue1 int64
	RewardName   string
	StartTime    time.Time
	EndTime      time.Time
}

// CustomText returns the custom hardcoded campaign label when effect_type_1
// matches a configured template and all required parameters/lookups are valid.
func (e CampaignEvent) CustomText() (string, bool) {
	switch e.EffectType1 {
	case 1:
		if e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("Increased Career Rewards by %sx", formatScaledHundred(e.EffectValue1)), true
	case 2:
		target, ok := e.resolveTarget()
		if !ok || e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("+%d %s Tickets", e.EffectValue1, target), true
	case 4:
		target, ok := e.resolveTarget()
		if !ok {
			return "", false
		}
		return fmt.Sprintf("TP Cost Reduced to %d in %s", e.EffectValue1, target), true
	case 5:
		if e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("Increased Parent Borrow to %d", e.EffectValue1), true
	case 7:
		target, ok := e.resolveTarget()
		if !ok {
			return "", false
		}
		return fmt.Sprintf("Increased Hot Spring Ticket Chances in %s", target), true
	case 8:
		return "Increased Race Bonus Wins", true
	case 9:
		reward := normalizeSingleLineTitle(e.RewardName)
		if reward == "" {
			return "", false
		}
		return fmt.Sprintf("Star Piece %s", reward), true
	case 11:
		target, ok := e.resolveTarget()
		if !ok || e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("%s Bond Point Increased by %sx", target, formatScaledHundred(e.EffectValue1)), true
	case 12:
		if e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("Race Retry Increased to %d Times", e.EffectValue1), true
	case 13:
		if e.EffectValue1 <= 0 {
			return "", false
		}
		return fmt.Sprintf("Parent Borrow Monies Discount by %d%%", e.EffectValue1), true
	default:
		return "", false
	}
}

// DisplayText returns the campaign label for both Discord and Telegram:
// custom text when available, falling back strictly to text_data category 187
// (Title) and then Campaign #<id>.
func (e CampaignEvent) DisplayText() string {
	if custom, ok := e.CustomText(); ok {
		return custom
	}
	if text := normalizeSingleLineTitle(e.Title); text != "" {
		return text
	}
	return fmt.Sprintf("Campaign #%d", e.CampaignID)
}

func (e CampaignEvent) resolveTarget() (string, bool) {
	switch e.TargetType {
	case 1:
		if e.TargetID == 0 {
			return "All Scenario", true
		}
		name := normalizeSingleLineTitle(e.TargetName)
		if name == "" {
			return "", false
		}
		return name, true
	case 2:
		return "Daily Race", true
	case 7:
		return "Team Trial", true
	default:
		return "", false
	}
}

func formatScaledHundred(v int64) string {
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	whole := v / 100
	rem := v % 100
	if rem == 0 {
		return fmt.Sprintf("%s%d", sign, whole)
	}
	if rem%10 == 0 {
		return fmt.Sprintf("%s%d.%d", sign, whole, rem/10)
	}
	return fmt.Sprintf("%s%d.%02d", sign, whole, rem)
}

// CampaignChange represents a modified campaign_data entry between versions.
type CampaignChange struct {
	Old CampaignEvent
	New CampaignEvent
}

// CampaignDiff contains added, deleted, and changed active campaign_data entries
// (filtered by effect_type_1 != 0).
type CampaignDiff struct {
	Added   []CampaignEvent
	Deleted []CampaignEvent
	Changed []CampaignChange
}

// IsEmpty reports whether there are no added, deleted, or changed campaigns.
func (c CampaignDiff) IsEmpty() bool {
	return len(c.Added) == 0 && len(c.Deleted) == 0 && len(c.Changed) == 0
}

func diffCampaignData(oldDB, newDB *sql.DB) (CampaignDiff, error) {
	oldMap, err := loadActiveCampaigns(oldDB)
	if err != nil {
		return CampaignDiff{}, fmt.Errorf("load old campaigns: %w", err)
	}
	newMap, err := loadActiveCampaigns(newDB)
	if err != nil {
		return CampaignDiff{}, fmt.Errorf("load new campaigns: %w", err)
	}

	added, deleted, changedPairs := diffEntityMaps(oldMap, newMap, func(ev CampaignEvent) int64 {
		return ev.CampaignID
	})
	changed := make([]CampaignChange, len(changedPairs))
	for i, pair := range changedPairs {
		changed[i] = CampaignChange{Old: pair.Old, New: pair.New}
	}
	return CampaignDiff{
		Added:   added,
		Deleted: deleted,
		Changed: changed,
	}, nil
}

func loadActiveCampaigns(db *sql.DB) (map[int64]entityRecord[CampaignEvent], error) {
	texts, err := loadTextLookup(
		db,
		textCategoryCampaignTitle,
		textCategoryCampaignDesc,
		textCategoryCampaignTarget,
		textCategoryCardTitle,
	)
	if err != nil {
		return nil, err
	}
	titles := texts[textCategoryCampaignTitle]
	descs := texts[textCategoryCampaignDesc]
	targetTitles := texts[textCategoryCampaignTarget]

	rewards, err := loadCampaignRaceRewards(db, texts[textCategoryCardTitle])
	if err != nil {
		return nil, err
	}

	return loadTableEntities(db, "campaign_data",
		`SELECT * FROM campaign_data WHERE effect_type_1 != 0 ORDER BY campaign_id ASC`,
		func(vals []any, colIndex map[string]int) (int64, CampaignEvent, error) {
			campaignID, ok := colInt64(vals, colIndex, "campaign_id")
			if !ok {
				return 0, CampaignEvent{}, fmt.Errorf("campaign_data campaign_id missing or invalid")
			}
			targetType, _ := colInt64(vals, colIndex, "target_type")
			targetID, _ := colInt64(vals, colIndex, "target_id")
			effectType1, _ := colInt64(vals, colIndex, "effect_type_1")
			effectValue1, _ := colInt64(vals, colIndex, "effect_value_1")
			startUnix, _ := colInt64(vals, colIndex, "start_time")
			endUnix, _ := colInt64(vals, colIndex, "end_time")

			var targetName string
			if targetType == 1 && targetID > 0 {
				targetName = normalizeSingleLineTitle(targetTitles[targetID])
			}
			var rewardName string
			if effectType1 == 9 {
				rewardName = rewards[effectValue1]
			}

			return campaignID, CampaignEvent{
				CampaignID:   campaignID,
				Title:        titles[campaignID],
				Description:  descs[campaignID],
				TargetType:   targetType,
				TargetID:     targetID,
				TargetName:   targetName,
				EffectType1:  effectType1,
				EffectValue1: effectValue1,
				RewardName:   rewardName,
				StartTime:    time.Unix(startUnix, 0).UTC(),
				EndTime:      time.Unix(endUnix, 0).UTC(),
			}, nil
		})
}

func loadCampaignRaceRewards(db *sql.DB, cardTitles map[int64]string) (map[int64]string, error) {
	out := make(map[int64]string)
	ok, err := tableExists(db, "campaign_single_race_add_reward")
	if err != nil || !ok {
		return out, err
	}

	rows, err := db.Query(`
		SELECT race_additional_reward_id, item_id
		FROM campaign_single_race_add_reward
		WHERE reward_type = 1
		ORDER BY race_additional_reward_id ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query campaign_single_race_add_reward: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var rewardID, itemID int64
		if err := rows.Scan(&rewardID, &itemID); err != nil {
			return nil, err
		}
		name := normalizeSingleLineTitle(cardTitles[itemID])
		if name != "" && out[rewardID] == "" {
			out[rewardID] = name
		}
	}
	return out, rows.Err()
}

func asInt64(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}
