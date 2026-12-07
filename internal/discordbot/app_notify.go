package discordbot

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"unicode/utf8"

	"kudapan_lokal/internal/appver"
)

const maxDiscordAppNotesRunes = 500

// FormatAppVersionUpdateMessage formats a Discord Markdown notification for one
// or more platform app version updates ordered canonically (Windows, Android, iOS).
// Returns ("", false) when updates is empty.
func FormatAppVersionUpdateMessage(updates []appver.Update, roleID string) (string, bool) {
	if len(updates) == 0 {
		return "", false
	}

	sorted := append([]appver.Update(nil), updates...)
	sort.SliceStable(sorted, func(i, j int) bool {
		pi, pj := appPlatformOrder(sorted[i].Platform), appPlatformOrder(sorted[j].Platform)
		if pi != pj {
			return pi < pj
		}
		return sorted[i].Platform < sorted[j].Platform
	})

	var sections []string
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

		var sec strings.Builder
		fmt.Fprintf(&sec, "## %s\n", label)
		if oldDisp != "" {
			fmt.Fprintf(&sec, "`%s` -> `%s`", oldDisp, newDisp)
		} else {
			fmt.Fprintf(&sec, "`%s`", newDisp)
		}

		if !u.NewInfo.UpdatedAt.IsZero() {
			ts := u.NewInfo.UpdatedAt.UTC().Unix()
			fmt.Fprintf(&sec, "\n-# Updated <t:%d:f> (<t:%d:R>)", ts, ts)
		}

		if sizeLine := formatDiscordAppSize(u.NewInfo.DownloadBytes, u.NewInfo.SizeBytes); sizeLine != "" {
			fmt.Fprintf(&sec, "\n-# Size: %s", sizeLine)
		}

		if notes := truncateDiscordRunes(strings.TrimSpace(u.NewInfo.ReleaseNotes), maxDiscordAppNotesRunes); notes != "" {
			for _, line := range strings.Split(notes, "\n") {
				fmt.Fprintf(&sec, "\n> %s", line)
			}
		}

		sections = append(sections, sec.String())
	}

	var sb strings.Builder
	if roleID := strings.TrimSpace(roleID); roleID != "" {
		fmt.Fprintf(&sb, "<@&%s>\n", roleID)
	}
	sb.WriteString("# App Version Update Detected!\n\n")
	sb.WriteString(strings.Join(sections, "\n\n"))
	return sb.String(), true
}

// BroadcastAppVersionUpdate sends the formatted app version update message to
// all Discord guilds registered via /notify-resource. Per-guild delivery errors
// are logged and do not abort remaining guilds or fail the primary watcher.
func BroadcastAppVersionUpdate(
	ctx context.Context,
	store *Store,
	sender MessageSender,
	updates []appver.Update,
	logger *log.Logger,
) int {
	if store == nil || sender == nil {
		return 0
	}
	if logger == nil {
		logger = log.Default()
	}
	if _, ok := FormatAppVersionUpdateMessage(updates, ""); !ok {
		return 0
	}

	guilds, err := store.ListResourceGuilds(ctx)
	if err != nil {
		logger.Printf("[discord-app] list resource guilds failed: %v", err)
		return 0
	}
	if len(guilds) == 0 {
		return 0
	}

	sent := 0
	for _, g := range guilds {
		msg, ok := FormatAppVersionUpdateMessage(updates, g.RoleID)
		if !ok {
			continue
		}
		if err := sender.SendChannelMessage(ctx, g.ChannelID, msg, g.RoleID); err != nil {
			logger.Printf("[discord-app] failed to notify guild %q channel %q: %v", g.GuildID, g.ChannelID, err)
			continue
		}
		sent++
	}
	logger.Printf("[discord-app] sent app version update notification to %d/%d guild(s)", sent, len(guilds))
	return sent
}

func appPlatformOrder(platform string) int {
	for i, p := range appver.SupportedPlatforms {
		if p == platform {
			return i
		}
	}
	return len(appver.SupportedPlatforms)
}

func formatDiscordAppSize(downloadBytes, sizeBytes int64) string {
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

func truncateDiscordRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes])) + "..."
}
