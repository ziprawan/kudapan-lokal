# internal/server

Shared zero-dependency package defining canonical game server identifiers (`en`, `jp`) and the unified `${DATA_PATH}` directory layout.

## Key Exports
- `server.ID` constants: `EN` (`"en"`, `"Global (EN)"`, `"[EN]"`), `JP` (`"jp"`, `"Japan (JP)"`, `"[JP]"`), `Supported`.
- `Parse(raw)` (`en`/`global`, `jp`/`japan`) and `ParseFollowTargets(raw)` (`en`, `jp`, `all`/`both`).
- `NewPaths(dataPath)` resolving:
  - `${DATA_PATH}/{en,jp}/manifest.db`
  - `${DATA_PATH}/{en,jp}/master.mdb`
  - `${DATA_PATH}/{en,jp}/dat`
  - `${DATA_PATH}/state.json`
  - `${DATA_PATH}/app.db`
  - `${DATA_PATH}/bot.log`
