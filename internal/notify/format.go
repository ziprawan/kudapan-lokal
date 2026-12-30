package notify

import (
	"fmt"
	"html"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"kudapan_lokal/internal/appver"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/server"
)

const (
	utcTimeLayout      = "2006-01-02 15:04:05 UTC"
	maxAppNotesRunes   = 500
)

func serverTagPrefix(srv server.ID) string {
	if srv.Valid() {
		return srv.Tag() + " "
	}
	return ""
}

// FormatSummaryMessage formats Message 1: resource version header plus compact
// per-table status lines (`+ table`, `- table`, or `~ table (+A, -D, ~C)` with
// zero row counts omitted).
func FormatSummaryMessage(oldResVer, newResVer string, diff *mdbdiff.DiffResult) string {
	return FormatSummaryMessageForServer("", oldResVer, newResVer, diff)
}

// FormatSummaryMessageForServer formats Message 1 prefixed with srv.Tag() when srv is valid.
func FormatSummaryMessageForServer(srv server.ID, oldResVer, newResVer string, diff *mdbdiff.DiffResult) string {
	var sb strings.Builder
	prefix := html.EscapeString(serverTagPrefix(srv))

	if oldResVer != "" {
		fmt.Fprintf(&sb, "<b>%smaster.mdb updated</b> (<code>%s</code> -> <code>%s</code>)\n",
			prefix, html.EscapeString(oldResVer), html.EscapeString(newResVer))
	} else {
		fmt.Fprintf(&sb, "<b>%smaster.mdb updated</b> (<code>%s</code>)\n", prefix, html.EscapeString(newResVer))
	}

	var body strings.Builder
	if diff != nil {
		for _, td := range diff.Tables {
			line, ok := formatTableDiffLine(td)
			if !ok {
				continue
			}
			fmt.Fprintf(&body, "\n%s", line)
		}
	}
	if body.Len() == 0 {
		sb.WriteString("\nNo changes in master.mdb.")
		return sb.String()
	}

	sb.WriteString(body.String())
	return sb.String()
}

func formatTableDiffLine(td mdbdiff.TableDiff) (string, bool) {
	name := html.EscapeString(td.Table)
	switch td.Status {
	case mdbdiff.TableAdded:
		return "+ " + name, true
	case mdbdiff.TableRemoved:
		return "- " + name, true
	default:
		parts := formatTableDiffParts(td)
		if len(parts) == 0 {
			return "", false
		}
		return fmt.Sprintf("~ %s (%s)", name, strings.Join(parts, ", ")), true
	}
}

func formatTableDiffParts(td mdbdiff.TableDiff) []string {
	var parts []string
	if td.Added > 0 {
		parts = append(parts, fmt.Sprintf("+%d", td.Added))
	}
	if td.Deleted > 0 {
		parts = append(parts, fmt.Sprintf("-%d", td.Deleted))
	}
	if td.Changed > 0 {
		parts = append(parts, fmt.Sprintf("~%d", td.Changed))
	}
	return parts
}

// FormatCampaignDiffMessage formats Message 2 for campaign_data diffs only
// (filtered to effect_type_1 != 0) enriched with text_data titles/descriptions,
// UTC timestamps, and inline countdowns for upcoming starts and active ends.
// Returns ("", false) when empty.
func FormatCampaignDiffMessage(diff mdbdiff.CampaignDiff, now time.Time) (string, bool) {
	return FormatCampaignAndAnnounceMessage(diff, mdbdiff.AnnounceDiff{}, now)
}

// FormatCampaignAndAnnounceMessage formats Message 2: detailed campaign_data
// diffs (filtered to effect_type_1 != 0) and announce_data diffs (character and
// support card announcements). Returns ("", false) when both are empty.
func FormatCampaignAndAnnounceMessage(
	campaign mdbdiff.CampaignDiff,
	announce mdbdiff.AnnounceDiff,
	now time.Time,
) (string, bool) {
	return FormatCampaignAndAnnounceMessageForServer("", campaign, announce, now)
}

