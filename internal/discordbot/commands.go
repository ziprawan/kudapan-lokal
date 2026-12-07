package discordbot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"kudapan_lokal/internal/manifestdb"
	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/watcher"
	"kudapan_lokal/internal/webhook"
)

const discordFlagEphemeral = 1 << 6

// BotStatus holds runtime metadata reported by /ping.
type BotStatus struct {
	StartedAt       time.Time
	ResourceVersion string
	AppVersion      string
	CheckInterval   time.Duration
	ScheduleOffset  time.Duration
	DownloadSizes   []manifestdb.DownloadSummary
}

// StatusProvider supplies a live BotStatus snapshot.
type StatusProvider func() BotStatus

// FormatUptime formats a duration into whole-second units without leading zeros
// (e.g. "2d 3h 4m 5s", "45s").
func FormatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSecs := int64(d / time.Second)
	days := totalSecs / 86400
	hours := (totalSecs % 86400) / 3600
	mins := (totalSecs % 3600) / 60
	secs := totalSecs % 60

	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm %ds", days, hours, mins, secs)
	case hours > 0:
		return fmt.Sprintf("%dh %dm %ds", hours, mins, secs)
	case mins > 0:
		return fmt.Sprintf("%dm %ds", mins, secs)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}

// FormatPingMessage formats the Discord /ping reply with uptime, current
// resource version, optional app version, and next scheduled check time.
func FormatPingMessage(status BotStatus, now time.Time) string {
	var sb strings.Builder
	sb.WriteString("**Pong!**")

	if !status.StartedAt.IsZero() {
		uptime := now.Sub(status.StartedAt)
		if uptime < 0 {
			uptime = 0
		}
		fmt.Fprintf(&sb, "\nUptime: `%s` (started <t:%d:f>)", FormatUptime(uptime), status.StartedAt.UTC().Unix())
	}

	resVer := strings.TrimSpace(status.ResourceVersion)
	if resVer == "" {
		resVer = "unknown"
	}
	fmt.Fprintf(&sb, "\nResource Version: `%s`", resVer)

	if appVer := strings.TrimSpace(status.AppVersion); appVer != "" {
		fmt.Fprintf(&sb, "\nApp Version: `%s`", appVer)
	}

	if status.CheckInterval > 0 {
		nextAt := watcher.NextAlignedTimeWithOffset(now, status.CheckInterval, status.ScheduleOffset)
		nextUnix := nextAt.UTC().Unix()
		fmt.Fprintf(&sb, "\nNext Check: <t:%d:R> (<t:%d:f>)", nextUnix, nextUnix)
	}

	if len(status.DownloadSizes) > 0 {
		var lines []string
		for _, platform := range manifestdb.SupportedPlatforms {
			first, hasFirst := manifestdb.FindSummaryForPlatform(status.DownloadSizes, platform, manifestdb.CategoryFirstTimeDownload)
			full, hasFull := manifestdb.FindSummaryForPlatform(status.DownloadSizes, platform, manifestdb.CategoryFullDownload)
			all, hasAll := manifestdb.FindSummaryForPlatform(status.DownloadSizes, platform, manifestdb.CategoryAllEntries)
			if !hasFirst && !hasFull && !hasAll {
				continue
			}
			fmtTier := func(ds manifestdb.DownloadSummary, ok bool) string {
				if !ok {
					return "`-`"
				}
				return "`" + manifestdb.FormatBinarySize(ds.TotalBytes) + "`"
			}
			lines = append(lines, fmt.Sprintf("%s: %s / %s / %s",
				platform,
				fmtTier(first, hasFirst),
				fmtTier(full, hasFull),
				fmtTier(all, hasAll),
			))
		}
		if len(lines) > 0 {
			sb.WriteString("\n\n**Game Size** (First-time / Full / All)")
			for _, line := range lines {
				sb.WriteByte('\n')
				sb.WriteString(line)
			}
		}
	}

	return sb.String()
}

