package holyarrs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// The import check hook (sources.import-check, HolyArrs 1.3.18+): HolyArrs
// hands the plugin a finished download before it is imported and waits up
// to 10 minutes for pass, review or reject (plugins/hooks/import_check.go,
// cmd/holyarrs/plugin_import_check.go at 1.3.28).

// Answers to an import check.
const (
	CheckPass   = "pass"   // import as usual
	CheckReview = "review" // leave the files, put the download in Review
	CheckReject = "reject" // turn the Release down and search again
)

// ImportCheckReasonMax is what HolyArrs keeps of a reason (it clips longer).
const ImportCheckReasonMax = 300

// ImportCheckTrack is one track an album download should hold, as HolyArrs
// sends it: seconds rounded, no recording id.
type ImportCheckTrack struct {
	Disc    int    `json:"disc,omitempty"`
	Number  int    `json:"number,omitempty"`
	Title   string `json:"title"`
	Seconds int    `json:"seconds,omitempty"`
}

// ImportCheckFile is one file of the download, by the granted folder it
// sits in (Folder is the manifest's folder name) and its path inside it.
// Files outside every folder the owner gave the plugin are not listed.
type ImportCheckFile struct {
	Folder string `json:"folder"`
	Path   string `json:"path"`
}

// ImportCheckJob is one download to check (op "check"). Tracks and Files
// are capped at 100 each by HolyArrs.
type ImportCheckJob struct {
	ID         string             `json:"-"` // the hook job's id, for the answer
	Op         string             `json:"-"`
	DownloadID int64              `json:"download_id"`
	ReleaseID  int64              `json:"release_id,omitempty"`
	Protocol   string             `json:"protocol,omitempty"`
	Kind       string             `json:"kind"` // movie, show or album
	Title      string             `json:"title"`
	Artist     string             `json:"artist,omitempty"`
	Album      string             `json:"album,omitempty"`
	Tracks     []ImportCheckTrack `json:"tracks,omitempty"`
	Files      []ImportCheckFile  `json:"files,omitempty"`
}

// NextImportCheck waits up to ~25 s for a download to check; ok false when
// none came (204). Polling is also what keeps the plugin a live checker:
// HolyArrs stops asking a plugin that hasn't polled for 90 s.
func (c *Client) NextImportCheck(ctx context.Context) (ImportCheckJob, bool, error) {
	var j HookJob
	status, err := c.do(ctx, http.MethodGet, "/api/v1/plugin-hooks/import-check", nil, &j, false)
	if err != nil || status == http.StatusNoContent {
		return ImportCheckJob{}, false, err
	}
	var out ImportCheckJob
	if len(j.Payload) > 0 {
		if err := json.Unmarshal(j.Payload, &out); err != nil {
			// Unreadable work still has to be answered, or the import
			// waits the full 10 minutes: hand it on with what we have.
			out = ImportCheckJob{}
		}
	}
	out.ID, out.Op = j.ID, j.Op
	return out, true, nil
}

// AnswerImportCheck sends a verdict for job. reason is clipped to what
// HolyArrs keeps. A 404 means HolyArrs stopped waiting (too slow, or it
// restarted): the answer is lost and nothing can be done about it.
func (c *Client) AnswerImportCheck(ctx context.Context, job, answer, reason string) error {
	in := struct {
		Job  string `json:"job"`
		Data struct {
			Answer string `json:"answer"`
			Reason string `json:"reason,omitempty"`
		} `json:"data"`
	}{Job: job}
	in.Data.Answer, in.Data.Reason = answer, clip(strings.TrimSpace(reason), ImportCheckReasonMax)
	_, err := c.do(ctx, http.MethodPost, "/api/v1/plugin-hooks/import-check", in, nil, true)
	return err
}

// ImportCheckError tells HolyArrs the plugin could not check job. HolyArrs
// then imports anyway (and shows a Health warning), unless the owner chose
// to hold downloads this plugin can't check.
func (c *Client) ImportCheckError(ctx context.Context, job, why string) error {
	in := struct {
		Job   string `json:"job"`
		Error string `json:"error"`
	}{job, clip(strings.TrimSpace(why), ImportCheckReasonMax)}
	if in.Error == "" {
		in.Error = "could not check it"
	}
	_, err := c.do(ctx, http.MethodPost, "/api/v1/plugin-hooks/import-check", in, nil, true)
	return err
}

// DownloadRow is the part of a GET /api/v1/downloads/view row the gate
// reads (downloads/routes_downloads.go DownloadRow at 1.3.28; needs
// downloads.read): which title and album a download is for, and its slots.
type DownloadRow struct {
	ID       int64         `json:"id"`
	TitleID  int64         `json:"title_id,omitempty"`
	Title    string        `json:"title"`
	Kind     string        `json:"kind,omitempty"` // movie, show, artist
	Album    string        `json:"album,omitempty"`
	Year     *int          `json:"year,omitempty"`
	Episodes []EpisodeLine `json:"episodes,omitempty"`
}

// EpisodeLine is one slot a download fills (a track, for artists).
type EpisodeLine struct {
	SlotID int64  `json:"slot_id"`
	Name   string `json:"name,omitempty"`
	Track  bool   `json:"track,omitempty"`
}

// SlotIDs are the slots the download fills.
func (r DownloadRow) SlotIDs() []int64 {
	var out []int64
	for _, e := range r.Episodes {
		if e.SlotID > 0 {
			out = append(out, e.SlotID)
		}
	}
	return out
}

// downloadsViewLimit is the most rows asked for (HolyArrs' cap is 500);
// the download being checked is always among the newest.
const downloadsViewLimit = 200

// Download finds one download's row in GET /api/v1/downloads/view
// (downloads.read). ErrNotFound when it isn't among the newest rows.
func (c *Client) Download(ctx context.Context, downloadID int64) (DownloadRow, error) {
	var out struct {
		Downloads []DownloadRow `json:"downloads"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/downloads/view?limit="+id(downloadsViewLimit), nil, &out, true); err != nil {
		return DownloadRow{}, err
	}
	for _, r := range out.Downloads {
		if r.ID == downloadID {
			return r, nil
		}
	}
	return DownloadRow{}, ErrNotFound
}
