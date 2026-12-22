// Package telegrambot implements dynamic Telegram slash-command handling
// (/ping, /follow, /unfollow, /following, /help) and per-server multi-chat
// broadcasting backed by internal/appdb.
package telegrambot

import (
	"context"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"

	"kudapan_lokal/internal/appdb"
	"kudapan_lokal/internal/notify"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/webhook"
)

// ChatSender sends an HTML message to a specific Telegram chat ID.
type ChatSender interface {
	SendMessageToChat(ctx context.Context, chatID, text string) error
}

// AdminChecker checks whether a Telegram user is an admin in a group chat.
type AdminChecker interface {
	IsChatAdmin(ctx context.Context, chatID string, userID int64) (bool, error)
}

// SubscriptionStore persists Telegram chat subscriptions (satisfied by *appdb.Store).
type SubscriptionStore interface {
	FollowTelegram(ctx context.Context, chatID string, srv server.ID, chatType, title string) (appdb.TelegramSubscription, error)
	UnfollowTelegram(ctx context.Context, chatID string, srv server.ID) (bool, error)
	ListTelegramChatsForServer(ctx context.Context, srv server.ID) ([]appdb.TelegramSubscription, error)
	ListTelegramServersForChat(ctx context.Context, chatID string) ([]server.ID, error)
}

// PingStatusFunc builds the HTML /ping reply, optionally filtered to a single server
// (empty filter means all servers).
type PingStatusFunc func(filter server.ID) string

// Config configures the Telegram webhook update handler.
type Config struct {
	Store          SubscriptionStore
	Sender         ChatSender
	AdminChecker   AdminChecker
	PingMessage    PingStatusFunc
	EnabledServers map[server.ID]bool
	Logger         *log.Logger
}

// DefaultBotCommands returns the Telegram bot menu commands registered via setMyCommands.
func DefaultBotCommands() []notify.BotCommand {
	return []notify.BotCommand{
		{Command: "ping", Description: "Check bot status, uptime, and server versions"},
		{Command: "follow", Description: "Subscribe this chat to updates (en, jp, or all)"},
		{Command: "unfollow", Description: "Unsubscribe this chat from updates (en, jp, or all)"},
		{Command: "following", Description: "Show which game servers this chat follows"},
		{Command: "help", Description: "Show available commands"},
	}
}