// FormatCampaignAndAnnounceMessageForServer formats Message 2 prefixed with srv.Tag() when srv is valid.
func FormatCampaignAndAnnounceMessageForServer(
	srv server.ID,
	campaign mdbdiff.CampaignDiff,
	announce mdbdiff.AnnounceDiff,
	now time.Time,
) (string, bool) {
	if campaign.IsEmpty() && announce.IsEmpty() {
		return "", false
	}

	prefix := serverTagPrefix(srv)
	nowUTC := now.UTC()
	var sb strings.Builder
	wroteSection := false

	if !campaign.IsEmpty() {
		changed := make([]mdbdiff.EntryChange[mdbdiff.CampaignEvent], len(campaign.Changed))
		for i, ch := range campaign.Changed {
			changed[i] = mdbdiff.EntryChange[mdbdiff.CampaignEvent]{Old: ch.Old, New: ch.New}
		}
		entryDiff := mdbdiff.EntryDiff[mdbdiff.CampaignEvent]{
			Added:   campaign.Added,
			Deleted: campaign.Deleted,
			Changed: changed,
		}
		writeEntryDiffBlock(&sb, prefix+"campaign_data changes", entryDiff, nowUTC, formatCampaignItem, formatCampaignChangeItem)
		wroteSection = true
	}

	if !announce.IsEmpty() {
		if wroteSection {
			sb.WriteString("\n\n")
		}
		writeEntryDiffBlock(&sb, prefix+"announce_data changes", announce, nowUTC, formatAnnounceItem, formatAnnounceChangeItem)
	}

	return sb.String(), true
}

// FormatScenarioAndChampionsMessage formats Message 3 for single_mode_scenario
// and champions_schedule diffs. Returns ("", false) when both have no differences.
func FormatScenarioAndChampionsMessage(
	scenario mdbdiff.ScenarioDiff,
	champions mdbdiff.ChampionsDiff,
	now time.Time,
) (string, bool) {
	return FormatScheduleMessage(scenario, champions, mdbdiff.StoryEventDiff{}, now)
}

// FormatScheduleMessage formats Message 3: detailed diffs ordered as
// single_mode_scenario, champions_schedule, and story_event_data. Returns
// ("", false) when all three tables have no differences.
func FormatScheduleMessage(
	scenario mdbdiff.ScenarioDiff,
	champions mdbdiff.ChampionsDiff,
	story mdbdiff.StoryEventDiff,
	now time.Time,
) (string, bool) {
	return FormatScheduleMessageForServer("", scenario, champions, story, now)
}

// FormatScheduleMessageForServer formats Message 3 prefixed with srv.Tag() when srv is valid.
func FormatScheduleMessageForServer(
	srv server.ID,
	scenario mdbdiff.ScenarioDiff,
	champions mdbdiff.ChampionsDiff,
	story mdbdiff.StoryEventDiff,
	now time.Time,
) (string, bool) {
	if scenario.IsEmpty() && champions.IsEmpty() && story.IsEmpty() {
		return "", false
	}

	prefix := serverTagPrefix(srv)
	nowUTC := now.UTC()
	var sb strings.Builder
	wroteSection := false

	if !scenario.IsEmpty() {
		writeEntryDiffBlock(&sb, prefix+"single_mode_scenario changes", scenario, nowUTC, formatScenarioItem, formatScenarioChangeItem)
		wroteSection = true
	}
	if !champions.IsEmpty() {
		if wroteSection {
			sb.WriteString("\n\n")
		}
		writeEntryDiffBlock(&sb, prefix+"champions_schedule changes", champions, nowUTC, formatChampionsItem, formatChampionsChangeItem)
		wroteSection = true
	}
	if !story.IsEmpty() {
		if wroteSection {
			sb.WriteString("\n\n")
		}
		writeEntryDiffBlock(&sb, prefix+"story_event_data changes", story, nowUTC, formatStoryEventItem, formatStoryEventChangeItem)
	}

	return sb.String(), true
}

func writeEntryDiffBlock[T any](
	sb *strings.Builder,
	heading string,
	diff mdbdiff.EntryDiff[T],
	nowUTC time.Time,
	writeItem func(sb *strings.Builder, item T, nowUTC time.Time, includeCountdown bool),
	writeChanged func(sb *strings.Builder, ch mdbdiff.EntryChange[T], nowUTC time.Time),
) {
	fmt.Fprintf(sb, "<b>%s</b>", html.EscapeString(heading))

	if len(diff.Added) > 0 {
		sb.WriteString("\n\n<b>[Added]</b>")
		for _, item := range diff.Added {
			writeItem(sb, item, nowUTC, true)
		}
	}
	if len(diff.Deleted) > 0 {
		sb.WriteString("\n\n<b>[Deleted]</b>")
		for _, item := range diff.Deleted {
			writeItem(sb, item, nowUTC, false)
		}
	}
	if len(diff.Changed) > 0 {
		sb.WriteString("\n\n<b>[Changed]</b>")
		for _, ch := range diff.Changed {
			writeChanged(sb, ch, nowUTC)
		}
	}
}

