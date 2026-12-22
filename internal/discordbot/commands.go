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
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/watcher"
	"kudapan_lokal/internal/webhook"
)

const discordFlagEphemeral = 1 << 6

// ServerStatus holds live status metadata for a single game server region.
type ServerStatus struct {
	Server          server.ID
	Enabled         bool
	ResourceVersion string
	AppVersion      string
	AppVerPinned    bool
	StoreAppVersion string
	DownloadSizes   []manifestdb.DownloadSummary
}

// BotStatus holds runtime metadata reported by /ping.
// When Servers is non-empty, multi-server formatting is used; otherwise the
// legacy top-level ResourceVersion / AppVersion / DownloadSizes fields are used.
type BotStatus struct {
	StartedAt       time.Time
	ResourceVersion string
	AppVersion      string
	CheckInterval   time.Duration
	ScheduleOffset  time.Duration
	DownloadSizes   []manifestdb.DownloadSummary
	Servers         []ServerStatus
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
// resource version(s), optional app version(s), and next scheduled check time.
func FormatPingMessage(status BotStatus, now time.Time) string {
	return FormatPingMessageForServer(status, "", now)
}

// FormatPingMessageForServer formats the Discord /ping reply, optionally
// filtered to a single game server when filter is valid.
func FormatPingMessageForServer(status BotStatus, filter server.ID, now time.Time) string {
	var sb strings.Builder
	sb.WriteString("**Pong!**")

	if !status.StartedAt.IsZero() {
		uptime := now.Sub(status.StartedAt)
		if uptime < 0 {
			uptime = 0
		}
		fmt.Fprintf(&sb, "\nUptime: `%s` (started <t:%d:f>)", FormatUptime(uptime), status.StartedAt.UTC().Unix())
	}

	if len(status.Servers) > 0 {
		if status.CheckInterval > 0 {
			nextAt := watcher.NextAlignedTimeWithOffset(now, status.CheckInterval, status.ScheduleOffset)
			nextUnix := nextAt.UTC().Unix()
			fmt.Fprintf(&sb, "\nNext Check: <t:%d:R> (<t:%d:f>)", nextUnix, nextUnix)
		}

		matched := 0
		for _, srvSt := range status.Servers {
			if filter.Valid() && srvSt.Server != filter {
				continue
			}
			matched++
			fmt.Fprintf(&sb, "\n\n**%s**", srvSt.Server.Label())
			if !srvSt.Enabled {
				sb.WriteString(" *(disabled)*")
				continue
			}

			resVer := strings.TrimSpace(srvSt.ResourceVersion)
			if resVer == "" {
				resVer = "unknown"
			}
			fmt.Fprintf(&sb, "\nResource Version: `%s`", resVer)

			if appLine := formatDiscordAppVersionField(srvSt); appLine != "" {
				fmt.Fprintf(&sb, "\nApp Version: %s", appLine)
			}

			writeDiscordDownloadSizes(&sb, srvSt.DownloadSizes, false)
		}
		if matched == 0 && filter.Valid() {
			fmt.Fprintf(&sb, "\n\n**%s** *(not configured)*", filter.Label())
		}
		return sb.String()
	}

	// Legacy single-server shape.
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

	writeDiscordDownloadSizes(&sb, status.DownloadSizes, true)
	return sb.String()
}

func formatDiscordAppVersionField(st ServerStatus) string {
	appVer := strings.TrimSpace(st.AppVersion)
	storeVer := strings.TrimSpace(st.StoreAppVersion)
	if appVer == "" {
		if storeVer != "" {
			return fmt.Sprintf("`%s`", storeVer)
		}
		return ""
	}
	if st.AppVerPinned {
		if storeVer != "" && storeVer != appVer {
			return fmt.Sprintf("`%s` (pinned; store: `%s`)", appVer, storeVer)
		}
		return fmt.Sprintf("`%s` (pinned)", appVer)
	}
	return fmt.Sprintf("`%s`", appVer)
}

func writeDiscordDownloadSizes(sb *strings.Builder, sizes []manifestdb.DownloadSummary, leadingBlankLine bool) {
	if len(sizes) == 0 {
		return
	}
	var lines []string
	for _, platform := range manifestdb.SupportedPlatforms {
		first, hasFirst := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryFirstTimeDownload)
		full, hasFull := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryFullDownload)
		all, hasAll := manifestdb.FindSummaryForPlatform(sizes, platform, manifestdb.CategoryAllEntries)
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
	if len(lines) == 0 {
		return
	}
	if leadingBlankLine {
		sb.WriteString("\n\n**Game Size** (First-time / Full / All)")
	} else {
		sb.WriteString("\n**Game Size** (First-time / Full / All)")
	}
	for _, line := range lines {
		sb.WriteByte('\n')
		sb.WriteString(line)
	}
}

