# Changelog

All notable changes to this project appear in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

- Added champion and position autodetection through LCU champ select session reads.
- Added detected selection fields to `SyncResult` (`DetectedChampionID`, `DetectedPosition`, `DetectedQueueID`).
- Added item set apply flow with managed set upsert in LCU.
- Added staged item set block apply in LCU with ordered block support.
- Added summoner spell apply flow with Flash slot preservation behavior.
- Added rune page apply flow that reuses an `AutoBuild` page or creates one in LCU.
- Added watch orchestration (`Service.Watch`) and `lol-autobuild watch` command.
- Added LCU websocket event stream support with reconnect flow.
- Added browser-assisted Coachless token capture.
- Added persisted `sync` config settings for the local UI.
- Added local settings UI served from `127.0.0.1`.
- Added LCU connection status checks for the local UI.
- Added matchup-aware builds from one visible enemy: runes, summoner spells, and item stages now use Coachless matchup statistics when available.
- Added watcher triggers for local pick lock and explicit enemy selection changes.

### Changed

- Sync now logs its total duration, warnings, and error at info level, plus per-stage and Coachless request timings at debug level.
- Matchup sync now fetches rune, spell, and item statistics in parallel with at most four concurrent Coachless requests, while preserving the same applied build and deterministic error priority.
- Enemy selection in the local UI now accepts one champion. Clicking the selected champion clears the choice.
- Matchup builds prefer at least 1000 observations per count-based stage, use low-sample rows with a visible warning when no candidate reaches that floor, and fall back to one general build only when filtered data is entirely unavailable. Secondary rune trees use Coachless percentages and are selected by highest occurrence.
- Manual sync and watcher cycles now share one sync lock, and stale selections stop later LCU writes while preserving writes that already succeeded.
- `lol-autobuild watch` now syncs when the local pick locks or the UI enemy selection changes. It no longer syncs when the session timer enters `FINALIZATION`, and it does not sync from an initial snapshot that is already locked.
- `SyncRequest` no longer accepts manual champion or position input. Sync now relies on LCU detection.
- `ApplyItemSetRequest` now accepts staged `Blocks` and no longer accepts legacy flat `ItemIDs`.
- `lcu.enabled` now gates champion and position detection plus apply operations.
- LCU connection discovery now checks League process arguments first, then falls back to `lcu.lockfile_path`.
- Position detection now supports queue IDs `400`, `420`, `440`, and `3110`.
- Sync item recommendations now come from a single Coachless `GetRecommendedBuilds` call. The applied item set mirrors the site's `Starter` / `Core build` / `Late Game` blocks (grouped labels like `Starter | Early Game`, `Core Build & Boots (In Order)`, `3rd Item`, `Late Game`, with ` (Choose One)` suffixes) instead of stat-derived blocks.
- Runes and summoner spells now come from the same `GetRecommendedBuilds` response (builds[0], S-tier first). The recommend engine and its `recommendation.*` config keys are gone.
- `lol-autobuild sync` and `lol-autobuild watch` read `sync.dry_run` when callers omit the flag.
- Free Coachless users now default to the latest non-Premium patch and cannot request the newest Premium patch.
- The default command now opens the local settings UI.
- Release archives now use the `lol-autobuild` binary name and include README, license, and sample config.

### Removed

- Removed `--champion-id` CLI flag.
- Removed `--role` CLI flag.
- Removed the `recommendation` config section (`min_occurrence`, `top_items`, `top_spells`) and the local recommendation engine; Coachless `GetRecommendedBuilds` now provides curated builds directly.

### Fixed

- Successful matchup syncs now report `selected matchup build: vs <enemy>` in the sync warnings; they previously reported only the selected patch, which made them indistinguishable from a sync that used no matchup build.
- LCU champ select fetch failures (timeouts, HTTP errors, transport errors) now report a League Client request failure instead of an unavailable champ select, and preserve the underlying error details.
- Matchup rune pages no longer fall back systematically: secondary tree percentages are no longer compared to the 1000-observation count floor.
- LCU connection discovery now also offers the League process' own lockfile when process arguments cannot be parsed (some Windows setups return the caller's own command line for every process).
