package holyarrs

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func readLines(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "events", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 4<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	return out
}

func onePayload(t *testing.T, name string) (EventLine, Payload) {
	t.Helper()
	ls := readLines(t, name)
	l, err := ParseLine(ls[0])
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.Decode()
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

func TestImportDone(t *testing.T) {
	l, p := onePayload(t, "import_done.jsonl")
	if l.Event != EventImport || l.ID != 24871 || p.Kind != "import_done" {
		t.Fatalf("line %+v kind %q", l, p.Kind)
	}
	if p.Artist == nil || p.Artist.ID != 42 {
		t.Fatalf("artist %+v", p.Artist)
	}
	if got := p.SlotIDs(); !slices.Equal(got, []int64{501, 502, 503}) {
		t.Fatalf("slots %v", got)
	}
	if got := p.PlacedNames(); !slices.Equal(got, []string{"01 - Morning Bell.flac", "02 - Copper Wire.flac", "03 - Small Hours.flac"}) {
		t.Fatalf("placed %v", got)
	}
	name, year, ok := p.AlbumHint()
	if !ok || name != "Small Hours" || year != 2025 {
		t.Fatalf("hint %q %d %v", name, year, ok)
	}
	if p.Upgraded() || p.Partly() {
		t.Fatal("not an upgrade or partial")
	}
}

func TestPartlyDonePrefersPlaced(t *testing.T) {
	_, p := onePayload(t, "import_partly_done.jsonl")
	if !p.Partly() {
		t.Fatal("partly")
	}
	if got := p.SlotIDs(); !slices.Equal(got, []int64{501, 502}) {
		t.Fatalf("placed_slot_ids first: %v", got)
	}
}

func TestUpgraded(t *testing.T) {
	l, p := onePayload(t, "upgraded.jsonl")
	if l.Event != EventUpgraded || !p.Upgraded() {
		t.Fatalf("%s upgraded=%v", l.Event, p.Upgraded())
	}
	if p.SlotIDs() != nil {
		t.Fatal("file_replaced carries no slot ids")
	}
	if got := p.NewFileIDs(); !slices.Equal(got, []int64{70012}) {
		t.Fatalf("new file %v", got)
	}
	if w := Of(p); w.Empty() {
		t.Fatal("want empty")
	}
}

func TestByHandOneSlotEach(t *testing.T) {
	ls := readLines(t, "by_hand.jsonl")
	if len(ls) != 3 {
		t.Fatalf("%d lines", len(ls))
	}
	for i, b := range ls {
		l, err := ParseLine(b)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := l.Decode()
		if b, _ := p.Data["by_hand"].(bool); !b || len(p.SlotIDs()) != 1 || p.SlotIDs()[0] != int64(501+i) {
			t.Fatalf("line %d: %+v", i, p.Data)
		}
	}
}

// By hand over an album already held: per file an import_done marked
// upgraded (slot id, no placed_slot_ids) and a file_replaced (new file id,
// one track, no slot id), in the order HolyArrs 1.3.6 sent them live.
func TestByHandUpgradePairs(t *testing.T) {
	ls := readLines(t, "by_hand_upgrade.jsonl")
	if len(ls) != 6 {
		t.Fatalf("%d lines", len(ls))
	}
	for i, b := range ls {
		l, err := ParseLine(b)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := l.Decode()
		n := int64(i / 2)
		if byHand, _ := p.Data["by_hand"].(bool); !byHand || !p.Upgraded() || len(p.Tracks) != 1 || p.Tracks[0].Number != int(n)+1 {
			t.Fatalf("line %d: %+v", i, p)
		}
		if i%2 == 0 {
			if l.Event != EventImport || !slices.Equal(p.SlotIDs(), []int64{501 + n}) || p.NewFileIDs() != nil {
				t.Fatalf("line %d import: %v %+v", i, l.Event, p.Data)
			}
		} else if l.Event != EventUpgraded || p.SlotIDs() != nil || len(p.NewFileIDs()) != 1 {
			t.Fatalf("line %d replaced: %v %+v", i, l.Event, p.Data)
		}
	}
}

func TestAdopted(t *testing.T) {
	ls := readLines(t, "adopted.jsonl")
	for _, b := range ls {
		l, err := ParseLine(b)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := l.Decode()
		if l.Event != EventAdopted || p.Artist == nil || p.LibraryFolderID() != 3 || p.Folder() != "Lab Lanterns" {
			t.Fatalf("%+v", p)
		}
		if len(p.Tracks) != 0 || p.SlotIDs() != nil {
			t.Fatal("adopt events name no tracks or slots")
		}
		if _, _, ok := p.AlbumHint(); ok {
			t.Fatal("no hint without tracks")
		}
	}
}

func TestStreamTolerates(t *testing.T) {
	var events []string
	var ids []int64
	var bad, blank int
	var missed int64
	for _, b := range readLines(t, "stream.jsonl") {
		l, err := ParseLine(b)
		switch {
		case errors.Is(err, ErrBlankLine):
			blank++
			continue
		case err != nil:
			bad++
			continue
		}
		events = append(events, l.Event)
		ids = append(ids, l.ID)
		if l.Event == EventMissed {
			if missed, err = l.MissedAfter(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if blank != 1 || bad != 2 {
		t.Fatalf("blank %d bad %d", blank, bad)
	}
	if !slices.Equal(events, []string{EventAdopted, EventImport, EventImport, "library.rename", EventMissed}) {
		t.Fatalf("events %v", events)
	}
	if ids[1] != ids[2] {
		t.Fatal("the stream repeats id 24871 on purpose")
	}
	if missed != 24892 {
		t.Fatalf("missed after %d", missed)
	}
}

func TestAlbumsSpanning(t *testing.T) {
	p := Payload{Tracks: []EventTrack{{Album: "A", Year: 1}, {Album: "B", Year: 2}, {Album: "A", Year: 1}}}
	if _, _, ok := p.AlbumHint(); ok {
		t.Fatal("two albums give no single hint")
	}
	if got := p.Albums(); len(got) != 2 || got[0].Name != "A" || got[1].Name != "B" {
		t.Fatalf("%v", got)
	}
}

func TestUnknownFieldsIgnored(t *testing.T) {
	l, err := ParseLine([]byte(`{"event":"library.import","id":5,"delivery":"d","at":"2026-01-01T00:00:00Z","new_top":1,"payload":{"moment":"import","subject":"s","text":"","at":"2026-01-01T00:00:00Z","artist":{"id":1,"name":"x","later":true},"tracks":[{"album":"a","disc":1,"number":1,"isrc":"z"}],"data":{"slot_ids":[9]},"extra":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.Decode()
	if err != nil || p.Artist.ID != 1 || !slices.Equal(p.SlotIDs(), []int64{9}) {
		t.Fatalf("%v %+v", err, p)
	}
}
