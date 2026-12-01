package audit

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// Package 8 item 2: the album folder's MUSICBRAINZ_ALBUMID tags name a
// pressing other than the chosen one (Terror Twilight: 45 files tagged as
// the deluxe, HolyArrs linked 3 on the 11-track pressing; too oh won nein:
// 9 files tagged 65991, 6 linked on 65990).

const (
	mbid19001 = "00000000-0000-4000-8000-000000019001" // chosen
	mbid19004 = "00000000-0000-4000-8000-000000019004" // US CD, not chosen
)

// retag gives a golden FLAC new Vorbis comments: STREAMINFO is kept, every
// other metadata block is replaced by one VORBIS_COMMENT, the audio is
// untouched.
func retag(t *testing.T, f *fstest.MapFile, kv map[string]string) *fstest.MapFile {
	t.Helper()
	d := f.Data
	if string(d[:4]) != "fLaC" {
		t.Fatal("not flac")
	}
	var si []byte
	i := 4
	for {
		h := d[i]
		n := int(d[i+1])<<16 | int(d[i+2])<<8 | int(d[i+3])
		if h&0x7f == 0 {
			si = d[i+4 : i+4+n]
		}
		i += 4 + n
		if h&0x80 != 0 {
			break
		}
	}
	var vc bytes.Buffer
	le := func(n int) { _ = binary.Write(&vc, binary.LittleEndian, uint32(n)) }
	le(4)
	vc.WriteString("test")
	le(len(kv))
	for k, v := range kv {
		le(len(k) + 1 + len(v))
		vc.WriteString(k + "=" + v)
	}
	var b bytes.Buffer
	b.WriteString("fLaC")
	b.Write([]byte{0, 0, 0, byte(len(si))})
	b.Write(si)
	n := vc.Len()
	b.Write([]byte{0x84, byte(n >> 16), byte(n >> 8), byte(n)})
	b.Write(vc.Bytes())
	b.Write(d[i:])
	return &fstest.MapFile{Data: b.Bytes()}
}

// taggedSmallHours is album 9001's three clean clips, each tagged with its
// position and the given release id.
func taggedSmallHours(t *testing.T, release string) fstest.MapFS {
	m := smallHours(t)
	for p, f := range m {
		no := strings.TrimPrefix(filepath.Base(p), "0")[:1]
		title := strings.TrimSuffix(filepath.Base(p)[5:], ".flac")
		m[p] = retag(t, f, map[string]string{"TRACKNUMBER": no, "DISCNUMBER": "1", "TITLE": title, "MUSICBRAINZ_ALBUMID": release})
	}
	return m
}

// unlinkTrack3 makes HolyArrs hold no file for track 3 (slot 503), as when
// its scan linked only some of the folder's files.
func unlinkTrack3(t *testing.T, r *rig) {
	b, err := os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))
	if err != nil {
		t.Fatal(err)
	}
	var at holyarrs.AlbumTracks
	if err := json.Unmarshal(b, &at); err != nil {
		t.Fatal(err)
	}
	at.Tracks[2].Slots[0].FileID = nil
	at.Tracks[2].Slots[0].State = "wanted"
	b, _ = json.Marshal(at)
	r.f.Set(tracks9001, b)
}

// Files that pass, while HolyArrs left a track without a file that the
// folder holds as another pressing: unsure, naming the pressing the tags
// name, never messaged.
func TestPassTaggedAsAnotherPressingIsUnsure(t *testing.T) {
	r := newRig(t, Config{Roots: []Root{{Name: "music", FS: taggedSmallHours(t, mbid19004)}}, Options: musiccheck.Options{Level: musiccheck.LevelIntegrity}})
	r.cfg.Check = nil
	r.a = New(r.st, r.c, r.cfg)
	unlinkTrack3(t, r)
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || a.Tell {
		t.Fatalf("%+v", a)
	}
	const lead = "files are tagged as another pressing: Small Hours (2025, US, 2×CD, 2CD deluxe, 3 tracks), 3 of 3 files; choose it on the album page"
	if !strings.HasPrefix(a.Why, lead) {
		t.Fatalf("why: %q", a.Why)
	}
}

// What doesn't move: every file linked (the tags only name an equivalent
// pressing; no album read), the tags name the chosen pressing, a track
// without a file but no tags, and damaged files.
func TestTaggedPressingLeavesOthersAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fsys   func(*testing.T) fstest.MapFS
		unlink bool
		level  musiccheck.Level
		result string
		calls  int
	}{
		{"all linked", func(t *testing.T) fstest.MapFS { return taggedSmallHours(t, mbid19004) }, false, musiccheck.LevelIntegrity, "pass", 0},
		{"tags name the chosen pressing", func(t *testing.T) fstest.MapFS { return taggedSmallHours(t, mbid19001) }, true, musiccheck.LevelIntegrity, "pass", 1},
		{"no tags", smallHours, true, musiccheck.LevelIntegrity, "pass", 0},
		{"damaged", func(t *testing.T) fstest.MapFS {
			m := taggedSmallHours(t, mbid19004)
			m["Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac"] = retag(t, goldenFile(t, "trunc50.flac"),
				map[string]string{"TRACKNUMBER": "2", "TITLE": "Copper Wire", "MUSICBRAINZ_ALBUMID": mbid19004})
			return m
		}, true, musiccheck.LevelIntegrity, "fail", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, Config{Roots: []Root{{Name: "music", FS: tc.fsys(t)}}, Options: musiccheck.Options{Level: tc.level}})
			r.cfg.Check = nil
			r.a = New(r.st, r.c, r.cfg)
			if tc.unlink {
				unlinkTrack3(t, r)
			}
			r.start()
			r.feed("import_done.jsonl")
			a := r.waitAlbum(9001, 10*time.Second)
			if a.Result != tc.result || strings.Contains(a.Why, "another pressing") {
				t.Fatalf("%+v", a)
			}
			if n := r.f.Calls(album9001); n != tc.calls {
				t.Fatalf("album read %d times, want %d", n, tc.calls)
			}
		})
	}
}

