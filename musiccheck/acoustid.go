package musiccheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AcoustID looks fingerprints up in the AcoustID web service.
//
// Keys travel in the Acoustid-App-Key / Acoustid-User-Key headers, never in
// the URL, and are never put in an error or a log line. AcoustID is free
// for non-commercial use only and asks for at most 3 requests a second.
type AcoustID struct {
	AppKey    string // the application key (client)
	UserKey   string // the user's key: required for lookups from 1 January 2027
	BaseURL   string // default https://api.acoustid.org/v2
	UserAgent string
	HTTP      *http.Client
	Cache     *Cache // lookups by fingerprint; nil = no cache

	once     sync.Once
	lim      limiter
	mu       sync.Mutex
	disabled error
}

// Match is one recording a fingerprint matched, with AcoustID's score.
type Match struct {
	RecordingID string  `json:"recording_id"`
	Score       float64 `json:"score"`
}

// APIError is an error answer from AcoustID.
type APIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	HTTP    int    `json:"-"`
}

func (e *APIError) Error() string { return fmt.Sprintf("acoustid error %d: %s", e.Code, e.Message) }

// AcoustID error codes the engine acts on.
const (
	acoustidInvalidAppKey   = 4
	acoustidInternal        = 5
	acoustidInvalidUserKey  = 6
	acoustidUnavailable     = 13
	acoustidTooManyRequests = 14
	acoustidUnknownApp      = 17
	acoustidUserKeyRequired = 21
)

// ErrNoKey: no application key, so identity is not checked.
var ErrNoKey = errors.New("no AcoustID application key")

// ErrTransient wraps failures worth retrying later (rate limits, outages).
var ErrTransient = errors.New("acoustid unavailable")

// IsKeyError reports whether err means the keys don't work: identity
// should turn itself off and say so once.
func IsKeyError(err error) bool {
	if errors.Is(err, ErrNoKey) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Code {
		case acoustidInvalidAppKey, acoustidInvalidUserKey, acoustidUnknownApp, acoustidUserKeyRequired:
			return true
		}
	}
	return false
}

// Disabled returns the key error that turned lookups off, or nil.
func (a *AcoustID) Disabled() error {
	if a == nil {
		return ErrNoKey
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.disabled
}

type acoustidResponse struct {
	Status  string    `json:"status"`
	Error   *APIError `json:"error,omitempty"`
	Results []struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []struct {
			ID string `json:"id"`
		} `json:"recordings"`
	} `json:"results"`
}

// cachedLookup is what the cache keeps: the matches, so a cache directory
// doubles as a set of recorded responses for offline tests.
type cachedLookup struct {
	Matches []Match `json:"matches"`
}

// Lookup returns the recordings matching a fingerprint, best score first.
// No match is an empty slice and a nil error.
func (a *AcoustID) Lookup(ctx context.Context, fingerprint string, seconds int) ([]Match, error) {
	if err := a.Disabled(); err != nil {
		return nil, err
	}
	key := Key("acoustid-lookup-v1", fingerprint, strconv.Itoa(seconds))
	var c cachedLookup
	if a.Cache.Get(key, &c) {
		return c.Matches, nil
	}
	if a.AppKey == "" {
		a.disable(ErrNoKey)
		return nil, ErrNoKey
	}
	a.once.Do(func() { a.lim.interval = 334 * time.Millisecond })
	if err := a.lim.wait(ctx); err != nil {
		return nil, err
	}
	base := a.BaseURL
	if base == "" {
		base = "https://api.acoustid.org/v2"
	}
	form := url.Values{
		"fingerprint": {fingerprint},
		"duration":    {strconv.Itoa(seconds)},
		"meta":        {"recordingids"},
		"format":      {"json"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/lookup", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Acoustid-App-Key", a.AppKey)
	if a.UserKey != "" {
		req.Header.Set("Acoustid-User-Key", a.UserKey)
	}
	if a.UserAgent != "" {
		req.Header.Set("User-Agent", a.UserAgent)
	}
	hc := a.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTransient, redactURLError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: reading answer: %v", ErrTransient, err)
	}
	var ar acoustidResponse
	jerr := json.Unmarshal(body, &ar)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		a.lim.backoff(30 * time.Second)
		if jerr == nil && ar.Error != nil {
			return nil, fmt.Errorf("%w: %v", ErrTransient, ar.Error)
		}
		return nil, fmt.Errorf("%w: HTTP %d", ErrTransient, resp.StatusCode)
	}
	if jerr != nil {
		return nil, fmt.Errorf("acoustid: bad answer (HTTP %d): %v", resp.StatusCode, jerr)
	}
	if ar.Status != "ok" {
		if ar.Error == nil {
			return nil, fmt.Errorf("acoustid: status %q (HTTP %d)", ar.Status, resp.StatusCode)
		}
		ar.Error.HTTP = resp.StatusCode
		switch {
		case IsKeyError(ar.Error):
			a.disable(ar.Error)
			return nil, ar.Error
		case ar.Error.Code == acoustidTooManyRequests || ar.Error.Code == acoustidUnavailable || ar.Error.Code == acoustidInternal:
			a.lim.backoff(30 * time.Second)
			return nil, fmt.Errorf("%w: %v", ErrTransient, ar.Error)
		}
		return nil, ar.Error
	}
	best := map[string]float64{}
	for _, r := range ar.Results {
		for _, rec := range r.Recordings {
			if r.Score > best[rec.ID] {
				best[rec.ID] = r.Score
			}
		}
	}
	ms := make([]Match, 0, len(best))
	for id, s := range best {
		ms = append(ms, Match{RecordingID: id, Score: s})
	}
	sortMatches(ms)
	_ = a.Cache.Put(key, cachedLookup{Matches: ms})
	return ms, nil
}

func (a *AcoustID) disable(err error) {
	a.mu.Lock()
	if a.disabled == nil {
		a.disabled = err
	}
	a.mu.Unlock()
}

func sortMatches(ms []Match) {
	for i := 1; i < len(ms); i++ {
		for j := i; j > 0 && (ms[j].Score > ms[j-1].Score || (ms[j].Score == ms[j-1].Score && ms[j].RecordingID < ms[j-1].RecordingID)); j-- {
			ms[j], ms[j-1] = ms[j-1], ms[j]
		}
	}
}

// redactURLError drops the URL from a transport error; it carries no keys
// (they are in headers) but keeps messages short and stable.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
