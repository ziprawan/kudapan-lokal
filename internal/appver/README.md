# internal/appver

## Summary

`internal/appver` concurrently checks published Umamusume: Pretty Derby (Global) client versions across Windows (Steam), Android (Google Play), and iOS (Apple App Store). It also provides numeric semantic-version comparison utilities (`CompareSemVer`, `HighestSemVer`) and display formatting helpers used by the watcher and notification formatters.

---

## Responsibilities

- Query SteamCMD, Google Play Store HTML, and Apple iTunes Lookup API concurrently with per-platform error isolation.
- Normalize platform-specific release metadata (version strings vs. Steam build IDs, timestamps, download/installed sizes, release notes, and store URLs) into `VersionInfo`.
- Compare variable-length dot-separated numeric semantic versions and pick the highest version across mobile storefronts.
- Format canonical store labels, display identifiers (`build <id>` on Windows), and binary byte sizes.

---

## Files

| File | Role |
|---|---|
| [checker.go](./checker.go) | Platform constants, default store IDs/URLs, `VersionInfo`, `Update`, `CheckAllResult`, `Checker`, `Option`s, `CheckAll`, and display formatters |
| [steam.go](./steam.go) | `CheckWindows` fetching public branch `buildid`, update timestamp, and depot size/GID from SteamCMD info JSON |
| [playstore.go](./playstore.go) | `CheckAndroid` scraping Google Play details HTML (`AF_initDataCallback` JSON) for version, timestamp, and release notes |
| [appstore.go](./appstore.go) | `CheckIOS` querying Apple iTunes Lookup API with Unix timestamp cache-busting |
| [semver.go](./semver.go) | `CompareSemVer` and `HighestSemVer` for dot-separated numeric version strings |
| [checker_test.go](./checker_test.go) | Unit tests for all three storefront parsers, concurrent `CheckAll` partial errors, semver helpers, and formatting |
| [live_test.go](./live_test.go) | Opt-in live test (`UMA_LIVE_TEST=1`) querying real SteamCMD, Google Play, and iTunes endpoints |

---

## Core Types & API

### Constants & Defaults (`checker.go`)
- Platforms (`SupportedPlatforms` canonical order): `PlatformWindows = "Windows"`, `PlatformAndroid = "Android"`, `PlatformIOS = "iOS"`.
- Default store targets:
  - `DefaultSteamAppID = "3224770"`, `DefaultSteamDepotID = "3224771"`, `DefaultSteamAPIBaseURL = "https://api.steamcmd.net/v1/info"`
  - `DefaultAndroidPackageID = "com.cygames.umamusume"`, `DefaultGooglePlayBaseURL = "https://play.google.com/store/apps/details"`
  - `DefaultIOSAppID = "6480433538"`, `DefaultIOSCountry = "us"`, `DefaultITunesLookupBaseURL = "https://itunes.apple.com/lookup"`

### Data Models & Helpers
- `VersionInfo` — `Platform`, `Version`, `BuildID`, `ManifestGID`, `UpdatedAt`, `ReleaseNotes`, `DownloadBytes`, `SizeBytes`, `StoreURL`; methods `Identifier()`, `DisplayVersion()`, `StoreLabel()`.
- `Update` — Represents a detected platform update (`Platform`, `OldVersion`, `NewInfo`).
- `CheckAllResult` — `Versions map[string]VersionInfo`, `Errors map[string]error`.
- `StoreLabelForPlatform(platform)`, `FormatDisplayIdentifier(platform, id)`, `FormatByteSize(bytes)`.
- `CompareSemVer(a, b string) (int, bool)` / `HighestSemVer(versions ...string) string`.

### Checker
- `NewChecker(opts ...Option) *Checker` (default HTTP timeout: 20s).
- `Option`s: `WithHTTPClient`, `WithLogger`, `WithClock`, `WithSteamBaseURL`, `WithGooglePlayBaseURL`, `WithITunesBaseURL`, `WithSteamAppID`, `WithSteamDepotID`, `WithAndroidPackageID`, `WithIOSAppID`, `WithIOSCountry`.
- Methods: `CheckAll(ctx)`, `CheckWindows(ctx)`, `CheckAndroid(ctx)`, `CheckIOS(ctx)`.

---

## Storefront & SemVer Details

- **Windows (`steam.go`)**: Calls `GET <steamBaseURL>/<steamAppID>` (2 MiB limit), verifies `status == "success"`, reads `depots.branches.public.buildid` and `timeupdated` (falling back to `timebuildupdated`), and optionally enriches `ManifestGID`, `DownloadBytes`, and `SizeBytes` from `depots[steamDepotID].manifests.public`. `Identifier()` returns `BuildID` and `DisplayVersion()` prefixes `"build "`.
- **Android (`playstore.go`)**: Calls `GET <googlePlayBaseURL>?id=<pkg>&hl=en&gl=us` (8 MiB limit) with a desktop Chrome `User-Agent`, scans `AF_initDataCallback({ ... data: ...` script blocks for the JSON array whose `[1][2][77][0]` matches `androidPackageID`, extracts version (`[1][2][140][0][0][0]`), updated timestamp (`[1][2][145]`), and release notes (`[1][2][144][1][1]`, converting `<br>` to `\n` and HTML-unescaping). Rejects non-concrete `"Varies with device"` responses.
- **iOS (`appstore.go`)**: Calls `GET <itunesBaseURL>?id=<appID>&country=<country>&t=<unix>` (2 MiB limit) with `Cache-Control: no-cache` so Akamai serves fresh origin metadata; parses `version`, RFC3339 `currentVersionReleaseDate`, `releaseNotes`, `fileSizeBytes`, and `trackViewUrl`.
- **Concurrency (`CheckAll`)**: Queries all three platforms in parallel goroutines and records individual errors in `CheckAllResult.Errors` without aborting the other platforms.
- **SemVer (`semver.go`)**: Strips an optional leading `v`/`V`, requires pure ASCII numeric dot-separated segments, and zero-pads shorter segment lists when comparing (e.g., `"1.36"` equals `"1.36.0"`).

---

## Dependencies & Consumers

- **Internal dependencies**: *(none)*
- **External dependencies**: *(standard library only)*
- **Consumed by**:
  - [internal/notify](../notify/README.md) — Formats Telegram app version update messages.
  - [internal/watcher](../watcher/README.md) — Runs periodic store checks, tracks baselines, and auto-advances `savedata.json` `app_ver`.
  - [internal/discordbot](../discordbot/README.md) — Formats and broadcasts Discord app version updates.
  - [cmd/bot/main.go](../../cmd/bot/main.go) — Instantiates `Checker` and wires it into `watcher.Service`.
- **Module index**: [internal/README.md](../README.md)

---

## Testing

Run unit tests:

```bash
go test ./internal/appver/...
```

Run the live storefront check against SteamCMD, Google Play, and Apple iTunes:

```bash
UMA_LIVE_TEST=1 go test -v ./internal/appver/... -run TestLive
```
