# holyarrs contract fixtures

Synthetic data in the shapes HolyArrs **1.3.6** sends a plugin. Names, ids and
MBIDs are made up; nothing here comes from a real library.

How each shape was settled (static reading of the 1.3.6 source, then checked
against real rows in a live install's event and library databases):

| File | Source of the shape |
|---|---|
| `events/*.jsonl` | `plugins/events.go` `EventLine`; payload = `alerts.PluginPayload` (`alerts/webhook.go`): links replaced, full paths cut to their last name, people removed. Tracks from `alerts/music.go` `tracksOf` over `placed_slot_ids`, else `slot_ids`, else the download's slots, else the event's slot. |
| `import_done`, `import_partly_done` | `importer/shows_import.go` (one event per download). Partly done lists only the placed tracks. |
| `import_left_out` | Shape of a real 1.3.6 vinyl-rip import (side-numbered `A1`/`B1` files): `import_done` that placed track 01 and left two audio files as `skip`. |
| `by_hand` | `importer/manual.go:751`: one `import_done` per file, `by_hand: true`, `slot_ids` with one slot and **no** `placed_slot_ids` (confirmed on live 1.3.6 lines, 2026-11-29). |
| `by_hand_upgrade` | By hand over an album already held, as recorded live (2026-11-29): per file an `import_done` with `upgraded: true` and `old_*`/`new_*` fields, then a `file_replaced` (`manual.go:763`: `by_hand`, one track, `new_file_id`, no slot ids). Ids skip the events in between that the plugin did not ask for. |
| `upgraded` | `file_replaced` → `library.upgraded` (`alerts/plugin_events.go` `PluginOnlyEvents`), one per replaced file, `new_file_id` / `old_file_id`; tracks are the whole download's. |
| `adopted` | `library/adoptmusic.go` (new artist: albums/files/left_alone/id) and `library/reconcilemusic.go` (rescan that links found files). No tracks, no slots. |
| `stream` | catch-up then live: a repeated id (same event sent twice), blank and junk lines, an event the plugin did not ask for, and the `missed` line (`attachFeed`). |
| `api/albums_42.json` | `library/artistrefresh.go` `AlbumSummary` (`GET /titles/{id}/albums`). |
| `api/album_9001.json` | `music/routes_library.go` `GetAlbum` (`GET /albums/{id}`): `album` summary, `title_id`, and every Pressing (`PressingView`, tracks = `core/model` `PressingTrack`), the chosen one first. Pressing 19002 is a made-up digital edition whose lengths fit the 8 s golden clips. |
| `api/tracks_*.json` | `music/routes_tracks.go` `TrackView` + `shows.EpisodeSlot`, trimmed for a plugin (`discover.TrimEpisodeSlots`): no file details. |
| `api/library_folders.json` | `library/routes_folders.go` `FolderView`. |
| `api/titles_brief.json` | `mediafiles/titles_brief.go` `TitleBrief` (`GET /titles?brief=1`). |
| `api/downloads_view.json` | `downloads/routes_downloads.go` `DownloadRow` (`GET /downloads/view`, `downloads.read`) at **1.3.28**: an album download's row carries `title_id`, `kind: artist`, `album` and `episodes[]` (one per slot, `slot_id`, `track: true`); a film row beside it. |
| `api/import_check_album.json` | `plugins/hooks/import_check.go` `ImportCheckJob` (the `payload` of a `GET /plugin-hooks/import-check` job, op `check`) at **1.3.28**, as `cmd/holyarrs/plugin_import_check.go` `importCheckJob` fills it: `artist` = the title, `tracks[]` from `importer/check_reads.go` `albumTracks` (disc defaults to 1, `seconds` rounded, no recording id), `files[]` only where they sit in a granted folder (`folder` = the manifest's folder name, `path` inside it). |
| `api/title_42.json` | `discover/title_view.go` `TitleView` (`GET /titles/{id}`), only the fields the plugin reads plus a few neighbours; `versions[]` = `discover/title_versions.go` `VersionView` as `TrimForViewer` leaves it for a caller without Manage library (folder id and path blanked, `look_only` kept). Read at 1.3.13. |

Lines captured off a real plugin's stdin replace these once the dev-mode
recorder has seen each route (PLAN §7.2 package 0); the real captures stay in
the private corpus, these stay synthetic.
