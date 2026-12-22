package discordbot

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/server"
)

type resourceItem[T any] struct {
	item    T
	updated bool
}

// FormatResourceUpdateMessage formats a combined Discord resource update
// notification covering Scenario, Champions Meeting, Gacha Banner, Event Story,
// and Campaign additions and updates (sorted by StartTime ascending within each
// section, with Gacha Banner entries grouped by banner type). Returns ("", false)
// when all five sections are empty.
func FormatResourceUpdateMessage(diff *mdbdiff.DiffResult, roleID string) (string, bool) {
	return FormatResourceUpdateMessageForServer("", diff, roleID)
}

// FormatResourceUpdateMessageForServer formats a combined Discord resource update
// notification prefixed with srv.Tag() when srv is valid.
func FormatResourceUpdateMessageForServer(srv server.ID, diff *mdbdiff.DiffResult, roleID string) (string, bool) {
	if diff == nil {
		return "", false
	}

	var sections []string

	if items := combineAndSort(diff.Scenario.Added, diff.Scenario.Changed,
		func(e mdbdiff.ScenarioEvent) time.Time { return e.StartTime },
		func(e mdbdiff.ScenarioEvent) int64 { return e.ID },
	); len(items) > 0 {
		sections = append(sections, formatSection("Scenario", items, func(entry resourceItem[mdbdiff.ScenarioEvent]) string {
			ev := entry.item
			title := fallbackTitle(ev.Title, "Scenario", ev.ID)
			startUnix := ev.StartTime.UTC().Unix()
			return fmt.Sprintf("**%s%s** (<t:%d:R>)\n-# Starts <t:%d:f>",
				title, updatedSuffix(entry.updated), startUnix, startUnix)
		}))
	}

	if items := combineAndSort(diff.Champions.Added, diff.Champions.Changed,
		func(e mdbdiff.ChampionsScheduleEvent) time.Time { return e.StartTime },
		func(e mdbdiff.ChampionsScheduleEvent) int64 { return e.ID },
	); len(items) > 0 {
		sections = append(sections, formatSection("Champions Meeting", items, func(entry resourceItem[mdbdiff.ChampionsScheduleEvent]) string {
			ev := entry.item
			title := fallbackTitle(ev.Title, "Champions Meeting", ev.ID)
			startUnix := ev.StartTime.UTC().Unix()
			endUnix := ev.EndTime.UTC().Unix()
			if course := normalizeSingleLine(ev.Course); course != "" {
				return fmt.Sprintf("**%s%s** (<t:%d:R>)\n%s\n-# <t:%d:f> – <t:%d:f>",
					title, updatedSuffix(entry.updated), startUnix, course, startUnix, endUnix)
			}
			return fmt.Sprintf("**%s%s** (<t:%d:R>)\n-# <t:%d:f> – <t:%d:f>",
				title, updatedSuffix(entry.updated), startUnix, startUnix, endUnix)
		}))
	}

	if items := combineAndSort(diff.Announce.Added, diff.Announce.Changed,
		func(e mdbdiff.AnnounceEvent) time.Time { return e.StartTime },
		func(e mdbdiff.AnnounceEvent) int64 { return e.ID },
	); len(items) > 0 {
		sections = append(sections, formatAnnounceSection(items))
	}

	if items := combineAndSort(diff.StoryEvent.Added, diff.StoryEvent.Changed,
		func(e mdbdiff.StoryEvent) time.Time { return e.StartTime },
		func(e mdbdiff.StoryEvent) int64 { return e.ID },
	); len(items) > 0 {
		sections = append(sections, formatSection("Event Story", items, func(entry resourceItem[mdbdiff.StoryEvent]) string {
			ev := entry.item
			title := fallbackTitle(ev.Title, "Event Story", ev.ID)
			startUnix := ev.StartTime.UTC().Unix()
			endUnix := ev.EndTime.UTC().Unix()
			return fmt.Sprintf("**%s%s** (<t:%d:R>)\n-# <t:%d:f> – <t:%d:f>",
				title, updatedSuffix(entry.updated), startUnix, startUnix, endUnix)
		}))
	}

	campaignChanged := make([]mdbdiff.EntryChange[mdbdiff.CampaignEvent], len(diff.Campaign.Changed))
	for i, ch := range diff.Campaign.Changed {
		campaignChanged[i] = mdbdiff.EntryChange[mdbdiff.CampaignEvent]{Old: ch.Old, New: ch.New}
	}
	if items := combineAndSort(diff.Campaign.Added, campaignChanged,
		func(e mdbdiff.CampaignEvent) time.Time { return e.StartTime },
		func(e mdbdiff.CampaignEvent) int64 { return e.CampaignID },
	); len(items) > 0 {
		sections = append(sections, formatSection("Campaign", items, func(entry resourceItem[mdbdiff.CampaignEvent]) string {
			ev := entry.item
			startUnix := ev.StartTime.UTC().Unix()
			endUnix := ev.EndTime.UTC().Unix()
			return fmt.Sprintf("**%s%s** (<t:%d:R>)\n-# <t:%d:f> – <t:%d:f>",
				ev.DisplayText(), updatedSuffix(entry.updated), startUnix, startUnix, endUnix)
		}))
	}

	if len(sections) == 0 {
		return "", false
	}

	var sb strings.Builder
	if roleID := strings.TrimSpace(roleID); roleID != "" {
		fmt.Fprintf(&sb, "<@&%s>\n", roleID)
	}
	if srv.Valid() {
		fmt.Fprintf(&sb, "# %s Game Resource Update Detected!\n\n", srv.Tag())
	} else {
		sb.WriteString("# Game Resource Update Detected!\n\n")
	}
	sb.WriteString(strings.Join(sections, "\n\n"))
	return sb.String(), true
}

