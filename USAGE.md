# Advanced Usage

Technical reference for `lol-autobuild`.

For the short user guide, read [README.md](README.md). Portuguese version: [README.br.md](README.br.md).

## What it does

`lol-autobuild` runs a sync cycle that:

- Detects your current champion and position from the local LCU champ select session.
- Pulls Coachless' recommended build (runes, summoner spells, and item blocks) for your champion and position.
- Applies supported changes in LCU. Preview with `--dry-run` or `sync.dry_run: true`.

## Capability matrix

| Capability | Status | Notes |
| --- | --- | --- |
| Champion and position detection from LCU | Implemented | Detection runs against `/lol-champ-select/v1/session`. |
| Position detection queues | Implemented | Supported queue IDs: `400`, `420`, `440`, `3110`. |
| Enemy matchup selection | Implemented | Local UI only. Selects one visible enemy from `theirTeam`. |
| Coachless API ingestion | Implemented | Uses API-first flow from `https://api.coachless.gg`. |
| Item set apply | Implemented | Upserts a managed item set in LCU. |
| Summoner spells apply | Implemented | Applies two spells and preserves the current Flash slot when possible. |
| Rune page apply | Implemented | Reuses an existing `AutoBuild` rune page when possible. Otherwise creates one without deleting user pages. |
| Watch mode (`watch`) | Implemented | Syncs when your local pick locks, or when the UI enemy selection changes. |
| Local settings UI | Implemented | Opens a local browser page served from `127.0.0.1`. |
| Browser-assisted auth capture | Implemented | Opens Coachless login and stores tokens from the login response. |
| Manual auth fallback via environment | Implemented | Reads `COACHLESS_ACCESS_TOKEN`, optional refresh and exp fields from process env. |

## Prerequisites

- League Client running, with champ select available.
- A valid config file, starting from `config.example.yaml` when you need custom settings.
- `lcu.enabled: true` when you want detection and LCU apply operations.
- Coachless token access through one of these paths:
  - Token pair already stored in OS keyring.
  - Browser-assisted Coachless login.
  - Environment fallback with optional preload from `env_file.path`.

Environment variables for manual auth:

```bash
COACHLESS_ACCESS_TOKEN=...
COACHLESS_REFRESH_TOKEN=...
COACHLESS_ACCESS_TOKEN_EXP=...
```

`COACHLESS_REFRESH_TOKEN` and `COACHLESS_ACCESS_TOKEN_EXP` are optional.

## Local UI

The default command starts a local web server on `127.0.0.1`, opens your browser, and keeps running until you press `CTRL+C`.

```bash
lol-autobuild
```

Run the UI with a specific config file:

```bash
lol-autobuild ui --config ./config.example.yaml
```

The UI lets you:

- Change what sync updates: items, runes, and summoner spells.
- Select one visible enemy champion for Coachless matchup data. Click the selected champion again to clear the choice.
- Switch between live apply mode and preview mode.
- Run one sync.
- Start or stop the watcher. While it runs, a local pick lock or an explicit enemy selection change triggers a sync.
- Check the current League Client connection state.

The UI uses live apply mode when a config omits `sync.dry_run`. Set `sync.dry_run: true` for preview mode.

The API uses a per-run token in local URLs. The server does not listen on public network interfaces.

## Command reference

### `lol-autobuild`

Opens the local settings UI.

### `lol-autobuild ui`

Opens the local settings UI.

Flags:

- `--config string` (default `"config.yaml"`)

### `lol-autobuild sync`

Runs one synchronization cycle.

```bash
lol-autobuild sync --config ./config.example.yaml --dry-run
```

Flags:

- `--apply-items` (default `true`)
- `--apply-runes` (default `true`)
- `--apply-spells` (default `true`)
- `--config string` (default `"config.yaml"`)
- `--dry-run` (CLI uses `sync.dry_run` when you omit the flag)
- `--patch string` (empty = latest patch from Coachless)

### `lol-autobuild watch`

Watches LCU champ select events. It runs a synchronization cycle when your local pick locks, or when the local UI changes the selected enemy champion while the watcher is active. It does not sync when the session merely enters `FINALIZATION`, and it does not sync from an initial snapshot that is already locked.

```bash
lol-autobuild watch --config ./config.example.yaml --dry-run
```

Flags:

- `--apply-items` (default `true`)
- `--apply-runes` (default `true`)
- `--apply-spells` (default `true`)
- `--config string` (default `"config.yaml"`)
- `--dry-run` (CLI uses `sync.dry_run` when you omit the flag)
- `--patch string` (empty = latest patch from Coachless)

`watch` establishes a baseline when it connects and then waits for your local pick to lock or for an explicit enemy selection change. It does not run a sync cycle at startup. A failed cycle is not retried until a new trigger arrives.

CLI `sync` and `watch` use `sync.dry_run` when you omit `--dry-run`. Pass `--dry-run` to preview or `--dry-run=false` to apply LCU changes from the CLI.

## Config reference

`config.example.yaml` follows this structure:

