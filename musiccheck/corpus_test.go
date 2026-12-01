package musiccheck

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestReferenceIdentity reproduces Phase 0's S1 on the 22 reference tracks,
// offline, from recorded AcoustID answers. The tracks are real library
// files, so they live outside this tree: set MCHECK_REF to the folder with
// ref.json, audio/ and acoustid-cache/ (corpus/ref in the private repo).
// MCHECK_REF_RECORD=1 plus MCHECK_ACOUSTID_APP_KEY records the answers
// (online, once); without it the test never calls out.
func TestReferenceIdentity(t *testing.T) {
	dir := os.Getenv("MCHECK_REF")
	if dir == "" {
		t.Skip("MCHECK_REF not set")
	}
	if testing.Short() {
		t.Skip("decodes 22 real tracks (~2 min); skipped in -short")
	}
	record := os.Getenv("MCHECK_REF_RECORD") == "1"
	var ref []struct {
		Path     string             `json:"path"`
		Expected string             `json:"expected"`
		Tag      string             `json:"tag_recording"`
		S1       map[string]float64 `json:"s1_fpcalc"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "ref.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &ref); err != nil {
		t.Fatal(err)
	}
	cache, err := OpenCache(filepath.Join(dir, "acoustid-cache"), 0)
	if err != nil {
		t.Fatal(err)
	}
	// Replay never calls out: the discard port makes a missing answer an
	// error instead of a silent live lookup.
	a := &AcoustID{AppKey: "offline", BaseURL: "http://127.0.0.1:9", Cache: cache}
	if record {
		a = &AcoustID{AppKey: os.Getenv("MCHECK_ACOUSTID_APP_KEY"), UserKey: os.Getenv("MCHECK_ACOUSTID_USER_KEY"),
			UserAgent: "holyarrs-music-checks-test/0.1", Cache: cache}
	}
	audio := os.DirFS(filepath.Join(dir, "audio"))
	confident := func(m map[string]float64) []string {
		var o []string
		for id, s := range m {
			if s >= 0.8 {
				o = append(o, id)
			}
		}
		sort.Strings(o)
		return o
	}
	var same, absent, unsure, notDecoded int
	for _, r := range ref {
		fr := CheckFile(audio, r.Path, FileOptions{FingerprintSeconds: FingerprintSeconds})
		if fr.Integrity != Pass {
			t.Errorf("%s: integrity %s %v", r.Path, fr.Integrity, fr.Reasons)
		}
		s1 := confident(r.S1)
		if fr.Fingerprint == "" {
			// AAC/ALAC: no pure-Go decoder, so identity can't run (S1 used ffmpeg PCM for these)
			if !strings.HasSuffix(strings.ToLower(r.Path), ".m4a") {
				t.Errorf("%s: no fingerprint", r.Path)
			}
			notDecoded++
			continue
		}
		ms, err := a.Lookup(context.Background(), fr.Fingerprint, int(fr.Seconds+0.5))
		if err != nil {
			if !record {
				t.Errorf("%s: no recorded AcoustID answer (re-record with MCHECK_REF_RECORD=1): %v", r.Path, err)
				continue
			}
			t.Errorf("%s: lookup: %v", r.Path, err)
			continue
		}
		got := map[string]float64{}
		for _, m := range ms {
			got[m.RecordingID] = m.Score
		}
		// (a) the same recording(s) as fpcalc in S1
		if g := confident(got); strings.Join(g, ",") != strings.Join(s1, ",") {
			t.Errorf("%s: confident %v, S1 fpcalc %v", r.Path, g, s1)
		} else if len(s1) == 0 {
			absent++
		} else {
			same++
		}
		// (b) the verdict against what HolyArrs (else the tag) expects
		exp := r.Expected
		if exp == "" {
			exp = r.Tag
		}
		if exp == "" {
			continue
		}
		want := Unknown
		switch {
		case r.S1[exp] >= 0.8:
			want = Pass
		case len(s1) > 0:
			want = Unsure
		}
		tr := Track{Disc: 1, Number: 1, RecordingID: exp}
		id := Identify(context.Background(), a, []IdentityFile{{Track: tr, Fingerprint: fr.Fingerprint, Seconds: fr.Seconds}}, []Track{tr}, IdentityOptions{})
		if id.Tracks[0].Status != want {
			t.Errorf("%s: identity %s, want %s (%s)", r.Path, id.Tracks[0].Status, want, id.Tracks[0].Reason)
		}
		if want == Unsure {
			unsure++
		}
	}
	t.Logf("%d tracks: %d same recording as fpcalc, %d absent from AcoustID (both engines), %d unsure vs expectation, %d m4a not decoded",
		len(ref), same, absent, unsure, notDecoded)
}