// BroadcastResourceUpdate sends the EN game resource update message to all
// Discord guilds registered for EN via /notify-resource.
func BroadcastResourceUpdate(
	ctx context.Context,
	store GuildStore,
	sender MessageSender,
	diff *mdbdiff.DiffResult,
	logger *log.Logger,
) int {
	return broadcastResourceUpdate(ctx, server.EN, "", store, sender, diff, logger)
}

// BroadcastResourceUpdateForServer sends the server-tagged game resource update
// message to all Discord guilds registered for srv via /notify-resource.
func BroadcastResourceUpdateForServer(
	ctx context.Context,
	srv server.ID,
	store GuildStore,
	sender MessageSender,
	diff *mdbdiff.DiffResult,
	logger *log.Logger,
) int {
	if !srv.Valid() {
		srv = server.EN
	}
	return broadcastResourceUpdate(ctx, srv, srv, store, sender, diff, logger)
}

func broadcastResourceUpdate(
	ctx context.Context,
	querySrv server.ID,
	tagSrv server.ID,
	store GuildStore,
	sender MessageSender,
	diff *mdbdiff.DiffResult,
	logger *log.Logger,
) int {
	if store == nil || sender == nil {
		return 0
	}
	if logger == nil {
		logger = log.Default()
	}
	if _, ok := FormatResourceUpdateMessageForServer(tagSrv, diff, ""); !ok {
		return 0
	}

	guilds, err := store.ListDiscordResourceGuilds(ctx, querySrv)
	if err != nil {
		logger.Printf("[%s/discord-resource] list resource guilds failed: %v", querySrv, err)
		return 0
	}
	if len(guilds) == 0 {
		return 0
	}

	sent := 0
	for _, g := range guilds {
		msg, ok := FormatResourceUpdateMessageForServer(tagSrv, diff, g.RoleID)
		if !ok {
			continue
		}
		if err := sender.SendChannelMessage(ctx, g.ChannelID, msg, g.RoleID); err != nil {
			logger.Printf("[%s/discord-resource] failed to notify guild %q channel %q: %v", querySrv, g.GuildID, g.ChannelID, err)
			continue
		}
		sent++
	}
	logger.Printf("[%s/discord-resource] sent resource update notification to %d/%d guild(s)", querySrv, sent, len(guilds))
	return sent
}

func combineAndSort[T any](
	added []T,
	changed []mdbdiff.EntryChange[T],
	startOf func(T) time.Time,
	idOf func(T) int64,
) []resourceItem[T] {
	if len(added) == 0 && len(changed) == 0 {
		return nil
	}
	out := make([]resourceItem[T], 0, len(added)+len(changed))
	for _, item := range added {
		out = append(out, resourceItem[T]{item: item})
	}
	for _, ch := range changed {
		out = append(out, resourceItem[T]{item: ch.New, updated: true})
	}
	sort.Slice(out, func(i, j int) bool {
		si, sj := startOf(out[i].item), startOf(out[j].item)
		if !si.Equal(sj) {
			return si.Before(sj)
		}
		return idOf(out[i].item) < idOf(out[j].item)
	})
	return out
}

func formatAnnounceSection(items []resourceItem[mdbdiff.AnnounceEvent]) string {
	if len(items) == 0 {
		return ""
	}

	byType := make(map[int64][]resourceItem[mdbdiff.AnnounceEvent])
	var otherTypes []int64
	seenOther := make(map[int64]bool)

	for _, entry := range items {
		t := entry.item.AnnounceType
		byType[t] = append(byType[t], entry)
		if t != mdbdiff.AnnounceTypeCharacter && t != mdbdiff.AnnounceTypeSupportCard && !seenOther[t] {
			seenOther[t] = true
			otherTypes = append(otherTypes, t)
		}
	}
	sort.Slice(otherTypes, func(i, j int) bool { return otherTypes[i] < otherTypes[j] })

	typeOrder := make([]int64, 0, 2+len(otherTypes))
	typeOrder = append(typeOrder, mdbdiff.AnnounceTypeCharacter, mdbdiff.AnnounceTypeSupportCard)
	typeOrder = append(typeOrder, otherTypes...)

	var groups []string
	for _, t := range typeOrder {
		groupItems := byType[t]
		if len(groupItems) == 0 {
			continue
		}
		var gb strings.Builder
		fmt.Fprintf(&gb, "### [%s]", groupItems[0].item.TypeLabel())
		for _, entry := range groupItems {
			ev := entry.item
			title := fallbackTitle(ev.Title, "Banner", ev.ID)
			startUnix := ev.StartTime.UTC().Unix()
			endUnix := ev.EndTime.UTC().Unix()
			fmt.Fprintf(&gb, "\n**%s%s** (<t:%d:R>)\n-# <t:%d:f> – <t:%d:f>",
				title, updatedSuffix(entry.updated), startUnix, startUnix, endUnix)
		}
		groups = append(groups, gb.String())
	}

	if len(groups) == 0 {
		return ""
	}
	return "## Gacha Banner\n" + strings.Join(groups, "\n\n")
}

func formatSection[T any](heading string, items []resourceItem[T], render func(resourceItem[T]) string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s", heading)
	for _, item := range items {
		sb.WriteString("\n")
		sb.WriteString(render(item))
	}
	return sb.String()
}

func updatedSuffix(updated bool) string {
	if updated {
		return " (Updated)"
	}
	return ""
}

func fallbackTitle(raw, prefix string, id int64) string {
	if s := normalizeSingleLine(raw); s != "" {
		return s
	}
	return fmt.Sprintf("%s #%d", prefix, id)
}

func normalizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
