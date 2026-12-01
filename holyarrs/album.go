package holyarrs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrNoAlbum: none of the artist's albums holds the event's slots.
var ErrNoAlbum = errors.New("holyarrs: no album holds these slots")

// MaxAlbumProbes caps how many albums' tracks FindAlbum reads for one event
// when the name hint misses (each read is one API call).
const MaxAlbumProbes = 60

// Album is an album with its tracks, as the auditor checks it.
type Album struct {
	Summary AlbumSummary
	Tracks  []Track
}

// Want is what ties an event to its album: slot ids (imports) or file ids
// (upgrades: data.new_file_id). Both are exact; every slot and file belongs
// to one track of one album.
type Want struct {
	SlotIDs []int64
	FileIDs []int64
}

// Of is the Want of an import or upgrade payload.
func Of(p Payload) Want { return Want{SlotIDs: p.SlotIDs(), FileIDs: p.NewFileIDs()} }

// Empty says whether there is nothing to match on.
func (w Want) Empty() bool { return len(w.SlotIDs) == 0 && len(w.FileIDs) == 0 }

// FindAlbum finds the album an import or upgrade event is about. Slot and
// file ids are exact; the name + year from the event's tracks only orders
// the candidates, so a renamed or re-dated album is still found. Albums
// with no file in the Library are tried last.
func FindAlbum(ctx context.Context, c *Client, artistID int64, w Want, hint AlbumKey) (Album, error) {
	if w.Empty() {
		return Album{}, fmt.Errorf("%w: the event has no slot or file ids", ErrNoAlbum)
	}
	albums, err := c.Albums(ctx, artistID)
	if err != nil {
		return Album{}, err
	}
	slots, files := map[int64]bool{}, map[int64]bool{}
	for _, s := range w.SlotIDs {
		slots[s] = true
	}
	for _, f := range w.FileIDs {
		files[f] = true
	}
	for i, a := range orderCandidates(albums, hint) {
		if i >= MaxAlbumProbes {
			break
		}
		tr, err := c.Tracks(ctx, a.ID)
		if errors.Is(err, ErrNotFound) {
			continue // dropped since the list was read
		}
		if err != nil {
			return Album{}, err
		}
		for _, t := range tr.Tracks {
			for _, s := range t.Slots {
				if slots[s.ID] || (s.FileID != nil && files[*s.FileID]) {
					return Album{Summary: a, Tracks: tr.Tracks}, nil
				}
			}
		}
	}
	return Album{}, ErrNoAlbum
}

// orderCandidates puts the albums matching the hint first, then those with
// files, newest first (HolyArrs' order), then the rest.
func orderCandidates(albums []AlbumSummary, hint AlbumKey) []AlbumSummary {
	rank := func(a AlbumSummary) int {
		name := strings.EqualFold(strings.TrimSpace(a.Name), strings.TrimSpace(hint.Name)) && hint.Name != ""
		switch {
		case name && (hint.Year == 0 || a.Year() == hint.Year):
			return 0
		case name:
			return 1
		case a.InLibrary > 0:
			return 2
		}
		return 3
	}
	out := append([]AlbumSummary(nil), albums...)
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

// WithFiles keeps the albums that have at least one track file in the
// Library (the ones there is anything to check).
func WithFiles(albums []AlbumSummary) []AlbumSummary {
	var out []AlbumSummary
	for _, a := range albums {
		if a.InLibrary > 0 && !a.Dropped {
			out = append(out, a)
		}
	}
	return out
}

// FilesKey identifies the files an album holds right now: a hash of every
// (track, slot, file) triple that has a file. Same key = same files, so the
// album need not be checked again; a repack, upgrade or newly found file
// changes it.
func FilesKey(tracks []Track) string {
	var parts []string
	for _, t := range tracks {
		if t.Dropped {
			continue
		}
		for _, s := range t.Slots {
			if s.FileID != nil {
				parts = append(parts, fmt.Sprintf("%d/%d/%d", t.ID, s.ID, *s.FileID))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	h := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(h[:12])
}

// FileCount is how many of the album's tracks have a file.
func FileCount(tracks []Track) int {
	n := 0
	for _, t := range tracks {
		for _, s := range t.Slots {
			if s.FileID != nil && !t.Dropped {
				n++
				break
			}
		}
	}
	return n
}
