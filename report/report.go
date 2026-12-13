// Package report is how the plugin tells the owner what it found (PLAN §5
// Tells, §7.2 package 4). Everything goes through HolyArrs' own channels:
//
//   - Failed imports: one message per batch through the Alerts that take
//     Plugin messages, at most PerHour an hour by our own saved count (the
//     host allows 20 and forgets its count when it restarts).
//   - The sweep and adopts (albums found in the Library folder, often
//     hundreds after a rescan): one summary message a day, never one per
//     album.
//   - Unsure: never messaged; the widget and the page show it.
//   - The Home widget (counts and the latest fails) and a findings page,
//     both re-sent after every start because HolyArrs keeps them in memory.
//
// What still has to go out lives in the state (AlbumRecord.Tell), so a kill
// can repeat one message but never lose one.
package report

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

// Defaults for Config.
const (
	DefaultPerHour   = 15               // our cap, under the host's 20
	DefaultBatch     = 5 * time.Minute  // a batch waits this long after its first fail
	DefaultTick      = 30 * time.Second // the loop looks at the outbox this often
	DefaultWidgetGap = 30 * time.Second // widget re-sent at most this often
	summaryGap       = 23 * time.Hour   // "daily", with slack for the window edge
	summaryHold      = 24 * time.Hour   // the longest a busy queue holds the summary
	limitPause       = 10 * time.Minute // after a host 429
	pageID           = "findings"
	pageFile         = "index.html"
)

// Config is the reporter's settings.
type Config struct {
	Store  *state.Store
	Client *holyarrs.Client

	// Alerts sends messages; off, the outbox is emptied without sending
	// (the widget and page still show everything).
	Alerts  bool
	PerHour int
	Batch   time.Duration
	Tick    time.Duration
	// Widget and Page say whether the owner approved pages.home-widget and
	// pages.add; a 403 turns either off until the next start anyway.
	Widget, Page bool
	WidgetGap    time.Duration

	// InSweepWindow says whether the sweep may run now; the daily summary
	// waits until the window has closed so it covers the whole night.
	InSweepWindow func(time.Time) bool
	SweepOn       bool

	// Recheck queues a forced check of an album (the page's Re-check
	// button); nil turns the button's file request off.
	// afterRescan: the page queued a rescan just before (wait for links).
	Recheck func(albumID int64, afterRescan bool) (bool, error)

	Now func() time.Time
	Log *slog.Logger
}

// Reporter sends the messages, widget and page.
type Reporter struct {
	cfg  Config
	st   *state.Store
	c    *holyarrs.Client
	log  *slog.Logger
	wake chan struct{}

	mu         sync.Mutex
	dirty      bool      // the widget is out of date
	widgetAt   time.Time // last widget sent
	pauseUntil time.Time // no messages before (host 429, errors)
	errs       int       // consecutive send errors
	noAlerts   bool      // 403 on notify
	noWidget   bool
}

