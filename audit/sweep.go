package audit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
)

// DefaultSweepStep is the least time between two sweep steps that call
// HolyArrs (listing an artist, skipping an album already checked), so a
// pass over albums with unchanged files stays well under the plugin's 600
// calls a minute.
const DefaultSweepStep = 200 * time.Millisecond

// Window is the hours of the day the sweep may run: [Start, End) in the
// plugin's local time, wrapping past midnight when Start > End. The zero
// Window (Start == End) is the whole day.
type Window struct {
	Start, End int
}

// ParseWindow reads "01-07", "1-7" or "22-06"; "" or "all" is the whole day.
func ParseWindow(s string) (Window, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "all" || s == "always" {
		return Window{}, nil
	}
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return Window{}, fmt.Errorf("sweep hours %q: want start-end, e.g. 01-07", s)
	}
	start, err1 := strconv.Atoi(strings.TrimSpace(a))
	end, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || start < 0 || start > 23 || end < 0 || end > 24 {
		return Window{}, fmt.Errorf("sweep hours %q: hours are 0-23 (end may be 24)", s)
	}
	return Window{Start: start, End: end % 24}, nil
}

func (w Window) String() string {
	if w.Start == w.End {
		return "all day"
	}
	return fmt.Sprintf("%02d-%02d", w.Start, w.End)
}

// Contains says whether t falls inside the window.
func (w Window) Contains(t time.Time) bool {
	if w.Start == w.End {
		return true
	}
	h := t.Hour()
	if w.Start < w.End {
		return h >= w.Start && h < w.End
	}
	return h >= w.Start || h < w.End
}

// NextStart is the next time at or after t that the window opens.
func (w Window) NextStart(t time.Time) time.Time {
	if w.Contains(t) {
		return t
	}
	s := time.Date(t.Year(), t.Month(), t.Day(), w.Start, 0, 0, 0, t.Location())
	if !s.After(t) {
		s = s.AddDate(0, 0, 1)
	}
	return s
}

// sweepStep moves the sweep on by one step: start a pass, list the current
// artist's albums, or check one album. worked false means nothing to do
// until (zero: no particular time).
func (a *Auditor) sweepStep(ctx context.Context, now time.Time) (worked bool, until time.Time, err error) {
	if a.cfg.SweepPerHour <= 0 {
		return false, time.Time{}, nil
	}
	if !a.cfg.SweepHours.Contains(now) {
		return false, a.cfg.SweepHours.NextStart(now), nil
	}
	a.mu.Lock()
	next := a.nextSweep
	a.mu.Unlock()
	if now.Before(next) {
		return false, next, nil
	}
	sw := a.st.SweepState()
	switch {
	case sw.Pass == 0 || (sw.ArtistPos >= len(sw.Artists) && !sw.Finished.IsZero() && now.Sub(sw.Finished) >= a.cfg.PassGap):
		as, err := a.c.Artists(ctx)
		if err != nil {
			return a.sweepErr(now, err)
		}
		a.rememberNames(as)
		ids := make([]int64, len(as))
		for i, t := range as {
			ids[i] = t.ID // newest added first
		}
		if err := a.st.StartPass(ids, now); err != nil {
			return false, time.Time{}, err
		}
		a.log.Info("sweep: pass started", "pass", sw.Pass+1, "artists", len(ids))
		if len(ids) == 0 {
			return true, time.Time{}, a.st.NextArtist(now)
		}
		a.pace(now.Add(a.step()))
		return true, time.Time{}, nil
	case sw.ArtistPos >= len(sw.Artists):
		if sw.Finished.IsZero() {
			return true, time.Time{}, a.st.NextArtist(now)
		}
		return false, sw.Finished.Add(a.cfg.PassGap), nil
	case sw.AlbumsFor != sw.Artists[sw.ArtistPos]:
		artist := sw.Artists[sw.ArtistPos]
		albums, err := a.c.Albums(ctx, artist)
		if errors.Is(err, holyarrs.ErrNotFound) {
			return true, time.Time{}, a.st.NextArtist(now) // removed since the pass began
		}
		if err != nil {
			return a.sweepErr(now, err)
		}
		a.cacheAlbums(artist, albums, now)
		var ids []int64
		for _, s := range holyarrs.WithFiles(albums) {
			ids = append(ids, s.ID)
		}
		a.pace(now.Add(a.step()))
		if len(ids) == 0 {
			return true, time.Time{}, a.st.NextArtist(now)
		}
		return true, time.Time{}, a.st.SetArtistAlbums(artist, ids)
	}
	j, ok, err := a.st.TakeSweep(now)
	if err != nil {
		return false, time.Time{}, err
	}
	if !ok {
		if sw.ArtistPos == len(sw.Artists)-1 {
			a.log.Info("sweep: pass finished", "pass", sw.Pass)
		}
		return true, time.Time{}, a.st.NextArtist(now)
	}
	a.pace(now.Add(a.step()))
	return true, time.Time{}, a.handle(ctx, j)
}

func (a *Auditor) step() time.Duration {
	if a.cfg.SweepStep > 0 {
		return a.cfg.SweepStep
	}
	return DefaultSweepStep
}

// sweepErr: a revoked token stops the worker; anything else pauses the
// sweep for RetryAfter.
func (a *Auditor) sweepErr(now time.Time, err error) (bool, time.Time, error) {
	if errors.Is(err, holyarrs.ErrRevoked) {
		a.log.Error("HolyArrs no longer accepts the plugin token; stopping until it restarts the plugin")
		return false, time.Time{}, err
	}
	a.log.Warn("sweep: HolyArrs could not be reached; pausing", "err", err, "for", a.cfg.RetryAfter)
	t := now.Add(a.cfg.RetryAfter)
	a.pace(t)
	return false, t, nil
}

// albumCacheTTL keeps one artist's album list between the sweep listing it
// and checking its albums, so a skip costs one call (tracks), not two.
const albumCacheTTL = 10 * time.Minute

func (a *Auditor) cacheAlbums(artist int64, albums []holyarrs.AlbumSummary, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.albums = albumCache{artist: artist, list: albums, at: now}
}

func (a *Auditor) cachedAlbums(artist int64, now time.Time) ([]holyarrs.AlbumSummary, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.albums
	return c.list, c.artist == artist && c.list != nil && now.Sub(c.at) < albumCacheTTL
}

type albumCache struct {
	artist int64
	list   []holyarrs.AlbumSummary
	at     time.Time
}
