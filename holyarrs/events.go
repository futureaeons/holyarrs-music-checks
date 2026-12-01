// Package holyarrs is the plugin's side of the HolyArrs 1.3.6 contract: the
// event lines on stdin and the few API routes the auditor calls. Shapes are
// read from the HolyArrs source at tag 1.3.6 (alerts/webhook.go Payload,
// plugins/events.go EventLine, music/routes_tracks.go, library/artistrefresh.go
// AlbumSummary, library/routes_folders.go FolderView). Unknown fields are
// ignored everywhere, so a newer HolyArrs that adds fields still parses.
package holyarrs

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Plugin event names the auditor handles (manifest access.events).
const (
	EventImport   = "library.import"   // import_done, import_partly_done
	EventUpgraded = "library.upgraded" // file_replaced
	EventAdopted  = "library.adopted"  // adopt (new artist) and rescans that link found files
	EventMissed   = "missed"           // more than 1000 events were missed while stopped
)

// EventLine is one line on the plugin's stdin (plugins/events.go EventLine).
// ID grows, survives restarts and is the same when an event is sent again;
// "missed" lines have no ID.
type EventLine struct {
	Event    string          `json:"event"`
	ID       int64           `json:"id,omitempty"`
	Delivery string          `json:"delivery"`
	At       time.Time       `json:"at"`
	Payload  json.RawMessage `json:"payload"`
}

// Payload is what a plugin is told for a Library event (alerts.PluginPayload:
// the webhook payload with links replaced and full paths cut to their last
// name). Subject and Text are for people; never parse them.
type Payload struct {
	Moment  string         `json:"moment"`
	Kind    string         `json:"event_kind,omitempty"` // import_done, import_partly_done, file_replaced, adopted
	Subject string         `json:"subject"`
	Text    string         `json:"text"`
	At      time.Time      `json:"at"`
	Test    bool           `json:"test,omitempty"`
	Artist  *Artist        `json:"artist,omitempty"`
	Tracks  []EventTrack   `json:"tracks,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
}

// Artist names the artist title an event is about.
type Artist struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	MusicBrainz string `json:"musicbrainz,omitempty"`
}

// EventTrack is one track an event is about, with its album (alerts.Track).
type EventTrack struct {
	Album  string `json:"album"`
	Year   int    `json:"year,omitempty"`
	Disc   int    `json:"disc"`
	Number int    `json:"number"`
	Name   string `json:"name,omitempty"`
}

// Missed is the payload of a "missed" line: events after After were not sent.
type Missed struct {
	After int64 `json:"after"`
}

// ErrBlankLine is returned for an empty line, which callers skip.
var ErrBlankLine = errors.New("blank line")

// ParseLine reads one stdin line. A line that is not an event (bad JSON, no
// event name) is an error; the caller logs and skips it.
func ParseLine(b []byte) (EventLine, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return EventLine{}, ErrBlankLine
	}
	var l EventLine
	if err := json.Unmarshal(b, &l); err != nil {
		return EventLine{}, err
	}
	if l.Event == "" {
		return EventLine{}, errors.New("line has no event name")
	}
	return l, nil
}

// Decode reads the line's payload as a Library payload.
func (l EventLine) Decode() (Payload, error) {
	var p Payload
	if len(l.Payload) == 0 || string(l.Payload) == "null" {
		return p, errors.New("event has no payload")
	}
	err := json.Unmarshal(l.Payload, &p)
	return p, err
}

// MissedAfter reads a "missed" line.
func (l EventLine) MissedAfter() (int64, error) {
	var m Missed
	err := json.Unmarshal(l.Payload, &m)
	return m.After, err
}

// ints reads a JSON list of numbers from data (float64 after decoding).
func ints(v any) []int64 {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(raw))
	for _, x := range raw {
		if f, ok := x.(float64); ok && f > 0 && f == float64(int64(f)) {
			out = append(out, int64(f))
		}
	}
	return out
}

// SlotIDs are the track slots an import or upgrade placed: placed_slot_ids,
// else slot_ids (the same order HolyArrs reads them in alerts.slotIDsOf).
// Adopt events carry none.
func (p Payload) SlotIDs() []int64 {
	for _, k := range []string{"placed_slot_ids", "slot_ids"} {
		if ids := ints(p.Data[k]); len(ids) > 0 {
			return ids
		}
	}
	return nil
}

// NewFileIDs are the files an upgrade put in place (file_replaced:
// data.new_file_id, one per event).
func (p Payload) NewFileIDs() []int64 {
	if f, ok := p.Data["new_file_id"].(float64); ok && f > 0 {
		return []int64{int64(f)}
	}
	return nil
}

// Upgraded says whether an import replaced files already held.
func (p Payload) Upgraded() bool {
	b, _ := p.Data["upgraded"].(bool)
	return b || p.Kind == "file_replaced"
}

// Partly says whether a download import placed only part of what it held.
func (p Payload) Partly() bool { return p.Kind == "import_partly_done" }

// PlacedNames are the file names an import placed (data.paths[].to cut to
// its last name by HolyArrs; skipped files have an empty "to").
func (p Payload) PlacedNames() []string {
	raw, _ := p.Data["paths"].([]any)
	var out []string
	for _, x := range raw {
		m, _ := x.(map[string]any)
		to, _ := m["to"].(string)
		if method, _ := m["method"].(string); to != "" && method != "skip" {
			out = append(out, to)
		}
	}
	return out
}

// SkippedNames are the files of the download an import left where they
// were (data.paths[] with method "skip"): covers, logs, and any audio file
// HolyArrs could not match to a track.
func (p Payload) SkippedNames() []string {
	raw, _ := p.Data["paths"].([]any)
	var out []string
	for _, x := range raw {
		m, _ := x.(map[string]any)
		from, _ := m["from"].(string)
		if method, _ := m["method"].(string); method == "skip" && from != "" {
			out = append(out, from)
		}
	}
	return out
}

// LibraryFolderID is the Library folder an adopt event is about (0: none).
func (p Payload) LibraryFolderID() int64 {
	f, _ := p.Data["library_folder_id"].(float64)
	return int64(f)
}

// Folder is the artist folder name an adopt event is about ("" for none).
func (p Payload) Folder() string {
	s, _ := p.Data["folder"].(string)
	return s
}

// AlbumHint is the album named by the event's tracks when they are all of
// one album: name and year (0: unknown). ok false when there are no tracks
// or they span albums.
func (p Payload) AlbumHint() (name string, year int, ok bool) {
	for i, t := range p.Tracks {
		if i == 0 {
			name, year = t.Album, t.Year
			continue
		}
		if !strings.EqualFold(t.Album, name) || t.Year != year {
			return "", 0, false
		}
	}
	return name, year, len(p.Tracks) > 0 && name != ""
}

// Albums groups the event's tracks by album name + year, in first-seen order.
func (p Payload) Albums() []AlbumKey {
	var out []AlbumKey
	seen := map[AlbumKey]bool{}
	for _, t := range p.Tracks {
		k := AlbumKey{Name: t.Album, Year: t.Year}
		if t.Album != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// AlbumKey names an album as an event does.
type AlbumKey struct {
	Name string
	Year int
}