func formatCampaignItem(sb *strings.Builder, ev mdbdiff.CampaignEvent, nowUTC time.Time, includeCountdown bool) {
	writeEntityHeader(sb, ev.CampaignID, "", ev.DisplayText(), "")
	startUTC := ev.StartTime.UTC()
	endUTC := ev.EndTime.UTC()
	writeTimeLine(sb, "Start", "Starts", startUTC, startUTC, nowUTC, includeCountdown)
	writeTimeLine(sb, "End", "Ends", endUTC, endUTC, nowUTC, includeCountdown)
}

func formatCampaignChangeItem(sb *strings.Builder, ch mdbdiff.EntryChange[mdbdiff.CampaignEvent], nowUTC time.Time) {
	writeEntityHeader(sb, ch.New.CampaignID, ch.Old.DisplayText(), ch.New.DisplayText(), "")
	writeTimeLine(sb, "Start", "Starts", ch.Old.StartTime.UTC(), ch.New.StartTime.UTC(), nowUTC, true)
	writeTimeLine(sb, "End", "Ends", ch.Old.EndTime.UTC(), ch.New.EndTime.UTC(), nowUTC, true)
}

func formatAnnounceItem(sb *strings.Builder, ev mdbdiff.AnnounceEvent, nowUTC time.Time, includeCountdown bool) {
	writeEntityHeader(sb, ev.ID, "", ev.Title, "Type: "+ev.TypeLabel())
	startUTC := ev.StartTime.UTC()
	endUTC := ev.EndTime.UTC()
	writeTimeLine(sb, "Start", "Starts", startUTC, startUTC, nowUTC, includeCountdown)
	writeTimeLine(sb, "End", "Ends", endUTC, endUTC, nowUTC, includeCountdown)
}

func formatAnnounceChangeItem(sb *strings.Builder, ch mdbdiff.EntryChange[mdbdiff.AnnounceEvent], nowUTC time.Time) {
	typeLine := "Type: " + ch.New.TypeLabel()
	if ch.Old.AnnounceType != ch.New.AnnounceType {
		typeLine = fmt.Sprintf("Type: %s -> %s", ch.Old.TypeLabel(), ch.New.TypeLabel())
	}
	writeEntityHeader(sb, ch.New.ID, ch.Old.Title, ch.New.Title, typeLine)
	writeTimeLine(sb, "Start", "Starts", ch.Old.StartTime.UTC(), ch.New.StartTime.UTC(), nowUTC, true)
	writeTimeLine(sb, "End", "Ends", ch.Old.EndTime.UTC(), ch.New.EndTime.UTC(), nowUTC, true)
}

func formatScenarioItem(sb *strings.Builder, ev mdbdiff.ScenarioEvent, nowUTC time.Time, includeCountdown bool) {
	var extra string
	if ev.HasStatBonuses() {
		extra = formatScenarioBonuses(ev)
	}
	writeEntityHeader(sb, ev.ID, "", ev.Title, extra)
	startUTC := ev.StartTime.UTC()
	endUTC := ev.EndTime.UTC()
	writeTimeLine(sb, "Start", "Starts", startUTC, startUTC, nowUTC, includeCountdown)
	writeTimeLine(sb, "End", "Ends", endUTC, endUTC, nowUTC, includeCountdown)
}

func formatScenarioChangeItem(sb *strings.Builder, ch mdbdiff.EntryChange[mdbdiff.ScenarioEvent], nowUTC time.Time) {
	var extra string
	oldBonus := formatScenarioBonuses(ch.Old)
	newBonus := formatScenarioBonuses(ch.New)
	switch {
	case ch.Old.HasStatBonuses() && ch.New.HasStatBonuses() && oldBonus != newBonus:
		extra = fmt.Sprintf("%s -> %s", oldBonus, newBonus)
	case ch.New.HasStatBonuses():
		extra = newBonus
	}
	writeEntityHeader(sb, ch.New.ID, ch.Old.Title, ch.New.Title, extra)
	writeTimeLine(sb, "Start", "Starts", ch.Old.StartTime.UTC(), ch.New.StartTime.UTC(), nowUTC, true)
	writeTimeLine(sb, "End", "Ends", ch.Old.EndTime.UTC(), ch.New.EndTime.UTC(), nowUTC, true)
}

