package holyarrs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Errors a caller acts on. Anything else is an *APIError or a network error.
var (
	// ErrRevoked: 401, the token is no longer accepted (a new one comes with
	// the next start). Stop calling; the host restarts the plugin.
	ErrRevoked = errors.New("holyarrs: plugin token not accepted")
	// ErrForbidden: 403, a scope is missing (the owner did not approve it).
	ErrForbidden = errors.New("holyarrs: permission missing")
	// ErrNotFound: 404, the title, album or route is gone.
	ErrNotFound = errors.New("holyarrs: not found")
	// ErrNotifyLimit: 429 on notify, the host's 20 an hour per plugin. Not
	// retried: the message waits for the next hour.
	ErrNotifyLimit = errors.New("holyarrs: too many messages this hour")
	// ErrNoTarget: the plugin was started without API access.
	ErrNoTarget = errors.New("holyarrs: no HOLYARRS_PLUGIN_TARGET/TOKEN")
	// ErrBadMessage: the message breaks the notify rules before sending.
	ErrBadMessage = errors.New("holyarrs: message breaks the notify rules")
)

// APIError is a non-2xx answer that is none of the errors above.
type APIError struct {
	Method, Path string
	Status       int
	Message      string // HolyArrs' {"error": "..."} text
}

func (e *APIError) Error() string {
	return fmt.Sprintf("holyarrs: %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// Unwrap maps the status to the sentinel errors, so errors.Is works.
func (e *APIError) Unwrap() error {
	switch e.Status {
	case http.StatusUnauthorized:
		return ErrRevoked
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	}
	return nil
}

// Client calls the HolyArrs API as the plugin. The zero value is not usable;
// use New or FromEnv. Never log Token.
type Client struct {
	Target string // e.g. http://127.0.0.1:6262, no trailing slash
	Token  string
	HTTP   *http.Client
	// Tries is how many times a call is made on 429 (call limit), 5xx and
	// network errors; Wait is the pause before try n (n >= 1).
	Tries int
	Wait  func(n int) time.Duration
	// Sleep pauses for d or until ctx ends (tests replace it).
	Sleep func(ctx context.Context, d time.Duration) error
}

// MaxBody caps an answer: an artist with hundreds of albums is well under it.
const MaxBody = 32 << 20

// New makes a client for target with token.
func New(target, token string) *Client {
	return &Client{
		Target: strings.TrimRight(target, "/"),
		Token:  token,
		HTTP:   &http.Client{Timeout: 60 * time.Second}, // long-polls wait 25 s
		Tries:  5,
		Wait:   Backoff,
		Sleep:  sleep,
	}
}

// FromEnv reads HOLYARRS_PLUGIN_TARGET and HOLYARRS_PLUGIN_TOKEN.
func FromEnv() (*Client, error) {
	t, k := os.Getenv("HOLYARRS_PLUGIN_TARGET"), os.Getenv("HOLYARRS_PLUGIN_TOKEN")
	if t == "" || k == "" {
		return nil, ErrNoTarget
	}
	return New(t, k), nil
}

// Backoff is 2 s, 4 s, 8 s ... capped at 60 s. HolyArrs' call limit is per
// minute (600), so a 429 clears within a minute.
func Backoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := time.Duration(1<<min(n, 6)) * time.Second
	return min(d, 60*time.Second)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryable says whether a status is worth another try.
func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout ||
		status == http.StatusInternalServerError
}

// do makes one API call with retries. in is JSON-encoded when not nil; out
// is decoded from a 200 answer when not nil. It returns the final status
// (204 for a long-poll with no work).
func (c *Client) do(ctx context.Context, method, path string, in, out any, retry bool) (int, error) {
	if c == nil || c.Target == "" || c.Token == "" {
		return 0, ErrNoTarget
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return 0, err
		}
	}
	tries := c.Tries
	if tries < 1 || !retry {
		tries = 1
	}
	var last error
	for n := 1; n <= tries; n++ {
		if n > 1 {
			if err := c.Sleep(ctx, c.Wait(n-1)); err != nil {
				return 0, err
			}
		}
		status, err := c.once(ctx, method, path, body, out)
		if err == nil {
			return status, nil
		}
		last = err
		if ctx.Err() != nil {
			return status, ctx.Err()
		}
		var ae *APIError
		if errors.As(err, &ae) && !retryable(ae.Status) {
			return status, err
		}
	}
	return 0, last
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Target+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL holds no secret, but keep errors short
		}
		return 0, fmt.Errorf("holyarrs: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("holyarrs: %s %s: reading the answer: %w", method, path, err)
	}
	if len(b) > MaxBody {
		return resp.StatusCode, fmt.Errorf("holyarrs: %s %s: answer over %d bytes", method, path, MaxBody)
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return resp.StatusCode, &APIError{Method: method, Path: path, Status: resp.StatusCode, Message: clip(e.Error, 200)}
	}
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("holyarrs: %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

// Albums lists an artist's albums, newest first (library.read).
func (c *Client) Albums(ctx context.Context, artistID int64) ([]AlbumSummary, error) {
	var out struct {
		Albums []AlbumSummary `json:"albums"`
	}
	_, err := c.do(ctx, http.MethodGet, "/api/v1/titles/"+id(artistID)+"/albums", nil, &out, true)
	return out.Albums, err
}

// Tracks lists an album's tracks with their slots (library.music.read).
func (c *Client) Tracks(ctx context.Context, albumID int64) (AlbumTracks, error) {
	var out AlbumTracks
	_, err := c.do(ctx, http.MethodGet, "/api/v1/albums/"+id(albumID)+"/tracks", nil, &out, true)
	return out, err
}

// AlbumDetail reads one album with all its Pressings (library.music.read).
func (c *Client) AlbumDetail(ctx context.Context, albumID int64) (AlbumDetail, error) {
	var out AlbumDetail
	_, err := c.do(ctx, http.MethodGet, "/api/v1/albums/"+id(albumID), nil, &out, true)
	return out, err
}

// Title reads one title (library.read).
func (c *Client) Title(ctx context.Context, titleID int64) (TitleDetail, error) {
	var out TitleDetail
	_, err := c.do(ctx, http.MethodGet, "/api/v1/titles/"+id(titleID), nil, &out, true)
	return out, err
}

// LibraryFolders lists HolyArrs' Library folders (files.folders.read).
func (c *Client) LibraryFolders(ctx context.Context) ([]LibraryFolder, error) {
	var out struct {
		Folders []LibraryFolder `json:"library_folders"`
	}
	_, err := c.do(ctx, http.MethodGet, "/api/v1/library-folders", nil, &out, true)
	return out.Folders, err
}

// Artists lists the artist titles, highest id (most recently added) first
// (library.read, GET /api/v1/titles?brief=1 filtered here: the route has no
// kind filter).
func (c *Client) Artists(ctx context.Context) ([]TitleBrief, error) {
	var out struct {
		Titles []TitleBrief `json:"titles"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/titles?brief=1", nil, &out, true); err != nil {
		return nil, err
	}
	var as []TitleBrief
	for _, t := range out.Titles {
		if t.Kind == "artist" {
			as = append(as, t)
		}
	}
	sortDesc(as)
	return as, nil
}

func sortDesc(ts []TitleBrief) {
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].ID > ts[j].ID })
}

// Notify limits, from plugins/hooks/more_hooks.go at 1.3.6.
const (
	NotifySubjectMax = 100
	NotifyTextMax    = 1000
	NotifyPerHour    = 20
)

// CheckMessage applies the notify rules locally, so a bad message never
// costs one of the hour's 20.
func CheckMessage(subject, text string) error {
	switch {
	case strings.TrimSpace(subject) == "":
		return fmt.Errorf("%w: empty subject", ErrBadMessage)
	case utf8.RuneCountInString(subject) > NotifySubjectMax:
		return fmt.Errorf("%w: subject over %d characters", ErrBadMessage, NotifySubjectMax)
	case utf8.RuneCountInString(text) > NotifyTextMax:
		return fmt.Errorf("%w: text over %d characters", ErrBadMessage, NotifyTextMax)
	case strings.ContainsAny(subject+text, "<>\x00"):
		return fmt.Errorf("%w: < > or NUL", ErrBadMessage)
	}
	return nil
}

// Notify sends one message through the owner's Alerts that take plugin
// messages (alerts.webhooks.send). A 429 is ErrNotifyLimit and is not
// retried; 5xx and network errors are.
func (c *Client) Notify(ctx context.Context, subject, text string) error {
	if err := CheckMessage(subject, text); err != nil {
		return err
	}
	in := map[string]string{"subject": subject, "text": text}
	var last error
	tries := max(c.Tries, 1)
	for n := 1; n <= tries; n++ {
		if n > 1 {
			if err := c.Sleep(ctx, c.Wait(n-1)); err != nil {
				return err
			}
		}
		_, err := c.do(ctx, http.MethodPost, "/api/v1/plugin-hooks/notify", in, nil, false)
		var ae *APIError
		switch {
		case err == nil:
			return nil
		case errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests:
			return ErrNotifyLimit
		case errors.As(err, &ae) && !retryable(ae.Status):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		}
		last = err
	}
	return last
}

// PutWidget sets the plugin's Home widget (pages.home-widget). HolyArrs
// keeps it in memory: send it again after every start.
func (c *Client) PutWidget(ctx context.Context, card Card) error {
	if card.Rows == nil {
		card.Rows = []CardRow{}
	}
	_, err := c.do(ctx, http.MethodPut, "/api/v1/plugin-hooks/home-widget", card, nil, true)
	return err
}

// PutPages declares the plugin's pages (pages.add); in memory, like the widget.
func (c *Client) PutPages(ctx context.Context, pages []Page) error {
	_, err := c.do(ctx, http.MethodPut, "/api/v1/plugin-hooks/pages", pages, nil, true)
	return err
}

// NextPageJob waits up to ~25 s for a page file request; ok false when none
// came (204).
func (c *Client) NextPageJob(ctx context.Context) (HookJob, bool, error) {
	var j HookJob
	status, err := c.do(ctx, http.MethodGet, "/api/v1/plugin-hooks/pages", nil, &j, false)
	if err != nil || status == http.StatusNoContent {
		return HookJob{}, false, err
	}
	return j, true, nil
}

// AnswerPageJob answers one page file request; HolyArrs waits 10 s for it.
func (c *Client) AnswerPageJob(ctx context.Context, job string, a FileAnswer) error {
	in := struct {
		Job  string     `json:"job"`
		Data FileAnswer `json:"data"`
	}{job, a}
	_, err := c.do(ctx, http.MethodPost, "/api/v1/plugin-hooks/pages", in, nil, false)
	return err
}
