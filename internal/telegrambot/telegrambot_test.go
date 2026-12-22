package telegrambot

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"kudapan_lokal/internal/appdb"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/webhook"
)

type fakeSender struct {
	sent    []sentMsg
	failFor map[string]error
}

type sentMsg struct {
	chatID string
	text   string
}

func (f *fakeSender) SendMessageToChat(_ context.Context, chatID, text string) error {
	if err, ok := f.failFor[chatID]; ok && err != nil {
		return err
	}
	f.sent = append(f.sent, sentMsg{chatID: chatID, text: text})
	return nil
}

type fakeAdminChecker struct {
	admins map[int64]bool
	err    error
}

func (f *fakeAdminChecker) IsChatAdmin(_ context.Context, _ string, userID int64) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.admins[userID], nil
}

func openTestAppDB(t *testing.T) *appdb.Store {
	t.Helper()
	store, err := appdb.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("appdb.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestTelegramCommandsPrivateAndGroupPermissions(t *testing.T) {
	ctx := context.Background()
	store := openTestAppDB(t)
	sender := &fakeSender{}
	adminChecker := &fakeAdminChecker{admins: map[int64]bool{777: true}}

	var pingFilter server.ID
	handler := NewUpdateHandler(Config{
		Store:        store,
		Sender:       sender,
		AdminChecker: adminChecker,
		EnabledServers: map[server.ID]bool{
			server.EN: true,
			server.JP: false,
		},
		PingMessage: func(filter server.ID) string {
			pingFilter = filter
			if filter == "" {
				return "<b>Pong!</b> all"
			}
			return "<b>Pong!</b> " + string(filter)
		},
	})

	// 1. Private chat can /follow all (with disabled JP note).
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 1,
		Message: &webhook.TelegramMessage{
			Chat: webhook.TelegramChat{ID: 1001, Type: "private", Username: "alice"},
			From: &webhook.TelegramUser{ID: 1001},
			Text: "/follow all",
		},
	}); err != nil {
		t.Fatalf("private /follow all: %v", err)
	}
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].text, "Global (EN)") || !strings.Contains(sender.sent[0].text, "currently disabled") {
		t.Fatalf("unexpected private /follow reply: %+v", sender.sent)
	}

	// 2. Private chat /following lists both.
	sender.sent = nil
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 2,
		Message: &webhook.TelegramMessage{
			Chat: webhook.TelegramChat{ID: 1001, Type: "private"},
			Text: "/following@MyUmaBot",
		},
	}); err != nil {
		t.Fatalf("/following: %v", err)
	}
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].text, "Global (EN)") || !strings.Contains(sender.sent[0].text, "Japan (JP)") {
		t.Fatalf("unexpected /following reply: %+v", sender.sent)
	}

	// 3. Group non-admin rejected for /follow and /unfollow.
	sender.sent = nil
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 3,
		Message: &webhook.TelegramMessage{
			Chat: webhook.TelegramChat{ID: -100555, Type: "supergroup", Title: "Uma Group"},
			From: &webhook.TelegramUser{ID: 888},
			Text: "/follow en",
		},
	}); err != nil {
		t.Fatalf("group non-admin /follow: %v", err)
	}
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].text, "Only group administrators") {
		t.Fatalf("expected non-admin rejection, got: %+v", sender.sent)
	}
	if servers, _ := store.ListTelegramServersForChat(ctx, "-100555"); len(servers) != 0 {
		t.Fatalf("non-admin should not mutate subscriptions: %v", servers)
	}

	// 4. Group admin allowed for /follow en.
	sender.sent = nil
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 4,
		Message: &webhook.TelegramMessage{
			Chat: webhook.TelegramChat{ID: -100555, Type: "supergroup", Title: "Uma Group"},
			From: &webhook.TelegramUser{ID: 777},
			Text: "/follow en",
		},
	}); err != nil {
		t.Fatalf("group admin /follow: %v", err)
	}
	if servers, _ := store.ListTelegramServersForChat(ctx, "-100555"); len(servers) != 1 || servers[0] != server.EN {
		t.Fatalf("expected group subscribed to EN, got %v", servers)
	}

	// 5. Anonymous group admin (SenderChat.ID == Chat.ID) allowed for /unfollow en.
	sender.sent = nil
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 5,
		Message: &webhook.TelegramMessage{
			Chat:       webhook.TelegramChat{ID: -100555, Type: "supergroup", Title: "Uma Group"},
			SenderChat: &webhook.TelegramChat{ID: -100555, Type: "supergroup", Title: "Uma Group"},
			From:       &webhook.TelegramUser{ID: 1087968824, IsBot: true},
			Text:       "/unfollow en",
		},
	}); err != nil {
		t.Fatalf("anon admin /unfollow: %v", err)
	}
	if servers, _ := store.ListTelegramServersForChat(ctx, "-100555"); len(servers) != 0 {
		t.Fatalf("expected group unsubscribed by anonymous admin, got %v", servers)
	}

	// 6. /ping jp passes JP filter.
	sender.sent = nil
	if err := handler(ctx, webhook.TelegramUpdate{
		UpdateID: 6,
		Message: &webhook.TelegramMessage{
			Chat: webhook.TelegramChat{ID: 1001, Type: "private"},
			Text: "/ping jp",
		},
	}); err != nil {
		t.Fatalf("/ping jp: %v", err)
	}
	if pingFilter != server.JP || len(sender.sent) != 1 || !strings.Contains(sender.sent[0].text, "jp") {
		t.Fatalf("unexpected /ping jp result: filter=%q sent=%+v", pingFilter, sender.sent)
	}
}

func TestServerBroadcasterIsolation(t *testing.T) {
	ctx := context.Background()
	store := openTestAppDB(t)
	sender := &fakeSender{failFor: map[string]error{}}

	bEN := NewServerBroadcaster(server.EN, store, sender, nil)
	bJP := NewServerBroadcaster(server.JP, store, sender, nil)

	// 0 subscribers -> no error, no sends.
	if err := bEN.SendMessage(ctx, "hello"); err != nil {
		t.Fatalf("SendMessage(0 subs) error = %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("expected 0 sends, got %d", len(sender.sent))
	}

	// Subscribe 2 chats to JP; one fails -> partial success returns nil and delivers to healthy chat.
	_, _ = store.FollowTelegram(ctx, "111", server.JP, "private", "A")
	_, _ = store.FollowTelegram(ctx, "222", server.JP, "private", "B")
	sender.failFor["111"] = errors.New("bot was blocked by the user")

	if err := bJP.SendMessage(ctx, "[JP] update"); err != nil {
		t.Fatalf("partial failure should succeed overall, got err = %v", err)
	}
	if len(sender.sent) != 1 || sender.sent[0].chatID != "222" {
		t.Fatalf("expected delivery to chat 222 only, got %+v", sender.sent)
	}

	// All chats fail -> returns error.
	sender.sent = nil
	sender.failFor["222"] = errors.New("chat not found")
	if err := bJP.SendMessage(ctx, "[JP] update 2"); err == nil {
		t.Fatal("expected error when every subscribed chat fails")
	}
}
