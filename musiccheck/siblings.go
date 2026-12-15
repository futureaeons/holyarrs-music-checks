package musiccheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// MusicBrainz reads releases from the MusicBrainz web service, at most one
// request a second (their rule), with a descriptive User-Agent (also their
// rule) and an optional cache.
type MusicBrainz struct {
	BaseURL   string // default https://musicbrainz.org/ws/2
	UserAgent string // required by MusicBrainz: "app/version ( contact )"
	HTTP      *http.Client
	Cache     *Cache
	// RetryDelay is the first back-off after a 503/429 (doubles per retry,
	// 4 tries in all). 0 means 5 s.
	RetryDelay time.Duration
	once       sync.Once
	lim        limiter
}

// MBRelease is the part of a MusicBrainz release the sibling check uses.
type MBRelease struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Country      string `json:"country,omitempty"`
	Date         string `json:"date,omitempty"`
	Barcode      string `json:"barcode,omitempty"`
	Status       string `json:"status,omitempty"`
	ReleaseGroup *struct {
		ID string `json:"id"`
	} `json:"release-group,omitempty"`
	LabelInfo []struct {
		CatalogNumber string `json:"catalog-number"`
		Label         *struct {
			Name string `json:"name"`
		} `json:"label"`
	} `json:"label-info,omitempty"`
	Media []struct {
		Position int    `json:"position"`
		Format   string `json:"format,omitempty"`
		Tracks   []struct {
			Position  int    `json:"position"`
			Title     string `json:"title"`
			Length    int64  `json:"length"`
			Recording struct {
				ID string `json:"id"`
			} `json:"recording"`
		} `json:"tracks"`
	} `json:"media,omitempty"`
}

func (r *MBRelease) tracks() []Track {
	var o []Track
	for _, m := range r.Media {
		for _, t := range m.Tracks {
			o = append(o, Track{Disc: m.Position, Number: t.Position, Name: t.Title, LengthMS: t.Length, RecordingID: t.Recording.ID})
		}
	}
	return o
}

func (r *MBRelease) label() (name, catno string) {
	for _, li := range r.LabelInfo {
		if li.Label != nil && name == "" {
			name = li.Label.Name
		}
		if catno == "" {
			catno = li.CatalogNumber
		}
	}
	return
}

func (m *MusicBrainz) get(ctx context.Context, path string, q url.Values, v any) error {
	key := Key("mb-v1", path, q.Encode())
	if m.Cache.Get(key, v) {
		return nil
	}
	// One call a second is musicbrainz.org's rule. An owner's own mirror or
	// caching proxy sets its own pace (a proxy answers a first ask slowly
	// while it fetches, so it also gets a longer timeout).
	custom := !IsOfficialMB(m.BaseURL)
	m.once.Do(func() {
		if !custom {
			m.lim.interval = 1100 * time.Millisecond
		}
	})
	base := m.BaseURL
	if base == "" {
		base = "https://musicbrainz.org/ws/2"
	}
	q.Set("fmt", "json")
	hc := m.HTTP
	if hc == nil {
		timeout := 30 * time.Second
		if custom {
			timeout = 90 * time.Second
		}
		hc = &http.Client{Timeout: timeout}
	}
	// MusicBrainz answers 503 when its global rate limit is hit, even for a
	// client inside 1 req/s: back off and retry a few times before giving up.
	const attempts = 4
	var lastErr error
	for try := 0; try < attempts; try++ {
		if err := m.lim.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path+"?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		if m.UserAgent != "" {
			req.Header.Set("User-Agent", m.UserAgent)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("musicbrainz: %w", redactURLError(err))
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("musicbrainz: reading answer: %w", err)
		}
		if resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests {
			m.lim.backoff(m.retryDelay() << try)
			lastErr = fmt.Errorf("musicbrainz: HTTP %d for %s (after %d tries)", resp.StatusCode, path, try+1)
			continue
		}
		// 404 is no such entity. 400 ("Invalid mbid.") is MusicBrainz
		// refusing an id it won't take, such as the all-zero one: also an
		// answer, never an outage.
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
			return fmt.Errorf("musicbrainz: HTTP %d for %s: %w", resp.StatusCode, path, errMBNotFound)
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("musicbrainz: HTTP %d for %s", resp.StatusCode, path)
		}
		if err := json.Unmarshal(body, v); err != nil {
			return fmt.Errorf("musicbrainz: bad answer: %w", err)
		}
		_ = m.Cache.Put(key, v)
		return nil
	}
	return lastErr
}

// errMBNotFound: MusicBrainz answered 404 (no such entity) or 400 (an id
// it won't take).
var errMBNotFound = errors.New("not found")

// retryDelay is the first back-off after a 503/429; it doubles per retry.
func (m *MusicBrainz) retryDelay() time.Duration {
	if m.RetryDelay > 0 {
		return m.RetryDelay
	}
	return 5 * time.Second
}

// ReleaseGroupOf returns the release group of a release.
func (m *MusicBrainz) ReleaseGroupOf(ctx context.Context, releaseMBID string) (string, error) {
	var r MBRelease
	if err := m.get(ctx, "/release/"+url.PathEscape(releaseMBID), url.Values{"inc": {"release-groups"}}, &r); err != nil {
		return "", err
	}
	if r.ReleaseGroup == nil || r.ReleaseGroup.ID == "" {
		return "", fmt.Errorf("musicbrainz: release %s has no release group", releaseMBID)
	}
	return r.ReleaseGroup.ID, nil
}

