package telegrambot

import (
	"context"
	"errors"
	"fmt"
	"log"

	"kudapan_lokal/internal/notify"
	"kudapan_lokal/internal/server"
)

// ServerBroadcaster implements notify.Notifier for a single game server by
// broadcasting messages to all Telegram chats subscribed to that server in app.db.
type ServerBroadcaster struct {
	srv    server.ID
	store  SubscriptionStore
	sender ChatSender
	logger *log.Logger
}

var _ notify.Notifier = (*ServerBroadcaster)(nil)

// NewServerBroadcaster constructs a broadcaster for srv.
func NewServerBroadcaster(srv server.ID, store SubscriptionStore, sender ChatSender, logger *log.Logger) *ServerBroadcaster {
	if !srv.Valid() {
		srv = server.EN
	}
	if logger == nil {
		logger = log.Default()
	}
	return &ServerBroadcaster{
		srv:    srv,
		store:  store,
		sender: sender,
		logger: logger,
	}
}

// SendMessage delivers text to every Telegram chat subscribed to b.srv.
// If zero chats are subscribed, it logs and returns nil. Individual chat send
// failures are logged without blocking other chats; an error is returned only
// when every subscribed chat fails.
func (b *ServerBroadcaster) SendMessage(ctx context.Context, text string) error {
	if b.store == nil || b.sender == nil {
		return errors.New("telegram broadcaster store or sender is nil")
	}

	subs, err := b.store.ListTelegramChatsForServer(ctx, b.srv)
	if err != nil {
		return fmt.Errorf("list telegram subscribers for %s: %w", b.srv, err)
	}
	if len(subs) == 0 {
		b.logger.Printf("[%s/telegram] no subscribed chats; skipping broadcast", b.srv)
		return nil
	}

	var (
		succeeded int
		firstErr  error
	)
	for _, sub := range subs {
		if err := b.sender.SendMessageToChat(ctx, sub.ChatID, text); err != nil {
			b.logger.Printf("[%s/telegram] failed to deliver to chat %s: %v", b.srv, sub.ChatID, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		succeeded++
	}
	if succeeded == 0 && firstErr != nil {
		return fmt.Errorf("all %d telegram deliveries failed for %s: %w", len(subs), b.srv, firstErr)
	}
	return nil
}