// RegisterPingCommand overrides the default /ping handler with a dynamic status reply
// supporting an optional `server` option (`en` or `jp`).
func RegisterPingCommand(handler *webhook.DiscordHandler, provider StatusProvider, nowFn func() time.Time) {
	if handler == nil || provider == nil {
		return
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	handler.RegisterCommand("ping", func(_ context.Context, ix webhook.DiscordInteraction) webhook.DiscordInteractionResponse {
		var filter server.ID
		if ix.Data != nil {
			if rawSrv, ok := ix.Data.StringOption("server"); ok && strings.TrimSpace(rawSrv) != "" {
				parsed, err := server.Parse(rawSrv)
				if err != nil {
					return ephemeralReply(fmt.Sprintf("Invalid `server` option: %v", err))
				}
				filter = parsed
			}
		}
		return webhook.DiscordInteractionResponse{
			Type: webhook.DiscordResponseChannelMessageWithSource,
			Data: &webhook.DiscordInteractionResponseData{
				Content: FormatPingMessageForServer(provider(), filter, nowFn()),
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
// /notify-resource) to handler backed by store, using masterDBPath for EN.
func RegisterCommands(
	handler *webhook.DiscordHandler,
	store GuildStore,
	verifier PermissionVerifier,
	masterDBPath string,
	nowFn func() time.Time,
) {
	paths := map[server.ID]string{}
	if strings.TrimSpace(masterDBPath) != "" {
		paths[server.EN] = masterDBPath
	}
	RegisterMultiServerCommands(handler, store, verifier, paths, nil, nowFn)
}

// RegisterMultiServerCommands attaches multi-server /notify-event and /notify-resource
// handlers supporting an optional `server` choice (defaulting to Global EN).
func RegisterMultiServerCommands(
	handler *webhook.DiscordHandler,
	store GuildStore,
	verifier PermissionVerifier,
	masterDBPaths map[server.ID]string,
	enabledServers map[server.ID]bool,
	nowFn func() time.Time,
) {
	if handler == nil || store == nil {
		return
	}
	if nowFn == nil {
		nowFn = time.Now
	}

	disabledNote := func(srv server.ID) string {
		if enabledServers != nil && !enabledServers[srv] {
			return fmt.Sprintf("\n*(Note: %s watcher is currently disabled in bot configuration; notifications will begin automatically once enabled.)*", srv.Label())
		}
		return ""
	}

	registerNotifyCommand(handler, "notify-event", verifier, func(ctx context.Context, srv server.ID, guildID, channelID, roleID string) string {
		masterPath := strings.TrimSpace(masterDBPaths[srv])
		if masterPath != "" {
			maxPastID, err := mdbdiff.MaxPastChampionsRoundMilestoneID(masterPath, nowFn().UTC())
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Sprintf("Failed to inspect %s Champions Meeting schedule: %v", srv.Label(), err)
			}
			if _, err := store.EnsureLastNotifiedID(ctx, srv, EventTypeChampionsMeeting, maxPastID); err != nil {
				return fmt.Sprintf("Failed to initialize %s event tracker: %v", srv.Label(), err)
			}
		}

		if _, err := store.UpsertDiscordEventGuild(ctx, srv, guildID, channelID, roleID); err != nil {
			return fmt.Sprintf("Failed to save notification channel: %v", err)
		}

		var msg string
		if roleID != "" {
			msg = fmt.Sprintf("%s Champions Meeting notifications will be sent to <#%s> (tagging <@&%s>).", srv.Tag(), channelID, roleID)
		} else {
			msg = fmt.Sprintf("%s Champions Meeting notifications will be sent to <#%s>.", srv.Tag(), channelID)
		}
		return msg + disabledNote(srv)
	})

	registerNotifyCommand(handler, "notify-resource", verifier, func(ctx context.Context, srv server.ID, guildID, channelID, roleID string) string {
		if _, err := store.UpsertDiscordResourceGuild(ctx, srv, guildID, channelID, roleID); err != nil {
			return fmt.Sprintf("Failed to save resource notification channel: %v", err)
		}

		var msg string
		if roleID != "" {
			msg = fmt.Sprintf("%s Game resource update notifications will be sent to <#%s> (tagging <@&%s>).", srv.Tag(), channelID, roleID)
		} else {
			msg = fmt.Sprintf("%s Game resource update notifications will be sent to <#%s>.", srv.Tag(), channelID)
		}
		return msg + disabledNote(srv)
	})
}

func registerNotifyCommand(
	handler *webhook.DiscordHandler,
	name string,
	verifier PermissionVerifier,
	onVerified func(ctx context.Context, srv server.ID, guildID, channelID, roleID string) string,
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

		srv := server.EN
		if rawSrv, ok := ix.Data.StringOption("server"); ok && strings.TrimSpace(rawSrv) != "" {
			parsed, err := server.Parse(rawSrv)
			if err != nil {
				return ephemeralReply(fmt.Sprintf("Invalid `server` option: %v", err))
			}
			srv = parsed
		}

		if verifier != nil {
			if err := verifier.VerifyNotifyPermissions(ctx, ix.GuildID, channelID, roleID, ix); err != nil {
				return ephemeralReply(fmt.Sprintf("Permission check failed: %v", err))
			}
		}

		return ephemeralReply(onVerified(ctx, srv, ix.GuildID, channelID, roleID))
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