// Releases lists up to limit releases of a release group, with tracks.
func (m *MusicBrainz) Releases(ctx context.Context, groupMBID string, limit int) ([]MBRelease, int, error) {
	var page struct {
		Count    int         `json:"release-count"`
		Releases []MBRelease `json:"releases"`
	}
	q := url.Values{"release-group": {groupMBID}, "inc": {"recordings labels media"}, "limit": {fmt.Sprint(limit)}}
	if err := m.get(ctx, "/release", q, &page); err != nil {
		return nil, 0, err
	}
	return page.Releases, page.Count, nil
}

// SiblingMatch is another release of the same release group that the files
// also fit. Advisory only: it never changes a verdict.
type SiblingMatch struct {
	ReleaseMBID string  `json:"release_mbid"`
	Title       string  `json:"title,omitempty"`
	Label       string  `json:"label,omitempty"`
	CatNo       string  `json:"catno,omitempty"`
	Country     string  `json:"country,omitempty"`
	Date        string  `json:"date,omitempty"`
	Barcode     string  `json:"barcode,omitempty"`
	Score       float64 `json:"score"`
}

// SiblingResult is the sibling check's outcome.
type SiblingResult struct {
	Status  Status         `json:"status"` // pass = checked; unknown = not checked
	Checked int            `json:"checked"`
	Of      int            `json:"of"` // releases in the group
	Matches []SiblingMatch `json:"matches,omitempty"`
	Finding string         `json:"finding,omitempty"` // "ambiguous edition" | "possible wrong edition"
	findings
}

// SiblingFile is one local file as the sibling check sees it.
type SiblingFile struct {
	Disc, Number int
	Title        string
	Seconds      float64
}

// SiblingMatchMin is the score at which a sibling counts as matching.
const SiblingMatchMin = 0.9

// ScoreRelease scores how well the files fit a release's tracks (0-1): the
// share of positions where the file's length fits (same tolerance as the
// shape check) and, when both have one, the title folds equal. A
// difference in track count lowers the score.
func ScoreRelease(files []SiblingFile, tracks []Track) float64 {
	if len(files) == 0 || len(tracks) == 0 {
		return 0
	}
	at := map[[2]int]SiblingFile{}
	for _, f := range files {
		at[[2]int{max(f.Disc, 1), f.Number}] = f
	}
	hit := 0
	for _, t := range tracks {
		f, ok := at[[2]int{max(t.Disc, 1), t.Number}]
		if !ok {
			continue
		}
		if t.LengthMS > 0 && f.Seconds > 0 && !lengthOK(f.Seconds, float64(t.LengthMS)/1000) {
			continue
		}
		if t.LengthMS <= 0 && (f.Title == "" || t.Name == "") {
			continue // nothing to compare
		}
		if f.Title != "" && t.Name != "" && Fold(f.Title) != Fold(t.Name) {
			continue
		}
		hit++
	}
	return float64(hit) / float64(max(len(files), len(tracks)))
}

// Siblings compares the files with the other releases in the selected
// release's release group (selectedPasses: how the selected release did).
// It reports, never ranks: near-identical editions tie.
func Siblings(ctx context.Context, m *MusicBrainz, selectedMBID, groupMBID string, files []SiblingFile, selectedPasses bool, limit int) SiblingResult {
	res := SiblingResult{Status: Unknown}
	if m == nil {
		res.note("sibling check off")
		return res
	}
	if limit <= 0 {
		limit = 10
	}
	var err error
	if groupMBID == "" {
		if selectedMBID == "" {
			res.note("sibling check skipped: no release id")
			return res
		}
		if groupMBID, err = m.ReleaseGroupOf(ctx, selectedMBID); err != nil {
			res.note("sibling check skipped: %v", err)
			return res
		}
	}
	rels, total, err := m.Releases(ctx, groupMBID, limit)
	if err != nil {
		res.note("sibling check skipped: %v", err)
		return res
	}
	res.Status, res.Of = Pass, total
	for _, r := range rels {
		if strings.EqualFold(r.ID, selectedMBID) {
			continue
		}
		res.Checked++
		if s := ScoreRelease(files, r.tracks()); s >= SiblingMatchMin {
			lbl, cat := r.label()
			res.Matches = append(res.Matches, SiblingMatch{ReleaseMBID: r.ID, Title: r.Title, Label: lbl, CatNo: cat, Country: r.Country, Date: r.Date, Barcode: r.Barcode, Score: round2(s)})
		}
	}
	if total > len(rels) {
		res.note("checked %d of %d releases in the group", len(rels), total)
	}
	sort.SliceStable(res.Matches, func(i, j int) bool { return res.Matches[i].ReleaseMBID < res.Matches[j].ReleaseMBID })
	switch {
	case len(res.Matches) == 0:
	case selectedPasses:
		res.Finding = "ambiguous edition"
	default:
		res.Finding = fmt.Sprintf("possible wrong edition: the files fit %d other release(s)", len(res.Matches))
	}
	return res
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }
