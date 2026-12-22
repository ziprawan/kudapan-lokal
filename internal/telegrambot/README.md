# internal/telegrambot

Dynamic Telegram slash-command handler and per-server multi-chat broadcaster backed by `internal/appdb`.

## Commands
- `/ping [en|jp]` — shows uptime, next check time, and per-server `RES-VER`, `APP-VER` (including JP pinned vs. storefront version), and game download sizes.
- `/follow <en|jp|all>` — subscribes the current chat (always allowed in private chats; restricted to group admins and anonymous group admins in groups/supergroups).
- `/unfollow <en|jp|all>` — removes subscriptions for the current chat.
- `/following` — lists servers currently followed by this chat.
- `/help` — displays command usage.

## Broadcaster
`ServerBroadcaster` implements `notify.Notifier` per `server.ID`, delivering updates to all chats subscribed to that server while isolating individual chat send failures.