| Key | Type | Default in code | Purpose |
| --- | --- | --- | --- |
| `log_level` | string | `info` | Global log level. |
| `coachless.api_base_url` | string | `https://api.coachless.gg` | Coachless API base URL. |
| `coachless.timeout_seconds` | int | `20` | Coachless request timeout. |
| `auth.auto_enabled` | bool | `true` | Enables browser-assisted Coachless token capture. |
| `auth.manual_fallback_enabled` | bool | `true` | Enables env-based fallback source. |
| `auth.token_skew_seconds` | int | `30` | Token validity skew before expiry. |
| `env_file.path` | string | `""` | Optional path to `.env` file loaded before bootstrap. |
| `secrets.service_name` | string | `lol-autobuild` | OS keyring service name. |
| `lcu.enabled` | bool | `false` | Enables LCU detection and apply paths. |
| `lcu.lockfile_path` | string | `""` | Optional lockfile fallback path. |
| `sync.patch` | string | `""` | Patch label used by the local UI. Empty means latest. |
| `sync.patch_additions_mode` | string | `auto` | Patch range mode. `auto` keeps the Coachless access rule; `manual` uses `sync.patch_additions`. |
| `sync.patch_additions` | int | `2` | Previous patch count used when `sync.patch_additions_mode` is `manual`. Valid range: `0` to `4`. |
| `sync.league_tier_preset` | string | `emerald_plus` | Rank sample sent to Coachless. Valid values: `gold_plus`, `platinum_plus`, `emerald_plus`, `diamond_plus`, `master_plus`. |
| `sync.regions` | int list | `[]` | Coachless regions. Empty means all regions. Valid values: `0` BR, `1` EUNE, `2` EUW, `3` JP, `4` KR, `5` LAN, `6` LAS, `7` ME, `8` NA, `9` OCE, `11` RU, `12` SG, `14` TR, `15` TW, `16` VN. |
| `sync.apply_items` | bool | `true` | Local UI setting for item set apply. |
| `sync.apply_runes` | bool | `true` | Local UI setting for rune page apply. |
| `sync.apply_spells` | bool | `true` | Local UI setting for summoner spell apply. |
| `sync.keep_flash` | bool | `true` | Keep your current Flash slot when applying summoner spells. |
| `sync.dry_run` | bool | `false` | Local UI mode. Use `true` for preview. |
| `watch.debounce_millis` | int | `500` | Debounce window after a local lock or enemy selection trigger. |
| `watch.reconnect_delay_millis` | int | `1000` | Delay before websocket reconnect attempts. |

When `env_file.path` is set, the CLI loads that file before service bootstrap. Relative paths resolve from the config file directory. Existing process environment variables keep precedence over values from the file. Startup fails if the configured file does not exist.

LCU connection discovery tries League process args first (`--app-port`, `--remoting-auth-token`, optional `--app-protocol`), then falls back to `lcu.lockfile_path`.

## Matchup builds

When you select one visible enemy in the local UI, sync sends that champion as `matchupChampionIds` to every enabled Coachless statistics request: runes, summoner spells, and items. The app prepares the whole filtered build before it writes anything.

The filtered build is deterministic but approximate. A candidate needs at least 1000 observed games, and the app ranks candidates by WPA, then occurrence, then ID. Coachless does not document this threshold as a matchup guarantee, so treat the result as a data-driven suggestion, not a legality or win-rate proof for your game.

If a required filtered stage has no reliable candidate, or a Coachless request fails, the app falls back to one general recommendation for all enabled components. The sync report shows `RecommendationSource = general_fallback` and a warning. A filtered build is never presented as an official Coachless matchup build.

Matchup data depends on your Coachless access. Free tokens use the latest non-Premium patch when the patch setting is blank; requesting the newest Premium patch or manual patch additions returns an error.

## Operational limits

- Sync requires a working LCU connection, even in dry-run mode, because champion and position detection runs first.
- Sync fails early when champ select is unavailable, champion is not selected, or the queue is not in the supported position-detection list.
- When apply fails for one subsystem, the service keeps running the others and reports warnings in `SyncResult`.
- Watch mode triggers on your local pick locking, or on an explicit enemy selection change from the UI. It never triggers on the champ select phase alone, and it does not sync from an initial snapshot that is already locked.
- Watch mode establishes a baseline at connect. A reconnect during a proven session can catch up at most one missed lock.
- Watch mode attempts one sync per trigger. A failed cycle is not retried until a new trigger arrives.
- Manual sync and watcher cycles share one sync lock. Manual sync returns "Another sync is already running" while a cycle is active; watcher work waits for the lock and uses the latest valid selection.
- The local UI and CLI read the `sync` config section. CLI flags override patch, apply, and dry-run fields.
- Enemy matchup selection is UI session state. It is not saved to config, does not force sync while the watcher is stopped, and is not exposed as a CLI flag. It is cleared on a new champ select session but kept when an anonymous session later receives its game ID.
- If champ select changes during a cycle, the app stops later writes and keeps the writes that already succeeded. LCU writes cannot be undone automatically.
- Free Coachless tokens use the latest non-Premium patch when the patch setting is blank. Requesting the newest Premium patch or manual patch additions returns an error.
- Rune page apply reuses a deletable `AutoBuild` page or creates one without deleting user pages. If replacing a managed page fails after delete, the app attempts to restore that page and reports the failure context.
- Browser-assisted auth capture watches the Coachless login response and stores the token pair.