// NewUpdateHandler returns a webhook.TelegramUpdateFunc handling /ping, /follow,
// /unfollow, /following, and /help.
func NewUpdateHandler(cfg Config) webhook.TelegramUpdateFunc {
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}

	reply := func(ctx context.Context, chatID, text string) error {
		if cfg.Sender == nil {
			return nil
		}
		return cfg.Sender.SendMessageToChat(ctx, chatID, text)
	}

	checkAdmin := func(ctx context.Context, msg *webhook.TelegramMessage, chatID string) (bool, string) {
		chatType := strings.ToLower(strings.TrimSpace(msg.Chat.Type))
		if chatType == "" || chatType == "private" {
			return true, ""
		}
		if chatType == "group" || chatType == "supergroup" {
			// Anonymous group admins post with SenderChat matching the group Chat.ID.
			if msg.SenderChat != nil && msg.SenderChat.ID == msg.Chat.ID {
				return true, ""
			}
			if msg.From == nil || msg.From.ID == 0 {
				return false, "Only group administrators can change subscriptions in this chat."
			}
			if cfg.AdminChecker == nil {
				return false, "Admin verification is unavailable in this chat."
			}
			ok, err := cfg.AdminChecker.IsChatAdmin(ctx, chatID, msg.From.ID)
			if err != nil {
				logger.Printf("[telegrambot] getChatMember failed (chat_id=%s user_id=%d): %v", chatID, msg.From.ID, err)
				return false, "Could not verify group administrator permissions. Please try again later."
			}
			if !ok {
				return false, "Only group administrators can change subscriptions in this chat."
			}
			return true, ""
		}
		return true, ""
	}

	formatFollowedSummary := func(ctx context.Context, chatID string) string {
		if cfg.Store == nil {
			return "none"
		}
		servers, err := cfg.Store.ListTelegramServersForChat(ctx, chatID)
		if err != nil || len(servers) == 0 {
			return "none"
		}
		parts := make([]string, 0, len(servers))
		for _, srv := range servers {
			label := srv.Label()
			if cfg.EnabledServers != nil && !cfg.EnabledServers[srv] {
				label += " (currently disabled)"
			}
			parts = append(parts, label)
		}
		return strings.Join(parts, ", ")
	}

	return func(ctx context.Context, update webhook.TelegramUpdate) error {
		if update.Message == nil {
			return nil
		}
		msg := update.Message
		chatID := strconv.FormatInt(msg.Chat.ID, 10)
		cmd, args := webhook.ParseTelegramCommandAndArgs(msg.Text)
		if cmd == "" {
			return nil
		}

		logger.Printf("[telegrambot] cmd=%s args=%q chat_id=%s type=%q", cmd, args, chatID, msg.Chat.Type)

		switch cmd {
		case "/ping":
			var filter server.ID
			if strings.TrimSpace(args) != "" {
				parsed, err := server.Parse(args)
				if err != nil {
					return reply(ctx, chatID, "Usage: <code>/ping [en|jp]</code>")
				}
				filter = parsed
			}
			text := "<b>Pong!</b>"
			if cfg.PingMessage != nil {
				if custom := strings.TrimSpace(cfg.PingMessage(filter)); custom != "" {
					text = custom
				}
			}
			return reply(ctx, chatID, text)

		case "/follow":
			if ok, denyMsg := checkAdmin(ctx, msg, chatID); !ok {
				return reply(ctx, chatID, denyMsg)
			}
			if strings.TrimSpace(args) == "" {
				cur := formatFollowedSummary(ctx, chatID)
				return reply(ctx, chatID, fmt.Sprintf(
					"Usage: <code>/follow &lt;en|jp|all&gt;</code>\nCurrently following: %s",
					html.EscapeString(cur),
				))
			}
			targets, err := server.ParseFollowTargets(args)
			if err != nil {
				return reply(ctx, chatID, "Usage: <code>/follow &lt;en|jp|all&gt;</code>")
			}
			if cfg.Store == nil {
				return reply(ctx, chatID, "Subscription store is not configured.")
			}

			chatTitle := strings.TrimSpace(msg.Chat.Title)
			if chatTitle == "" {
				chatTitle = strings.TrimSpace(msg.Chat.Username)
			}
			var disabledNotes []string
			for _, srv := range targets {
				if _, err := cfg.Store.FollowTelegram(ctx, chatID, srv, msg.Chat.Type, chatTitle); err != nil {
					logger.Printf("[telegrambot] follow failed (chat_id=%s server=%s): %v", chatID, srv, err)
					return reply(ctx, chatID, "Failed to save subscription. Please try again.")
				}
				if cfg.EnabledServers != nil && !cfg.EnabledServers[srv] {
					disabledNotes = append(disabledNotes, srv.Label())
				}
			}

			cur := formatFollowedSummary(ctx, chatID)
			out := fmt.Sprintf("Now following: <b>%s</b>", html.EscapeString(cur))
			if len(disabledNotes) > 0 {
				out += fmt.Sprintf("\n<i>Note: %s watcher is currently disabled in bot configuration; notifications will begin automatically once enabled.</i>",
					html.EscapeString(strings.Join(disabledNotes, ", ")))
			}
			return reply(ctx, chatID, out)

		case "/unfollow":
			if ok, denyMsg := checkAdmin(ctx, msg, chatID); !ok {
				return reply(ctx, chatID, denyMsg)
			}
			if strings.TrimSpace(args) == "" {
				cur := formatFollowedSummary(ctx, chatID)
				return reply(ctx, chatID, fmt.Sprintf(
					"Usage: <code>/unfollow &lt;en|jp|all&gt;</code>\nCurrently following: %s",
					html.EscapeString(cur),
				))
			}
			targets, err := server.ParseFollowTargets(args)
			if err != nil {
				return reply(ctx, chatID, "Usage: <code>/unfollow &lt;en|jp|all&gt;</code>")
			}
			if cfg.Store == nil {
				return reply(ctx, chatID, "Subscription store is not configured.")
			}

			for _, srv := range targets {
				if _, err := cfg.Store.UnfollowTelegram(ctx, chatID, srv); err != nil {
					logger.Printf("[telegrambot] unfollow failed (chat_id=%s server=%s): %v", chatID, srv, err)
					return reply(ctx, chatID, "Failed to update subscription. Please try again.")
				}
			}
			cur := formatFollowedSummary(ctx, chatID)
			return reply(ctx, chatID, fmt.Sprintf("Updated subscriptions. Currently following: <b>%s</b>", html.EscapeString(cur)))

		case "/following":
			cur := formatFollowedSummary(ctx, chatID)
			return reply(ctx, chatID, fmt.Sprintf("Currently following: <b>%s</b>", html.EscapeString(cur)))

		case "/help", "/start":
			return reply(ctx, chatID, strings.Join([]string{
				"<b>Available Commands</b>",
				"<code>/ping [en|jp]</code> — Show bot status, uptime, and versions",
				"<code>/follow &lt;en|jp|all&gt;</code> — Subscribe this chat to server updates",
				"<code>/unfollow &lt;en|jp|all&gt;</code> — Unsubscribe this chat from server updates",
				"<code>/following</code> — List servers followed by this chat",
				"<code>/help</code> — Show this message",
			}, "\n"))

		default:
			return nil
		}
	}
}
