package holyarrs

import (
	"context"
	"errors"
	"testing"
)

func TestFindAlbumBySlots(t *testing.T) {
	f, c := newFake(t)
	_, p := onePayload(t, "import_done.jsonl")
	name, year, _ := p.AlbumHint()
	a, err := FindAlbum(context.Background(), c, p.Artist.ID, Of(p), AlbumKey{name, year})
	if err != nil || a.Summary.ID != 9001 || len(a.Tracks) != 3 {
		t.Fatalf("%v %+v", err, a.Summary)
	}
	// The hint hit first: one tracks call.
	if n := f.Calls("GET /api/v1/albums/9001/tracks") + f.Calls("GET /api/v1/albums/9002/tracks") + f.Calls("GET /api/v1/albums/9003/tracks"); n != 1 {
		t.Fatalf("tracks calls %d", n)
	}
}

func TestFindAlbumHintMisses(t *testing.T) {
	_, c := newFake(t)
	// Renamed album: the hint names nothing, the slots still find it.
	a, err := FindAlbum(context.Background(), c, 42, Want{SlotIDs: []int64{602}}, AlbumKey{"Gone Name", 1999})
	if err != nil || a.Summary.ID != 9002 {
		t.Fatalf("%v %+v", err, a.Summary)
	}
}

func TestFindAlbumByNewFile(t *testing.T) {
	_, c := newFake(t)
	_, p := onePayload(t, "upgraded.jsonl")
	a, err := FindAlbum(context.Background(), c, p.Artist.ID, Of(p), AlbumKey{"Small Hours", 2025})
	if err != nil || a.Summary.ID != 9001 {
		t.Fatalf("%v %+v", err, a.Summary)
	}
}

func TestFindAlbumNone(t *testing.T) {
	_, c := newFake(t)
	if _, err := FindAlbum(context.Background(), c, 42, Want{SlotIDs: []int64{999999}}, AlbumKey{}); !errors.Is(err, ErrNoAlbum) {
		t.Fatalf("%v", err)
	}
	if _, err := FindAlbum(context.Background(), c, 42, Want{}, AlbumKey{}); !errors.Is(err, ErrNoAlbum) {
		t.Fatalf("%v", err)
	}
}

func TestOrderCandidates(t *testing.T) {
	as := []AlbumSummary{{ID: 1, Name: "X", InLibrary: 0}, {ID: 2, Name: "Y", InLibrary: 5}, {ID: 3, Name: "small hours", InLibrary: 0}}
	got := orderCandidates(as, AlbumKey{Name: "Small Hours"})
	if got[0].ID != 3 || got[1].ID != 2 || got[2].ID != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestFilesKey(t *testing.T) {
	f := func(n int64) *int64 { return &n }
	a := []Track{{ID: 1, Slots: []Slot{{ID: 10, FileID: f(100)}}}, {ID: 2, Slots: []Slot{{ID: 20, FileID: f(200)}}}}
	b := []Track{a[1], a[0]} // order does not matter
	if FilesKey(a) == "" || FilesKey(a) != FilesKey(b) {
		t.Fatal("stable")
	}
	c := []Track{a[0], {ID: 2, Slots: []Slot{{ID: 20, FileID: f(201)}}}} // an upgrade
	if FilesKey(a) == FilesKey(c) {
		t.Fatal("a new file changes the key")
	}
	if FilesKey([]Track{{ID: 3, Slots: []Slot{{ID: 30}}}}) != "" {
		t.Fatal("no files, no key")
	}
	dropped := append([]Track{{ID: 9, Dropped: true, Slots: []Slot{{ID: 90, FileID: f(900)}}}}, a...)
	if FilesKey(dropped) != FilesKey(a) {
		t.Fatal("dropped tracks are ignored")
	}
}