// RegisterPingCommand overrides the default /ping handler with a dynamic status reply.
func RegisterPingCommand(handler *webhook.DiscordHandler, provider StatusProvider, nowFn func() time.Time) {
	if handler == nil || provider == nil {
		return
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	handler.RegisterCommand("ping", func(context.Context, webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		return webhook.DiscordInteractionResponse{
			Type: webhook.DiscordResponseChannelMessageWithSource,
			Data: &webhook.DiscordInteractionResponseData{
				Content: FormatPingMessage(provider(), nowFn()),
			},
		}
	})
}

// PermissionVerifier validates whether the bot can post to a target Discord
// channel and optionally mention a target role.
type PermissionVerifier interface {
	VerifyNotifyPermissions(ctx context.Context, guildID, channelID, roleID string, ix webhook.DiscordInteraction) error
}

// RegisterCommands attaches Discord slash-command handlers (/notify-event and
// /notify-resource) to handler backed by store.
func RegisterCommands(
	handler *webhook.DiscordHandler,
	store *Store,
	verifier PermissionVerifier,
	masterDBPath string,
	nowFn func() time.Time,
) {
	if handler == nil || store == nil {
		return
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	registerNotifyCommand(handler, "notify-event", verifier, func(ctx context.Context, guildID, channelID, roleID string) string {
		if strings.TrimSpace(masterDBPath) != "" {
			maxPastID, err := mdbdiff.MaxPastChampionsRoundMilestoneID(masterDBPath, nowFn().UTC())
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Sprintf("Failed to inspect Champions Meeting schedule: %v", err)
			}
			if _, err := store.EnsureLastNotifiedID(ctx, EventTypeChampionsMeeting, maxPastID); err != nil {
				return fmt.Sprintf("Failed to initialize event tracker: %v", err)
			}
		}

		if _, err := store.UpsertGuild(ctx, guildID, channelID, roleID); err != nil {
			return fmt.Sprintf("Failed to save notification channel: %v", err)
		}

		if roleID != "" {
			return fmt.Sprintf("Champions Meeting notifications will be sent to <#%s> (tagging <@&%s>).", channelID, roleID)
		}
		return fmt.Sprintf("Champions Meeting notifications will be sent to <#%s>.", channelID)
	})

	registerNotifyCommand(handler, "notify-resource", verifier, func(ctx context.Context, guildID, channelID, roleID string) string {
		if _, err := store.UpsertResourceGuild(ctx, guildID, channelID, roleID); err != nil {
			return fmt.Sprintf("Failed to save resource notification channel: %v", err)
		}

		if roleID != "" {
			return fmt.Sprintf("Game resource update notifications will be sent to <#%s> (tagging <@&%s>).", channelID, roleID)
		}
		return fmt.Sprintf("Game resource update notifications will be sent to <#%s>.", channelID)
	})
}

func registerNotifyCommand(
	handler *webhook.DiscordHandler,
	name string,
	verifier PermissionVerifier,
	onVerified func(ctx context.Context, guildID, channelID, roleID string) string,
) {
	handler.RegisterCommand(name, func(ctx context.Context, ix webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		if strings.TrimSpace(ix.GuildID) == "" {
			return ephemeralReply("This command can only be used inside a Discord server.")
		}
		if ix.Member == nil || !HasAdminPermission(ix.Member.Permissions) {
			return ephemeralReply("Only server administrators can use this command.")
		}

		channelID, ok := ix.Data.StringOption("channel")
		if !ok || strings.TrimSpace(channelID) == "" {
			return ephemeralReply("Missing required `channel` option.")
		}
		channelID = strings.TrimSpace(channelID)

		roleID, _ := ix.Data.StringOption("role")
		roleID = strings.TrimSpace(roleID)

		if verifier != nil {
			if err := verifier.VerifyNotifyPermissions(ctx, ix.GuildID, channelID, roleID, ix); err != nil {
				return ephemeralReply(fmt.Sprintf("Permission check failed: %v", err))
			}
		}

		return ephemeralReply(onVerified(ctx, ix.GuildID, channelID, roleID))
	})
}

func ephemeralReply(msg string) webhook.DiscordInteractionResponse {
	return webhook.DiscordInteractionResponse{
		Type: webhook.DiscordResponseChannelMessageWithSource,
		Data: &webhook.DiscordInteractionResponseData{
			Content: msg,
			Flags:   discordFlagEphemeral,
		},
	}
}
