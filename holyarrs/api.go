package holyarrs

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// AlbumSummary is one entry of GET /api/v1/titles/{id}/albums (needs
// library.read): library/artistrefresh.go AlbumSummary at 1.3.6.
type AlbumSummary struct {
	ID             int64      `json:"id"`
	MBID           string     `json:"mbid"`
	Name           string     `json:"name"`
	Type           string     `json:"type"`
	SecondaryTypes []string   `json:"secondary_types"`
	Disambiguation string     `json:"disambiguation,omitempty"`
	ReleaseDate    *time.Time `json:"release_date,omitempty"`
	Included       bool       `json:"included"`
	KeepUpToDate   bool       `json:"keep_up_to_date"`
	Dropped        bool       `json:"dropped,omitempty"`
	Pressings      int        `json:"pressings"`
	Pressing       string     `json:"pressing,omitempty"`
	PressingID     int64      `json:"pressing_id,omitempty"`
	Tracks         int        `json:"tracks"`
	InLibrary      int        `json:"in_library"` // tracks with a file in the main Version
	Missing        int        `json:"missing"`
	BetterWanted   int        `json:"better_wanted"`
	NotOutYet      int        `json:"not_out_yet"`
	State          string     `json:"state"` // not_included, not_out_yet, missing, partial, complete, no_tracks, not_kept
}

// Year is the album's release year, 0 when unknown.
func (a AlbumSummary) Year() int {
	if a.ReleaseDate == nil {
		return 0
	}
	return a.ReleaseDate.Year()
}

// AlbumTracks is GET /api/v1/albums/{id}/tracks (needs library.music.read).
type AlbumTracks struct {
	AlbumID int64   `json:"album_id"`
	Tracks  []Track `json:"tracks"`
}

// Track is one track of an album (music/routes_tracks.go TrackView).
type Track struct {
	ID           int64             `json:"id"`
	Disc         int               `json:"disc"`
	Number       int               `json:"number"`
	Name         string            `json:"name,omitempty"`
	LengthMS     *int              `json:"length_ms,omitempty"`
	RecordingID  string            `json:"recording_id,omitempty"`
	ReleaseDate  *time.Time        `json:"release_date,omitempty"`
	KeepUpToDate bool              `json:"keep_up_to_date"`
	Dropped      bool              `json:"dropped,omitempty"`
	IDs          map[string]string `json:"ids"`
	Slots        []Slot            `json:"slots"`
}

// Slot is one Version's place for a track (shows.EpisodeSlot). For a plugin
// HolyArrs strips the file details: only the id, version, state and file id
// arrive (discover.TrimEpisodeSlots). From 1.3.18 a slot whose file sits in
// a folder the owner granted this plugin also carries PluginFile (where it
// is) and File without its Library path (discover.AddPluginFiles).
type Slot struct {
	ID         int64       `json:"id"`
	Version    string      `json:"version"`
	VersionID  int64       `json:"version_id"`
	State      string      `json:"state"`
	StateLabel string      `json:"state_label"`
	FileID     *int64      `json:"file_id,omitempty"`
	GoodEnough bool        `json:"good_enough"`
	PluginFile *PluginFile `json:"plugin_file,omitempty"`
	File       *SlotFile   `json:"file,omitempty"`
}

// PluginFile is where a plugin finds a file: Path (forward slashes) under
// its granted folder Folder, i.e. HOLYARRS_PLUGIN_FOLDER_<FOLDER>
// (shows.PluginFile).
type PluginFile struct {
	Folder string `json:"folder"`
	Path   string `json:"path"`
}

// SlotFile is the part of a linked file's record the plugin reads. HolyArrs
// sends mediafiles.File, which has no JSON names ("Size").
type SlotFile struct {
	Size int64 `json:"Size"`
}

// AlbumDetail is GET /api/v1/albums/{id} (needs library.music.read):
// music/routes_library.go GetAlbum at 1.3.6. Only the Pressings are read.
type AlbumDetail struct {
	TitleID   int64      `json:"title_id"`
	Pressings []Pressing `json:"pressings"`
}

// Pressing is one edition of an album (a MusicBrainz release) with its
// tracks: music/routes_library.go PressingView. One is chosen; its tracks
// are the album's tracks.
type Pressing struct {
	ID             int64           `json:"id"`
	MBID           string          `json:"mbid"`
	Name           string          `json:"name"`
	Status         string          `json:"status"`
	Country        string          `json:"country,omitempty"`
	Date           string          `json:"date,omitempty"`
	Disambiguation string          `json:"disambiguation,omitempty"`
	Formats        []string        `json:"formats"`
	TrackCount     int             `json:"track_count"`
	Chosen         bool            `json:"chosen"`
	Tracks         []PressingTrack `json:"tracks"`
}

