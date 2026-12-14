# Music Checks

A HolyArrs plugin that checks your music after it arrives, and (HolyArrs 1.3.18 or later, with your download folder) before it is imported. The checks only read your files. Its page offers one-press fixes (choose another pressing, turn a release down and search for another, rescan and re-check), and nothing happens until you press one. It never deletes or moves a file.

## What it checks

For each album HolyArrs imports, upgrades or finds in a Library folder, once its files have settled (about 2 minutes after the last one lands, so a by-hand import of 12 tracks is one check):

1. **Files**: every file decodes from start to end. FLAC, MP3, Ogg Vorbis and WAV are fully decoded; Opus and M4A get a container check. Other formats (APE, WavPack, AIFF, WMA, DSF) are found and counted but not verified.
2. **Track count and lengths**: the files match the pressing HolyArrs picked. This catches 30-second previews, missing or extra tracks and the wrong edition. When the lengths are off but every file plays and another pressing of the album fits them (a remaster, another country's edition), the album is unsure, not failed, and the reason names that pressing so you can choose it on the album page. The same goes when the files' MusicBrainz release tags name another pressing and the folder holds more of its files than HolyArrs linked. Two neighbouring tracks that are off by equal and opposite amounts (the split point between them moved, no audio missing) are unsure too.
3. **Recording tags**: each file's MusicBrainz recording ID (Vorbis `MUSICBRAINZ_TRACKID`, ID3 UFID, MP4 "MusicBrainz Track Id", as Picard writes them) against the recording HolyArrs expects for its track. An MP3 with a second UFID frame (some taggers store the release track ID in one) is read by the frame MusicBrainz owns, every time. Every format with tags is covered, M4A and Opus too; no decoding and no AcoustID key. A file tagged as another recording makes the album unsure, never failed. It says where the recording is from: another track of the album (the files are swapped), or the release the files' own tags name (their MusicBrainz album ID), spelled out with year, country and media, and whether that is another pressing of this album (the pressing is named from HolyArrs when it lists it) or another album. Recordings from another album make the next step *Turn down and search* (or *Fix at the source* in a look-only folder), since retagging can't fix them. When every file is tagged as one other pressing of this album, its recordings as HolyArrs lists them and as many tracks, the next step is *Use pressing* instead (not for damaged files, or lengths that don't fit it). A missing ID, an unreadable tag, and an ID MusicBrainz has since merged into the expected one (the right song, a stale tag: retag it) are notes: the album keeps its result and is listed under *Recording tags*. When HolyArrs holds the merged-away ID instead, refresh the artist. A different ID is looked up on MusicBrainz (at most one call a second, answers cached) to tell a merge from another recording; if MusicBrainz can't be reached it is reported as different and looked up again on the next sweep pass. Albums checked before 0.18.0 have their tags read once, by themselves, during the sweep hours. The import check doesn't read them.
4. **Recordings** (optional, with AcoustID keys): the audio fingerprints match the recordings HolyArrs expects. Only for the fully decoded formats.

Each album ends up **pass**, **fail** or **unsure**. Unsure means the plugin could not tell, for example when the files could not be found (the sweep looks again for those on its next pass) or when they fit, or are tagged as, another pressing. It also covers an import that left audio files from the download unplaced while some of the album's tracks still have no file, even when the files that were placed are fine. It is shown, never messaged.