func formatScenarioBonuses(ev mdbdiff.ScenarioEvent) string {
	return fmt.Sprintf("Max stat bonus: Spd +%d / Sta +%d / Pow +%d / Gut +%d / Wit +%d",
		ev.MaxSpeed, ev.MaxStamina, ev.MaxPow, ev.MaxGuts, ev.MaxWiz)
}

func formatChampionsItem(sb *strings.Builder, ev mdbdiff.ChampionsScheduleEvent, nowUTC time.Time, includeCountdown bool) {
	var courseLine string
	if ev.Course != "" {
		courseLine = "Course: " + ev.Course
	}
	writeEntityHeader(sb, ev.ID, "", ev.Title, courseLine)
	startUTC := ev.StartTime.UTC()
	endUTC := ev.EndTime.UTC()
	writeTimeLine(sb, "Start", "Starts", startUTC, startUTC, nowUTC, includeCountdown)
	writeTimeLine(sb, "End", "Ends", endUTC, endUTC, nowUTC, includeCountdown)
}

func formatChampionsChangeItem(sb *strings.Builder, ch mdbdiff.EntryChange[mdbdiff.ChampionsScheduleEvent], nowUTC time.Time) {
	var courseLine string
	switch {
	case ch.Old.Course != "" && ch.New.Course != "" && ch.Old.Course != ch.New.Course:
		courseLine = fmt.Sprintf("Course: %s -> %s", ch.Old.Course, ch.New.Course)
	case ch.New.Course != "":
		courseLine = "Course: " + ch.New.Course
	}
	writeEntityHeader(sb, ch.New.ID, ch.Old.Title, ch.New.Title, courseLine)
	writeTimeLine(sb, "Start", "Starts", ch.Old.StartTime.UTC(), ch.New.StartTime.UTC(), nowUTC, true)
	writeTimeLine(sb, "End", "Ends", ch.Old.EndTime.UTC(), ch.New.EndTime.UTC(), nowUTC, true)
}

func formatStoryEventItem(sb *strings.Builder, ev mdbdiff.StoryEvent, nowUTC time.Time, includeCountdown bool) {
	writeEntityHeader(sb, ev.ID, "", ev.Title, "")
	startUTC := ev.StartTime.UTC()
	endUTC := ev.EndTime.UTC()
	writeTimeLine(sb, "Start", "Starts", startUTC, startUTC, nowUTC, includeCountdown)
	writeTimeLine(sb, "End", "Ends", endUTC, endUTC, nowUTC, includeCountdown)
}

func formatStoryEventChangeItem(sb *strings.Builder, ch mdbdiff.EntryChange[mdbdiff.StoryEvent], nowUTC time.Time) {
	writeEntityHeader(sb, ch.New.ID, ch.Old.Title, ch.New.Title, "")
	writeTimeLine(sb, "Start", "Starts", ch.Old.StartTime.UTC(), ch.New.StartTime.UTC(), nowUTC, true)
	writeTimeLine(sb, "End", "Ends", ch.Old.EndTime.UTC(), ch.New.EndTime.UTC(), nowUTC, true)
}

func writeEntityHeader(sb *strings.Builder, id int64, oldTitle, newTitle, subline string) {
	title := strings.TrimSpace(newTitle)
	if title == "" {
		title = "(no title)"
	}
	oldTitle = strings.TrimSpace(oldTitle)
	if oldTitle != "" && oldTitle != title {
		fmt.Fprintf(sb, "\n\n<b>#%d %s -> %s</b>",
			id, html.EscapeString(oldTitle), html.EscapeString(title))
	} else {
		fmt.Fprintf(sb, "\n\n<b>#%d %s</b>", id, html.EscapeString(title))
	}

	if trimmed := strings.TrimSpace(subline); trimmed != "" {
		fmt.Fprintf(sb, "\n%s", html.EscapeString(trimmed))
	}
}

func writeTimeLine(sb *strings.Builder, pastLabel, futureLabel string, oldT, newT, nowUTC time.Time, includeCountdown bool) {
	showCountdown := includeCountdown && newT.After(nowUTC)
	label := pastLabel
	if showCountdown {
		label = futureLabel
	}

	if !oldT.Equal(newT) {
		fmt.Fprintf(sb, "\n%s: %s -> %s", label, oldT.Format(utcTimeLayout), newT.Format(utcTimeLayout))
	} else {
		fmt.Fprintf(sb, "\n%s: %s", label, newT.Format(utcTimeLayout))
	}
	if showCountdown {
		fmt.Fprintf(sb, " (in %s)", FormatCountdown(newT.Sub(nowUTC)))
	}
}

