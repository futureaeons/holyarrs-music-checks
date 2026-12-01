package holyarrs_test

import (
	"testing"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
)

func TestAlbumDetail(t *testing.T) {
	f := holyarrstest.New(t, "testdata/api")
	c := holyarrs.New(f.URL, holyarrstest.Token)
	d, err := c.AlbumDetail(t.Context(), 9001)
	if err != nil {
		t.Fatal(err)
	}
	if d.TitleID != 42 || len(d.Pressings) != 3 || !d.Pressings[0].Chosen || d.Pressings[1].Chosen {
		t.Fatalf("%+v", d)
	}
	p := d.Pressings[1]
	if len(p.Tracks) != 3 || p.Tracks[2].Number != 3 || p.Tracks[2].LengthMS != 8000 || p.Tracks[0].RecordingID == "" {
		t.Fatalf("%+v", p.Tracks)
	}
	if _, err := c.AlbumDetail(t.Context(), 9002); err == nil {
		t.Fatal("no fixture: 404 expected")
	}
}

func TestPressingLabel(t *testing.T) {
	for _, tc := range []struct {
		p    holyarrs.Pressing
		want string
	}{
		{holyarrs.Pressing{Name: "First Light", Date: "2020-03-01", Country: "XW", Formats: []string{"Digital Media"}, TrackCount: 2}, "First Light (2020, XW, Digital Media, 2 tracks)"},
		{holyarrs.Pressing{Name: "Box", Date: "1999", Formats: []string{"CD", "CD", "DVD"}, Disambiguation: "deluxe", TrackCount: 1}, "Box (1999, 2×CD + DVD, deluxe, 1 track)"},
		{holyarrs.Pressing{Name: "Bare"}, "Bare"},
		{holyarrs.Pressing{Name: "Counted", Tracks: make([]holyarrs.PressingTrack, 4)}, "Counted (4 tracks)"},
	} {
		if got := tc.p.Label(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}