**Which files**: on HolyArrs 1.3.18 or later the plugin checks the very files HolyArrs linked to each track, which HolyArrs tells it about for files inside the folders you gave it. If HolyArrs linked the wrong file (a remix in the album track's place, say), the length check says so and names what the file is tagged as. Tracks whose file is outside those folders, and older HolyArrs versions, fall back to finding the files by artist and album folder names and the files' tags and sizes.

A slow **sweep** also checks the music you already have, newest artists first, during the sweep hours. Imports always go first. An album whose files have not changed since its last check is skipped. If a music folder can't be read at all (a network share dropping out), the check waits and runs again a few minutes later instead of giving a verdict.

## Before import

Give it your download folder (where your download clients save) and it checks each finished music download before HolyArrs imports it, through HolyArrs' import check. It runs the same checks on only the files HolyArrs lists for that download, so other downloads in a shared folder are never read. With the downloads permission it finds the album the download is for, so lengths are checked to the millisecond, recordings with AcoustID, and other pressings are recognised.

- **Damaged files or the wrong lengths**: the download is turned down and HolyArrs searches again.
- **Unsure** (the files fit another pressing, say): the download waits in Review for you (Manage › Downloads › Review). The Music checks page lists it with buttons: **Use pressing and import** chooses the pressing the files fit, then imports them; **Import anyway** imports them as they are. Both ask for a second press, and the files go in without another check before import (HolyArrs lets a person's import past the check); the plugin checks them once they are in the library. To turn the download down or search again, use its card in Review.
- **Fine**: it imports as usual. So does a download holding only some of the tracks (HolyArrs searches for the rest itself), a film or show, and audio in a format the plugin can't verify.
- After two turned-down downloads of one album in a week, the next bad one waits in Review instead, so a run of bad releases can't keep HolyArrs searching.
- If it can't check a download in time (HolyArrs waits 10 minutes; the plugin answers within 9), or none of its files are in a folder the plugin may read, or a file can't be read (permission, disk or mount error: that says nothing about the file, so it is never turned down for it), it tells HolyArrs it couldn't check. HolyArrs then imports it, unless you turned on *Hold downloads when it can't check them*.

An import check goes ahead of any library check, which runs again afterwards. Each answer is listed on the Music checks page; downloads held for you there have the buttons above.

## What it tells you

- **Failed imports** go to every Alert that has *Plugin messages* ticked. A batch waits 5 minutes after its first fail and then goes as one message, at most 15 messages an hour (HolyArrs allows 20).
- **The sweep and albums found in a Library folder** (adopts: a rescan can find hundreds) go in one summary a day, never a message per album. Under its counts, a line counts the library's albums with recording-tag issues, when there are any. It goes after the sweep's hours end, and waits while found albums are still being checked so a rescan's whole batch is in one message (a day at most).
- **The Home widget** shows totals, where the sweep is, and the latest fails.
- **The Music checks page** lists every unsure and failed album, and passed albums with recording-tag notes (problem *Recording tags*, next step *Retag the files*), with the reason, two scores and numbered buttons for what to do next. **Album** (0-100) is how much of the album is whole: a damaged or cut-short file, a track missing from a download or another recording costs a whole track, a wrong length or a file not found half, one side of a moved split a quarter, and a length another pressing explains nothing. **Files** (0-100) is the share of checked files that decode cleanly. Albums checked before 0.16.0 show an estimate (≈) worked out from the stored reason until they are re-checked. Order the list by quick fixes, worst first (Album score), most damaged files first (Files score), newest, or artist; filter it by result, problem and next step. Filters and orders cover every finding: about 3,000 fit HolyArrs' 1 MB page limit, and past that the last ones in quick-fixes order are counted rather than shown. The buttons, in order:
  - **Use this pressing** when the files fit, or are tagged as, another pressing of the album. One press chooses it, rescans the artist so HolyArrs links the files to it, and asks for a re-check that waits until the files are linked (up to 15 minutes).
  - **Turn down and search**, for other fails, and for albums whose files are tagged as recordings from another album (retagging can't fix those). It only appears when the album's Library folder isn't look-only, since HolyArrs can't replace files there. It first looks up the release HolyArrs grabbed for the album and names it; then one press turns it down and searches for another. The search never grabs: you pick a release on the album's page.
  - **Rescan and re-check** (HolyArrs looks at the folder again, then the plugin checks the album once the files are linked), and **Re-check** alone (the plugin checks the album again even if its files haven't changed). Re-checks you ask for go ahead of the nightly sweep.

  Use this pressing and Turn down and search ask for a second press. Each button calls HolyArrs through the page with the plugin's permission *and* your own, so someone without the right can't use it. The result shows under the buttons. Re-check works for 10 minutes after the page is opened, because the page's own address expires; open it again after that. A re-check's fail is shown on the page, not messaged.

## Settings

| Setting | Default | |
|---|---|---|
| AcoustID application key | — | Optional. Without it the recording check is skipped. |
| AcoustID user key | — | From acoustid.org/api-key. AcoustID requires it from 1 January 2027. |
| What to check | Files, lengths and AcoustID | Or *Files only*, *Files and track lengths*. |
| Trust recording tags | off | A file tagged with the expected MusicBrainz recording passes without a lookup. |
| MusicBrainz server | musicbrainz.org | Optional. Your own mirror or caching proxy, by name (`mb.example.lan`; `https://` and `/ws/2` are added). Add the same name under the plugin's *Hosts of your own*: HolyArrs lets plugins reach names, never IP addresses. musicbrainz.org is held to one call a second; your own server is not, so it sets its own pace. |
| Sweep: albums an hour | 30 | 0 turns the sweep off. |
| Sweep hours | 01-07 | `start-end` in 24-hour time, such as `22-06`, or `all`. Server clock. |
| Send messages | on | Off: widget and page only. |
| Check downloads before import | Check and act | *Check only, always import* checks and lists what it would have done; *Off* doesn't check downloads. Needs a download folder. |

A setting it cannot read falls back to its default and is noted in the plugin's log. The log never shows the value.

## Access

- **Folders**: `music` (required, read only) and `more_music` (optional second Library folder, read only); `downloads`, `more_downloads` and `other_downloads` (optional download folders, read only, for checks before import).
- **Hosts**: `api.acoustid.org`, only when the AcoustID keys are set; `musicbrainz.org` (0.18.0; or the server you set under *MusicBrainz server*), only to look up a recording ID a file is tagged with when it differs from the expected one.
- **Permissions**: `library.read` (albums, tracks, the artist's folder kind), `library.change` (the page's Rescan and Search buttons; it covers choosing a pressing), `downloads.read` (finds the album a download is for), `downloads.releases.change` (the page's Turn down button), `downloads.change` (the page's Import anyway and Use pressing and import buttons on held downloads: Import again, nothing else), `sources.import-check` (answers HolyArrs' check before import), `alerts.webhooks.send` (messages), `pages.home-widget`, `pages.add`. The plugin itself only reads: the `change` permissions are used only by buttons you press, and an import check only answers pass, review or reject.
- **Events**: `library.import`, `library.upgraded`, `library.adopted`.

## Notes

- State lives in the plugin's data folder and is saved after every step, so a stop at any moment loses nothing. A check that was cut short runs again on the next start, at most 3 times.
- HolyArrs replays events it sent while the plugin was stopped. Anything older than its 1000-event window is picked up by the sweep, so with the sweep off a long outage can miss imports.
- Hands-off imports that send no event are only seen by the sweep.

## Building

```sh
go vet ./... && go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -mod=readonly -o build/amd64/plugin .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -mod=readonly -o build/arm64/plugin .
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -mod=readonly -o build/armv7/plugin .
```

Licence: MIT.