// FormatCountdown formats a positive duration into days and hours (e.g. "2 days 5 hours").
func FormatCountdown(d time.Duration) string {
	if d <= 0 {
		return "0 hours"
	}
	totalHours := int(d / time.Hour)
	if totalHours == 0 {
		return "less than 1 hour"
	}
	days := totalHours / 24
	hours := totalHours % 24
	if days == 0 {
		return pluralUnit(hours, "hour")
	}
	return fmt.Sprintf("%s %s", pluralUnit(days, "day"), pluralUnit(hours, "hour"))
}

func pluralUnit(n int, unit string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", unit)
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// FormatAppVersionUpdateMessage formats a Telegram HTML notification for one or
// more platform app version updates ordered canonically (Windows, Android, iOS).
// Returns ("", false) when updates is empty.
func FormatAppVersionUpdateMessage(updates []appver.Update) (string, bool) {
	return FormatAppVersionUpdateMessageForServer("", updates)
}

// FormatAppVersionUpdateMessageForServer formats an app version update alert prefixed
// with srv.Tag() when srv is valid.
func FormatAppVersionUpdateMessageForServer(srv server.ID, updates []appver.Update) (string, bool) {
	if len(updates) == 0 {
		return "", false
	}

	sorted := append([]appver.Update(nil), updates...)
	sort.SliceStable(sorted, func(i, j int) bool {
		pi, pj := platformOrder(sorted[i].Platform), platformOrder(sorted[j].Platform)
		if pi != pj {
			return pi < pj
		}
		return sorted[i].Platform < sorted[j].Platform
	})

	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>%sApp Version Updated</b>", html.EscapeString(serverTagPrefix(srv)))

	for _, u := range sorted {
		platform := u.Platform
		if platform == "" {
			platform = u.NewInfo.Platform
		}
		label := appver.StoreLabelForPlatform(platform)
		oldDisp := appver.FormatDisplayIdentifier(platform, u.OldVersion)
		newDisp := u.NewInfo.DisplayVersion()
		if newDisp == "" {
			newDisp = appver.FormatDisplayIdentifier(platform, u.NewInfo.Identifier())
		}

		if oldDisp != "" {
			fmt.Fprintf(&sb, "\n\n<b>%s</b>: <code>%s</code> -> <code>%s</code>",
				html.EscapeString(label),
				html.EscapeString(oldDisp),
				html.EscapeString(newDisp),
			)
		} else {
			fmt.Fprintf(&sb, "\n\n<b>%s</b>: <code>%s</code>",
				html.EscapeString(label),
				html.EscapeString(newDisp),
			)
		}

		if !u.NewInfo.UpdatedAt.IsZero() {
			fmt.Fprintf(&sb, "\nUpdated: %s", u.NewInfo.UpdatedAt.UTC().Format(utcTimeLayout))
		}

		if sizeLine := formatAppSizeLine(u.NewInfo.DownloadBytes, u.NewInfo.SizeBytes); sizeLine != "" {
			fmt.Fprintf(&sb, "\nSize: %s", sizeLine)
		}

		if notes := truncateRunes(strings.TrimSpace(u.NewInfo.ReleaseNotes), maxAppNotesRunes); notes != "" {
			fmt.Fprintf(&sb, "\nNotes: %s", html.EscapeString(notes))
		}
	}

	return sb.String(), true
}

func platformOrder(platform string) int {
	for i, p := range appver.SupportedPlatforms {
		if p == platform {
			return i
		}
	}
	return len(appver.SupportedPlatforms)
}

func formatAppSizeLine(downloadBytes, sizeBytes int64) string {
	switch {
	case downloadBytes > 0 && sizeBytes > 0:
		return fmt.Sprintf("%s download / %s installed",
			appver.FormatByteSize(downloadBytes),
			appver.FormatByteSize(sizeBytes))
	case sizeBytes > 0:
		return appver.FormatByteSize(sizeBytes)
	case downloadBytes > 0:
		return fmt.Sprintf("%s download", appver.FormatByteSize(downloadBytes))
	default:
		return ""
	}
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes])) + "..."
}