// New makes a reporter.
func New(cfg Config) *Reporter {
	if cfg.PerHour <= 0 {
		cfg.PerHour = DefaultPerHour
	}
	cfg.PerHour = min(cfg.PerHour, holyarrs.NotifyPerHour)
	if cfg.Batch <= 0 {
		cfg.Batch = DefaultBatch
	}
	if cfg.Tick <= 0 {
		cfg.Tick = DefaultTick
	}
	if cfg.WidgetGap <= 0 {
		cfg.WidgetGap = DefaultWidgetGap
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.InSweepWindow == nil {
		cfg.InSweepWindow = func(time.Time) bool { return false }
	}
	return &Reporter{cfg: cfg, st: cfg.Store, c: cfg.Client, log: cfg.Log, wake: make(chan struct{}, 1), dirty: true}
}

// Changed is the auditor's OnVerdict hook: something new to show.
func (r *Reporter) Changed() {
	r.mu.Lock()
	r.dirty = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run sends the widget and page list at once (HolyArrs forgot them when it
// restarted the plugin), then looks at the outbox every Tick and on every
// change until ctx ends. With pages on, it also answers the page's file
// requests on a second goroutine.
func (r *Reporter) Run(ctx context.Context) error {
	if r.cfg.Page {
		if err := r.c.PutPages(ctx, []holyarrs.Page{{ID: pageID, Title: "Music checks", File: pageFile}}); err != nil {
			r.log.Warn("could not add the findings page", "err", err)
		} else {
			go r.servePages(ctx)
		}
	}
	for ctx.Err() == nil {
		r.Step(ctx)
		t := time.NewTimer(r.cfg.Tick)
		select {
		case <-ctx.Done():
		case <-r.wake:
		case <-t.C:
		}
		t.Stop()
	}
	return nil
}

// Step does one round: widget if out of date, then at most one message
// (imports first, then the daily summary). Tests call it directly.
func (r *Reporter) Step(ctx context.Context) {
	now := r.cfg.Now()
	r.widget(ctx, now)
	if !r.cfg.Alerts {
		if ob := r.st.Outbox(); len(ob) > 0 {
			if err := r.st.Untell(ids(ob)); err != nil {
				r.log.Error("could not save the state", "err", err)
			}
		}
		return
	}
	r.mu.Lock()
	paused := now.Before(r.pauseUntil) || r.noAlerts
	r.mu.Unlock()
	if paused {
		return
	}
	if r.imports(ctx, now) {
		return
	}
	r.summary(ctx, now)
}

// imports sends one batch of failed imports when the oldest has waited
// Batch. It reports whether it used (or wanted) this round's message.
func (r *Reporter) imports(ctx context.Context, now time.Time) bool {
	ob := r.st.Outbox()
	if len(ob) == 0 || now.Sub(ob[0].CheckedAt) < r.cfg.Batch {
		return false
	}
	if !r.st.MaySend(now, r.cfg.PerHour) {
		return true
	}
	subject, text, told := ImportMessage(ob)
	r.send(ctx, now, subject, text, told, false)
	return true
}

// summary sends the daily summary of the sweep's and the adopts' verdicts
// once the sweep window has closed (any time of day with the sweep off),
// when at least one such check finished since the last one.
func (r *Reporter) summary(ctx context.Context, now time.Time) {
	if r.cfg.SweepOn && r.cfg.InSweepWindow(now) {
		return
	}
	d := r.st.Snapshot()
	if !d.Summary.IsZero() && now.Sub(d.Summary) < summaryGap {
		return
	}
	since := d.Summary
	var rows []state.Album
	var oldest time.Time
	for id, a := range d.Albums {
		if (a.Reason == state.ReasonSweep || a.Reason == state.ReasonAdopted) && a.CheckedAt.After(since) && !a.GaveUp {
			rows = append(rows, state.Album{ID: id, AlbumRecord: a})
			if oldest.IsZero() || a.CheckedAt.Before(oldest) {
				oldest = a.CheckedAt
			}
		}
	}
	if len(rows) == 0 {
		return
	}
	if (len(d.Queue) > 0 || d.Current != nil) && now.Sub(oldest) < summaryHold {
		// A rescan's adopts are still being checked: one message for the
		// whole burst, unless it has run for a day.
		return
	}
	if !r.st.MaySend(now, r.cfg.PerHour) {
		return
	}
	sw := d.Sweep
	if !r.cfg.SweepOn {
		sw = state.Sweep{} // no progress line for a sweep that is off
	}
	subject, text := SummaryMessageTags(rows, sw, since, TagTotals(d))
	r.send(ctx, now, subject, text, nil, true)
}

func (r *Reporter) send(ctx context.Context, now time.Time, subject, text string, told []int64, summary bool) {
	err := r.c.Notify(ctx, subject, text)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.errs = 0
		if err := r.st.Told(now, told, summary); err != nil {
			r.log.Error("could not save the state", "err", err)
		}
		r.log.Info("message sent", "albums", len(told), "summary", summary, "chars", utf8.RuneCountInString(text))
	case errors.Is(err, holyarrs.ErrNotifyLimit):
		r.pauseUntil = now.Add(limitPause)
		r.log.Warn("HolyArrs' message limit reached; waiting", "for", limitPause)
	case errors.Is(err, holyarrs.ErrForbidden):
		r.noAlerts = true
		r.log.Error("sending messages is not allowed (alerts.webhooks.send); messages are off until the plugin restarts")
	case errors.Is(err, holyarrs.ErrBadMessage):
		// Our bug: never retry a message HolyArrs would refuse; drop it so
		// the outbox cannot jam.
		r.log.Error("a message broke the notify rules and was dropped", "err", err)
		if err := r.st.Untell(told); err != nil {
			r.log.Error("could not save the state", "err", err)
		}
	case ctx.Err() != nil:
	default:
		r.errs++
		d := min(time.Duration(1<<min(r.errs, 6))*time.Minute, time.Hour)
		r.pauseUntil = now.Add(d)
		r.log.Warn("could not send a message; will try again", "err", err, "in", d)
	}
}

// widget re-sends the Home widget when something changed, at most every
// WidgetGap.
func (r *Reporter) widget(ctx context.Context, now time.Time) {
	r.mu.Lock()
	due := r.cfg.Widget && !r.noWidget && r.dirty && now.Sub(r.widgetAt) >= r.cfg.WidgetGap
	if due {
		r.dirty, r.widgetAt = false, now
	}
	r.mu.Unlock()
	if !due {
		return
	}
	err := r.c.PutWidget(ctx, Widget(r.st.Snapshot(), r.cfg.SweepOn))
	if err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if errors.Is(err, holyarrs.ErrForbidden) {
		r.noWidget = true
		r.log.Error("the Home widget is not allowed (pages.home-widget); off until the plugin restarts")
		return
	}
	r.dirty = true
	r.log.Warn("could not send the Home widget; will try again", "err", err)
}

// servePages answers the page's file requests until ctx ends.
func (r *Reporter) servePages(ctx context.Context) {
	fails := 0
	for ctx.Err() == nil {
		start := r.cfg.Now()
		j, ok, err := r.c.NextPageJob(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, holyarrs.ErrForbidden):
			r.log.Error("the findings page is not allowed (pages.add); off until the plugin restarts")
			return
		case err != nil:
			fails++
			d := min(time.Duration(1<<min(fails, 6))*time.Second, time.Minute)
			r.log.Warn("page requests: HolyArrs could not be reached", "err", err, "in", d)
			if sleep(ctx, d) != nil {
				return
			}
			continue
		}
		fails = 0
		if !ok {
			// No request within the long-poll. A host that answers at once
			// must not make this spin.
			if r.cfg.Now().Sub(start) < time.Second && sleep(ctx, time.Second) != nil {
				return
			}
			continue
		}
		a := r.pageAnswer(j)
		if err := r.c.AnswerPageJob(ctx, j.ID, a); err != nil && ctx.Err() == nil {
			r.log.Warn("could not answer a page request", "err", err)
		}
	}
}

func (r *Reporter) pageAnswer(j holyarrs.HookJob) holyarrs.FileAnswer {
	if j.Op != "file" {
		return holyarrs.FileAnswer{Status: 404}
	}
	p, err := holyarrs.PagePath(j)
	if err != nil {
		return holyarrs.FileAnswer{Status: 404}
	}
	if id, after := recheckFile(p); id > 0 && r.cfg.Recheck != nil {
		// The page's Re-check (alone or after a rescan): queue a forced
		// check, answer an image.
		ok, err := r.cfg.Recheck(id, after)
		if err != nil {
			r.log.Error("could not queue a re-check", "album_id", id, "err", err)
		}
		if !ok || err != nil {
			return holyarrs.FileAnswer{Status: 404}
		}
		return holyarrs.FileAnswer{Status: 200, Type: "image/svg+xml", Body: recheckImage}
	}
	if p != pageFile {
		return holyarrs.FileAnswer{Status: 404}
	}
	return holyarrs.FileAnswer{Status: 200, Type: "text/html; charset=utf-8", Body: Page(r.st.Snapshot(), r.cfg.Now())}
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

func ids(as []state.Album) []int64 {
	out := make([]int64, len(as))
	for i, a := range as {
		out[i] = a.ID
	}
	return out
}

// --- text rules shared by messages and the widget ---

// plain makes s safe for HolyArrs' plain-text fields: no < > or NUL (names
// from the library can hold them), no line breaks.
func plain(s string) string {
	return strings.NewReplacer("<", "‹", ">", "›", "\x00", "", "\r", " ", "\n", " ").Replace(s)
}

// clip cuts s to n runes, with an ellipsis when cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func albumName(a state.Album) string {
	artist := a.Artist
	if artist == "" {
		artist = fmt.Sprintf("artist %d", a.ArtistID)
	}
	name := a.Name
	if name == "" {
		name = fmt.Sprintf("album %d", a.ID)
	}
	return plain(artist + " – " + name)
}
