# internal/webhook

## Summary

`internal/webhook` provides the HTTP webhook server for `kudapan_lokal`, exposing health checks, Telegram Bot API update ingestion, and Discord HTTP Interactions handling. It enforces request size limits, constant-time Telegram secret token checks, Discord Ed25519 signature verification, and graceful shutdown.

---

## Responsibilities

- Expose `GET /api/healthz`, `POST /api/webhook/telegram`, and `POST /api/webhook/discord`, returning HTTP `503 Service Unavailable` for unconfigured platform handlers.
- Authenticate Telegram webhook deliveries via `X-Telegram-Bot-Api-Secret-Token` and dispatch custom `OnUpdate` callbacks or a built-in `/ping` responder.
- Authenticate Discord HTTP Interactions via Ed25519 (`X-Signature-Ed25519` + `X-Signature-Timestamp`), answer Discord `PING` verification with `PONG`, and route slash commands through a thread-safe registry.
- Enforce a 1 MiB body limit, HTTP timeouts, and bounded 5-second graceful shutdown on context cancellation.

---

## Files

| File | Role |
|---|---|
| [server.go](./server.go) | `Config`, `Server`, route registration, 1 MiB body reader, JSON helper, HTTP timeouts, and graceful `Run` lifecycle |
| [telegram.go](./telegram.go) | `ChatSender` interface, Telegram update models, `TelegramConfig`, `TelegramHandler`, secret verification, and default `/ping` handling |
| [discord.go](./discord.go) | Discord API v10 interaction types, Ed25519 key parsing/verification, `DiscordConfig`, `DiscordHandler`, and thread-safe command registry |
| [webhook_test.go](./webhook_test.go) | Unit tests for server routes/503s, Telegram secret & `/ping` handling, Discord Ed25519 verification, PING/PONG, and command dispatch |

---

## Core Types & API

### HTTP Server (`server.go`)
- `Config` (`ListenAddr`, `TelegramHandler`, `DiscordHandler`, `Logger`).
- `Server`:
  - `NewServer(cfg Config) (*Server, error)`
  - `(*Server).Handler() http.Handler`
  - `(*Server).Addr() net.Addr`
  - `(*Server).Run(ctx context.Context) error`

### Telegram Webhook (`telegram.go`)
- `ChatSender` interface: `SendMessageToChat(ctx context.Context, chatID, text string) error`.
- Models: `TelegramUpdate`, `TelegramMessage`, `TelegramUser`, `TelegramChat`.
- `TelegramUpdateFunc func(ctx context.Context, update TelegramUpdate) error`.
- `TelegramConfig` (`SecretToken`, `Sender`, `OnUpdate`, `PingMessage`, `Logger`).
- `NewTelegramHandler(cfg TelegramConfig) *TelegramHandler` (implements `http.Handler`).

### Discord HTTP Interactions (`discord.go`)
- Constants:
  - Interaction types: `DiscordInteractionPing = 1`, `DiscordInteractionApplicationCommand = 2`.
  - Response types: `DiscordResponsePong = 1`, `DiscordResponseChannelMessageWithSource = 4`.
- Models: `DiscordInteraction`, `DiscordInteractionMember`, `DiscordInteractionData` (`StringOption(name)`), `DiscordInteractionOption`, `DiscordInteractionResolved`, `DiscordResolvedRole`, `DiscordResolvedChannel`, `DiscordInteractionResponse`, `DiscordInteractionResponseData`.
- `DiscordCommandFunc func(ctx context.Context, ix DiscordInteraction) DiscordInteractionResponse`.
- Crypto helpers: `ParseDiscordPublicKey(hexKey string) (ed25519.PublicKey, error)`, `VerifyDiscordSignature(pubKey, signatureHex, timestamp, body) bool`.
- `DiscordConfig` (`PublicKeyHex`, `PublicKey`, `Commands`, `Logger`).
- `NewDiscordHandler(cfg DiscordConfig) (*DiscordHandler, error)` and `(*DiscordHandler).RegisterCommand(name, fn)`.

---

## HTTP Routes & Security Details

| Route | Method | Behavior |
|---|---|---|
| `/api/healthz` | `GET` | Always returns `200 OK` with `{"status":"ok"}` |
| `/api/webhook/telegram` | `POST` | Dispatches to `TelegramHandler`, or returns `503` if nil |
| `/api/webhook/discord` | `POST` | Dispatches to `DiscordHandler`, or returns `503` if nil |

- **Body & Server Limits**: All webhook requests enforce a 1 MiB body limit (`413 Request Entity Too Large`). The HTTP server sets `ReadHeaderTimeout: 10s`, `ReadTimeout: 30s`, `WriteTimeout: 30s`, `IdleTimeout: 60s`, and shuts down gracefully with a 5-second timeout when `ctx` is canceled.
- **Telegram Verification**: When `SecretToken` is set, compares `X-Telegram-Bot-Api-Secret-Token` with `subtle.ConstantTimeCompare` (`401` on mismatch). If `OnUpdate` is nil, built-in handling strips any `@botname` suffix from commands and replies to `/ping` using `PingMessage()` (or `"Pong!"`).
- **Discord Verification**: Validates `ed25519.Verify(pubKey, timestamp || rawBody, sig)` (`401` on failure). Automatically replies `{ "type": 1 }` to `PING` interactions and includes a built-in `/ping` command (overridable via `RegisterCommand`); unknown commands return `"Command not implemented yet."`.

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/discordbot](../discordbot/README.md) — Registers `/ping`, `/notify-event`, and `/notify-resource` handlers on `*webhook.DiscordHandler` and inspects `DiscordInteraction` payloads.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Builds and runs `webhook.Server` alongside the watcher and Discord scheduler.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

```bash
go test ./internal/webhook/...
```
