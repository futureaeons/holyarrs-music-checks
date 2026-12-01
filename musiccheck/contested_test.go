package musiccheck

import (
	"strconv"
	"testing"
	"testing/fstest"
)

func titled(track int, title string, pad int) *fstest.MapFile {
	return taggedFLAC(map[string]string{"TRACKNUMBER": strconv.Itoa(track), "TITLE": title}, pad)
}

// Depeche Mode, Spirit (2017), as found on disk: three deluxe bonus-disc
// remixes filed as album tracks 4, 8 and 9 keep their own tags (track 2,
// 3, 5). Every track still gets the file named for it; the three remixes
// carry their title tag so a wrong length can say what the file is.
func TestLocateContestedPositions(t *testing.T) {
	names := []string{"Going Backwards", "Where’s the Revolution", "The Worst Crime", "Scum", "You Move", "Cover Me",
		"Eternal", "Poison Heart", "So Much Love", "Poorman", "No More (This Is the Last Time)", "Fail"}
	tagTrack := map[int]int{4: 2, 8: 3, 9: 5}
	tagTitle := map[int]string{2: "Where's The Revolution", 4: "Scum (Frenetic Mix)", 8: "Poison Heart (Tripped Mix)",
		9: "So Much Love (Machine Mix)", 11: "No More (This is the Last Time)"}
	m := fstest.MapFS{}
	var tracks []Track
	for i, n := range names {
		no := i + 1
		tt, ti := no, n
		if v, ok := tagTrack[no]; ok {
			tt = v
		}
		if v, ok := tagTitle[no]; ok {
			ti = v
		}
		m["Depeche Mode/Spirit (2017)/"+pad2(no)+" - "+n+".flac"] = titled(tt, ti, no)
		tracks = append(tracks, Track{Disc: 1, Number: no, Name: n, HasFile: true})
	}
	r := Locate(m, "Depeche Mode", "Spirit", 2017, tracks)
	for i, l := range r.Tracks {
		no := i + 1
		want := "Depeche Mode/Spirit (2017)/" + pad2(no) + " - " + names[i] + ".flac"
		if l.Path != want {
			t.Errorf("track %d: %q by %s, want %q", no, l.Path, l.By, want)
			continue
		}
		_, remix := tagTrack[no]
		if remix != (l.By == ByFileName) || remix != (l.Tagged != "") {
			t.Errorf("track %d: by %s tagged %q", no, l.By, l.Tagged)
		}
	}
	if got := r.Tracks[3].Tagged; got != "Scum (Frenetic Mix)" {
		t.Errorf("track 4 tagged %q", got)
	}
}

// Two files claim one position with the same title and no number in the
// file name: never guessed.
func TestLocateContestedStaysUnguessed(t *testing.T) {
	m := fstest.MapFS{
		"A/B/Song.flac":      titled(1, "Song", 1),
		"A/B/Song copy.flac": titled(1, "Song", 2),
	}
	r := Locate(m, "A", "B", 0, []Track{{Disc: 1, Number: 1, Name: "Song", HasFile: true}})
	if r.Tracks[0].By != NotFound {
		t.Fatalf("%+v", r.Tracks[0])
	}
}

// Two files claim one position and the file names give no numbers: the
// title tag decides.
func TestLocateContestedByTitle(t *testing.T) {
	m := fstest.MapFS{
		"A/B/Song.flac":         titled(1, "Song", 1),
		"A/B/Song (remix).flac": titled(1, "Song (Club Remix)", 2),
	}
	r := Locate(m, "A", "B", 0, []Track{{Disc: 1, Number: 1, Name: "Song", HasFile: true}})
	if r.Tracks[0].Path != "A/B/Song.flac" {
		t.Fatalf("%+v", r.Tracks[0])
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
