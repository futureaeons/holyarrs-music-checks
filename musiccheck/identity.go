package musiccheck

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// IdentityTrack is one track's AcoustID outcome.
type IdentityTrack struct {
	Disc     int     `json:"disc"`
	Number   int     `json:"number"`
	Status   Status  `json:"status"`
	Expected string  `json:"expected,omitempty"`
	Matched  string  `json:"matched,omitempty"` // best confident recording, when not the expected one
	Score    float64 `json:"score,omitempty"`
	By       string  `json:"by,omitempty"` // acoustid | tag
	Reason   string  `json:"reason,omitempty"`
}

// IdentityResult is the album's AcoustID outcome.
type IdentityResult struct {
	Status Status          `json:"status"` // pass | unsure | fail | unknown ("not checked")
	Tracks []IdentityTrack `json:"tracks,omitempty"`
	findings
}

// IdentityOptions tunes Identify.
type IdentityOptions struct {
	MinScore float64 // a confident match; default 0.8
	// TrustTags: a file whose recording tag equals the expected recording
	// passes without a lookup.
	TrustTags bool
}

// IdentityFile is one located file as Identify needs it.
type IdentityFile struct {
	Track       Track
	Fingerprint string
	Seconds     float64
	TagRecID    string
}

// Identify checks each file's fingerprint against the recording HolyArrs
// expects. It never blocks the other checks: without a client, without
// keys, or with AcoustID down, it answers unknown ("not checked").
//
// Per track: the expected recording among the confident matches (score >=
// MinScore) passes. No match at all is unknown (not every recording is in
// AcoustID). A confident match to another recording only is unsure:
// MusicBrainz merges and duplicate recordings make AcoustID answer with a
// sibling id. The album fails only when at least half the checked tracks
// confidently match recordings that aren't on the release at all.
func Identify(ctx context.Context, a *AcoustID, files []IdentityFile, release []Track, opt IdentityOptions) IdentityResult {
	res := IdentityResult{Status: Unknown}
	if opt.MinScore == 0 {
		opt.MinScore = 0.8
	}
	onRelease := map[string]Track{}
	for _, t := range release {
		if t.RecordingID != "" {
			onRelease[strings.ToLower(t.RecordingID)] = t
		}
	}
	var checked, pass, foreign, swapped, keyOff int
	var transient error
	for _, f := range files {
		t := f.Track
		it := IdentityTrack{Disc: t.Disc, Number: t.Number, Expected: t.RecordingID, Status: Unknown}
		switch {
		case t.RecordingID == "":
			it.Reason = "no expected recording"
		case opt.TrustTags && f.TagRecID != "" && strings.EqualFold(f.TagRecID, t.RecordingID):
			it.Status, it.By = Pass, "tag"
		case f.Fingerprint == "":
			it.Reason = "no fingerprint (format not decoded)"
		case keyOff > 0 || transient != nil:
			it.Reason = "not checked"
		default:
			ms, err := a.Lookup(ctx, f.Fingerprint, int(math.Round(f.Seconds)))
			switch {
			case IsKeyError(err):
				keyOff++
				it.Reason = "not checked"
				res.reason("identity off: %v", keyMessage(err))
			case err != nil:
				if errors.Is(err, ErrTransient) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					transient = err
				}
				it.Reason = "lookup failed: " + err.Error()
			default:
				judge(&it, ms, onRelease, opt.MinScore)
				it.By = "acoustid"
			}
		}
		switch {
		case it.Status == Pass:
			checked++
			pass++
		case it.Status == Unsure && it.Reason == reasonForeign:
			checked++
			foreign++
		case it.Status == Unsure:
			checked++
			swapped++
		}
		res.Tracks = append(res.Tracks, it)
	}
	if transient != nil {
		res.note("AcoustID unavailable, some tracks not checked: %v", transient)
	}
	if checked == 0 {
		res.Status = Unknown
		if len(res.Reasons) == 0 {
			res.note("identity not checked: no track could be looked up")
		}
		return res
	}
	switch {
	case foreign*2 >= checked:
		res.Status = Fail
		res.reason("%d of %d checked tracks %s, not on this release", foreign, checked, verb(foreign, "is another recording", "are other recordings"))
	case swapped > 0:
		res.Status = Unsure
		res.reason("%d track(s) sound like another track of this release", swapped)
	case pass*2 < checked:
		res.Status = Unsure
		res.reason("only %d of %d checked tracks %s the expected recording", pass, checked, verb(pass, "matches", "match"))
	default:
		res.Status = Pass
		if foreign > 0 {
			res.note("%d track(s) matched another recording (often a MusicBrainz duplicate)", foreign)
		}
	}
	return res
}

const reasonForeign = "matches another recording"

func judge(it *IdentityTrack, ms []Match, onRelease map[string]Track, minScore float64) {
	if len(ms) == 0 {
		it.Status, it.Reason = Unknown, "not in AcoustID"
		return
	}
	var best *Match
	for i := range ms {
		m := &ms[i]
		if strings.EqualFold(m.RecordingID, it.Expected) && m.Score >= minScore {
			it.Status, it.Score = Pass, m.Score
			return
		}
		if m.Score >= minScore && best == nil {
			best = m
		}
	}
	if best == nil {
		it.Status, it.Reason, it.Score = Unknown, "no confident match", ms[0].Score
		return
	}
	it.Matched, it.Score = best.RecordingID, best.Score
	if o, ok := onRelease[strings.ToLower(best.RecordingID)]; ok {
		it.Status, it.Reason = Unsure, fmt.Sprintf("sounds like track %d-%d of this release", max(o.Disc, 1), o.Number)
		return
	}
	it.Status, it.Reason = Unsure, reasonForeign
}

func keyMessage(err error) string {
	var ae *APIError
	switch {
	case errors.Is(err, ErrNoKey):
		return "no AcoustID application key set"
	case errors.As(err, &ae) && ae.Code == acoustidUserKeyRequired:
		return "AcoustID now needs a user key (acoustid.org/api-key)"
	case errors.As(err, &ae) && ae.Code == acoustidInvalidUserKey:
		return "the AcoustID user key was refused"
	case errors.As(err, &ae):
		return "the AcoustID application key was refused"
	}
	return err.Error()
}