// PressingTrack is one track of a Pressing (core/model PressingTrack).
type PressingTrack struct {
	ID          string `json:"id"`
	RecordingID string `json:"recording_id"`
	Disc        int    `json:"disc"`
	Number      int    `json:"number"`
	Position    int    `json:"position"`
	Name        string `json:"name"`
	LengthMS    int    `json:"length_ms,omitempty"`
}

// Label names a Pressing for people, as HolyArrs does on the album page:
// "Name (2020, XW, Digital Media, 12 tracks)".
func (p Pressing) Label() string {
	var bits []string
	if len(p.Date) >= 4 {
		bits = append(bits, p.Date[:4])
	}
	if p.Country != "" {
		bits = append(bits, p.Country)
	}
	if f := joinFormats(p.Formats); f != "" {
		bits = append(bits, f)
	}
	if p.Disambiguation != "" {
		bits = append(bits, p.Disambiguation)
	}
	n := p.TrackCount
	if n == 0 {
		n = len(p.Tracks)
	}
	if n == 1 {
		bits = append(bits, "1 track")
	} else if n > 1 {
		bits = append(bits, strconv.Itoa(n)+" tracks")
	}
	if len(bits) == 0 {
		return p.Name
	}
	return p.Name + " (" + strings.Join(bits, ", ") + ")"
}

// joinFormats is the formats per disc, repeats counted: "2×CD".
func joinFormats(fs []string) string {
	var out []string
	for i := 0; i < len(fs); {
		j := i
		for j < len(fs) && fs[j] == fs[i] {
			j++
		}
		if fs[i] != "" {
			if j-i > 1 {
				out = append(out, strconv.Itoa(j-i)+"×"+fs[i])
			} else {
				out = append(out, fs[i])
			}
		}
		i = j
	}
	return strings.Join(out, " + ")
}

// LibraryFolder is one entry of GET /api/v1/library-folders (needs
// files.folders.read): library/routes_folders.go FolderView. Path is
// HolyArrs' own path, which is the folder grant's path only when the owner
// granted the same folder.
type LibraryFolder struct {
	ID       int64  `json:"id"`
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	Health   string `json:"health"`
	LookOnly bool   `json:"look_only"`
}

// TitleDetail is the part of GET /api/v1/titles/{id} (needs library.read)
// the plugin reads: discover/title_view.go TitleView at 1.3.13. For a
// caller without Manage library HolyArrs blanks each Version's folder id
// and path (TrimForViewer) but keeps look_only.
type TitleDetail struct {
	ID       int64          `json:"id"`
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Versions []TitleVersion `json:"versions"`
}

// TitleVersion is one wanted copy of a title (discover.VersionView).
type TitleVersion struct {
	ID       int64 `json:"id"`
	Main     bool  `json:"main"`
	LookOnly bool  `json:"look_only"`
}

// Writable says whether HolyArrs may change the title's files: its main
// Version (else its first) is in a Library folder that isn't look-only.
// No Version: false.
func (t TitleDetail) Writable() bool {
	if len(t.Versions) == 0 {
		return false
	}
	v := t.Versions[0]
	for _, x := range t.Versions {
		if x.Main {
			v = x
			break
		}
	}
	return !v.LookOnly
}

// TitleBrief is one entry of GET /api/v1/titles?brief=1 (needs
// library.read). The list has no paging, sort or kind filter and no added
// date at 1.3.6; ids grow as titles are added.
type TitleBrief struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Card is a Home widget (PUT /api/v1/plugin-hooks/home-widget, needs
// pages.home-widget): plain data, title and rows up to 200 characters, at
// most 20 rows, no < or >, links to HolyArrs pages only (hooks/validate.go).
type Card struct {
	Title string    `json:"title"`
	Rows  []CardRow `json:"rows"`
}

// CardRow is one line of a Card.
type CardRow struct {
	Text    string `json:"text"`
	Sub     string `json:"sub,omitempty"`
	TitleID int64  `json:"title_id,omitempty"`
	Link    string `json:"link,omitempty"`
}

// Page is one plugin page (PUT /api/v1/plugin-hooks/pages, needs pages.add):
// id [a-z][a-z0-9-]{0,29}, title up to 200 characters, an .html file.
type Page struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	File  string `json:"file"`
}

// HookJob is one piece of work from a long-poll hook (hooks.Job). For pages
// the op is "file" with payload {"path": "..."}.
type HookJob struct {
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// FileAnswer is the answer to a page "file" job (hooks.FeedAnswer). Body is
// sent as base64 by encoding/json.
type FileAnswer struct {
	Status int    `json:"status"`
	Type   string `json:"type,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

// PagePath is the file a page "file" job asks for.
func PagePath(j HookJob) (string, error) {
	var p struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return "", err
	}
	return p.Path, nil
}
