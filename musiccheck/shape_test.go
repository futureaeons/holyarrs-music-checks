package musiccheck

import (
	"strings"
	"testing"
)

func loc(albumFiles int, ls ...Located) LocateResult {
	return LocateResult{AlbumDir: "A/B", AlbumFiles: albumFiles, Tracks: ls}
}

func at(n int, lengthMS int64, path string) Located {
	by := ByPosition
	if path == "" {
		by = NotFound
	}
	return Located{Track: Track{Disc: 1, Number: n, LengthMS: lengthMS, HasFile: true}, Path: path, By: by}
}

func TestShape(t *testing.T) {
	cases := []struct {
		name      string
		loc       LocateResult
		secs      map[string]float64
		expectAll bool
		want      Status
		reason    string
	}{
		{"all fit", loc(2, at(1, 200000, "A/B/1"), at(2, 180000, "A/B/2")), map[string]float64{"A/B/1": 201, "A/B/2": 179.5}, false, Pass, ""},
		{"within 2% of a long track", loc(1, at(1, 600000, "A/B/1")), map[string]float64{"A/B/1": 611}, false, Pass, ""},
		{"3s floor exceeded", loc(1, at(1, 100000, "A/B/1")), map[string]float64{"A/B/1": 104}, false, Fail, "wrong length"},
		{"preview rip", loc(1, at(1, 245000, "A/B/1")), map[string]float64{"A/B/1": 30.1}, false, Fail, "wrong length"},
		{"library: not found is unsure", loc(1, at(1, 200000, "A/B/1"), at(2, 200000, "")), map[string]float64{"A/B/1": 200}, false, Unsure, "file not found"},
		{"folder: missing is a fail", loc(1, at(1, 200000, "A/B/1"), at(2, 200000, "")), map[string]float64{"A/B/1": 200}, true, Fail, "missing"},
		{"unknown lengths", loc(1, at(1, 0, "A/B/1")), map[string]float64{"A/B/1": 200}, false, Unknown, ""},
		{"file length unknown (opus)", loc(1, at(1, 200000, "A/B/1")), map[string]float64{}, false, Unknown, ""},
		{
			// each track inside 3 s, the album 2.5 % long
			"album total off", loc(3, at(1, 60000, "A/B/1"), at(2, 60000, "A/B/2"), at(3, 60000, "A/B/3")),
			map[string]float64{"A/B/1": 61.5, "A/B/2": 61.5, "A/B/3": 61.5}, false, Fail, "album runs",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Shape(c.loc, c.secs, c.expectAll)
			if r.Status != c.want {
				t.Fatalf("status %s, want %s (%v)", r.Status, c.want, r.Reasons)
			}
			if c.reason != "" && !strings.Contains(strings.Join(r.Reasons, ";"), c.reason) {
				t.Errorf("reasons %v lack %q", r.Reasons, c.reason)
			}
		})
	}
}

func TestShapePreviewReason(t *testing.T) {
	r := Shape(loc(1, at(1, 245000, "A/B/1")), map[string]float64{"A/B/1": 30.1}, false)
	if !strings.Contains(r.Tracks[0].Reason, "preview") {
		t.Errorf("preview not named: %+v", r.Tracks[0])
	}
}

func TestShapeNoFileAndExtras(t *testing.T) {
	l := loc(3, at(1, 200000, "A/B/1"), Located{Track: Track{Disc: 1, Number: 2, LengthMS: 200000}, By: NoFile})
	r := Shape(l, map[string]float64{"A/B/1": 200}, false)
	if r.Status != Pass {
		t.Fatalf("no-file track should be skipped: %s %v", r.Status, r.Reasons)
	}
	notes := strings.Join(r.Notes, ";")
	if !strings.Contains(notes, "no file in HolyArrs") || !strings.Contains(notes, "2 extra") {
		t.Errorf("notes: %v", r.Notes)
	}
}