// taggedFailRig: album 9001's clips tagged as 19004, the chosen pressing
// with the given lengths, 19004 (the only other pressing) with its own.
// The clips are 8 s each.
func taggedFailRig(t *testing.T, chosen, tagged [3]int) *rig {
	t.Helper()
	r := engineRig(t, taggedSmallHours(t, mbid19004))
	b, _ := os.ReadFile(filepath.Join(apiDir, "tracks_9001.json"))
	var at holyarrs.AlbumTracks
	if err := json.Unmarshal(b, &at); err != nil {
		t.Fatal(err)
	}
	for i := range at.Tracks {
		n := chosen[i]
		at.Tracks[i].LengthMS = &n
	}
	b, _ = json.Marshal(at)
	r.f.Set(tracks9001, b)
	b, _ = os.ReadFile(filepath.Join(apiDir, "album_9001.json"))
	var al map[string]any
	if err := json.Unmarshal(b, &al); err != nil {
		t.Fatal(err)
	}
	var keep []any
	for _, p := range al["pressings"].([]any) {
		pm := p.(map[string]any)
		var lens [3]int
		switch pm["mbid"] {
		case mbid19001:
			lens = chosen
		case mbid19004:
			lens = tagged
		default:
			continue
		}
		for i, tr := range pm["tracks"].([]any) {
			tr.(map[string]any)["length_ms"] = lens[i]
		}
		keep = append(keep, pm)
	}
	al["pressings"] = keep
	b, _ = json.Marshal(al)
	r.f.Set(album9001, b)
	return r
}

// A fail on lengths alone that no pressing fits by score, where every
// failing file fits the pressing its tags name (Imminent Starvation, North:
// tagged as the vinyl, Le Bal fits the vinyl's length, Eure doesn't):
// unsure, naming the tagged pressing.
func TestShapeFailTaggedAsAnotherPressingIsUnsure(t *testing.T) {
	r := taggedFailRig(t, [3]int{8000, 8000, 295426}, [3]int{90000, 8000, 8000})
	r.start()
	r.feed("import_done.jsonl")
	a := r.waitAlbum(9001, 10*time.Second)
	if a.Result != "unsure" || a.Tell || !strings.HasPrefix(a.Why, "files are tagged as another pressing: Small Hours (2025, US") {
		t.Fatalf("%+v", a)
	}
}

// The tags don't explain the fail when a failing file doesn't fit the
// tagged pressing either: the fail stands, whether the tagged pressing
// scores the same as the chosen one (Grauzone: the CD's lengths equal the
// vinyl's on every failing track) or worse.
func TestShapeFailTaggedUnexplainedStands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tagged [3]int
	}{
		{"tie", [3]int{8000, 8000, 295426}},
		{"worse", [3]int{8000, 90000, 90000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := taggedFailRig(t, [3]int{8000, 8000, 295426}, tc.tagged)
			r.start()
			r.feed("import_done.jsonl")
			a := r.waitAlbum(9001, 10*time.Second)
			if a.Result != "fail" || strings.Contains(a.Why, "another pressing") {
				t.Fatalf("%+v", a)
			}
			if n := r.f.Calls(album9001); n != 1 {
				t.Fatalf("album read %d times", n)
			}
		})
	}
}

// TaggedPressing: a majority of the folder's files, a not-chosen pressing,
// official or not (the files say what they are).
func TestTaggedPressing(t *testing.T) {
	ps := []holyarrs.Pressing{
		{MBID: "chosen", Name: "X", Chosen: true},
		{MBID: "deluxe", Name: "X", Status: "official", Country: "XW", TrackCount: 45},
		{MBID: "boot", Name: "X", Status: "bootleg", TrackCount: 9},
	}
	for _, tc := range []struct {
		ids   map[string]int
		files int
		want  string
	}{
		{map[string]int{"deluxe": 45}, 45, "deluxe"},
		{map[string]int{"DELUXE": 30, "boot": 5}, 45, "deluxe"},
		{map[string]int{"deluxe": 22}, 45, ""}, // not a majority
		{map[string]int{"chosen": 45}, 45, ""},
		{map[string]int{"unknown": 45}, 45, ""},
		{map[string]int{"boot": 9}, 9, "boot"},
	} {
		p, n, ok := TaggedPressing(tc.ids, tc.files, ps)
		if got := map[bool]string{true: p.MBID}[ok]; got != tc.want || ok && n != tc.ids[p.MBID]+tc.ids[strings.ToUpper(p.MBID)] {
			t.Errorf("%v of %d: got %q (%d)", tc.ids, tc.files, got, n)
		}
	}
	f := taggedFit(ps[2], 9, 9)
	if w := Why(musiccheck.Verdict{Result: musiccheck.Unsure, OtherPressing: f}); !strings.HasPrefix(w, "files are tagged as another pressing: X (9 tracks), bootleg, 9 of 9 files;") {
		t.Fatalf("%q", w)
	}
}
