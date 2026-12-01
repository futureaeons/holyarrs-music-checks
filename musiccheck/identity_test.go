package musiccheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeAcoustID answers lookups from a map fingerprint -> body.
func fakeAcoustID(t *testing.T, answers map[string]string) (*httptest.Server, *int32) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.URL.Path != "/v2/lookup" || r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("nothing belongs in the URL, got %q", r.URL.RawQuery)
		}
		if r.Header.Get("Acoustid-App-Key") != "app-secret" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","error":{"code":4,"message":"invalid API key"}}`))
			return
		}
		_ = r.ParseForm()
		if r.Form.Get("meta") != "recordingids" || r.Form.Get("duration") == "" {
			t.Errorf("form: %v", r.Form)
		}
		body, ok := answers[r.Form.Get("fingerprint")]
		if !ok {
			body = `{"status":"ok","results":[]}`
		}
		if strings.Contains(body, `"code"`) {
			w.WriteHeader(http.StatusBadRequest)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func ok(recs ...string) string {
	type rec struct {
		ID string `json:"id"`
	}
	type res struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []rec   `json:"recordings"`
	}
	var rs []res
	for i := 0; i+1 < len(recs); i += 2 {
		var score float64
		_ = json.Unmarshal([]byte(recs[i+1]), &score)
		rs = append(rs, res{ID: "a" + recs[i], Score: score, Recordings: []rec{{ID: recs[i]}}})
	}
	b, _ := json.Marshal(map[string]any{"status": "ok", "results": rs})
	return string(b)
}

func release(recs ...string) []Track {
	var o []Track
	for i, r := range recs {
		o = append(o, Track{Disc: 1, Number: i + 1, RecordingID: r})
	}
	return o
}

func ifiles(tr []Track, fps ...string) []IdentityFile {
	var o []IdentityFile
	for i, fp := range fps {
		o = append(o, IdentityFile{Track: tr[i], Fingerprint: fp, Seconds: 200})
	}
	return o
}

func TestIdentify(t *testing.T) {
	srv, _ := fakeAcoustID(t, map[string]string{
		"fp1": ok("r1", "0.97"),
		"fp2": ok("r2", "0.95", "rX", "0.95"), // expected among ties
		"fp3": ok("rDup", "0.93"),             // MusicBrainz duplicate: another recording
		"fp4": ok("r1", "0.91"),               // sounds like track 1
		"fp5": ok("r5", "0.4"),                // weak
		"fpF": ok("rForeign", "0.99"),
	})
	rel := release("r1", "r2", "r3", "r4", "r5")
	mk := func() *AcoustID { return &AcoustID{AppKey: "app-secret", BaseURL: srv.URL + "/v2"} }
	ctx := context.Background()

	r := Identify(ctx, mk(), ifiles(rel, "fp1", "fp2", "fp3", "", "fp5"), rel, IdentityOptions{})
	want := []Status{Pass, Pass, Unsure, Unknown, Unknown}
	for i, w := range want {
		if r.Tracks[i].Status != w {
			t.Errorf("track %d: %s want %s (%s)", i+1, r.Tracks[i].Status, w, r.Tracks[i].Reason)
		}
	}
	if r.Status != Pass {
		t.Errorf("album %s want pass (2 of 3 checked match): %v", r.Status, r.Reasons)
	}

	// a file that sounds like another track of the release: unsure
	r = Identify(ctx, mk(), ifiles(rel, "fp1", "fp2", "fp3", "fp4"), rel, IdentityOptions{})
	if r.Status != Unsure || !strings.Contains(r.Tracks[3].Reason, "track 1-1") {
		t.Errorf("swapped: %s %v / %s", r.Status, r.Reasons, r.Tracks[3].Reason)
	}

	// half the tracks are recordings from elsewhere: fail
	r = Identify(ctx, mk(), ifiles(rel, "fp1", "fpF"), rel, IdentityOptions{})
	if r.Status != Fail {
		t.Errorf("foreign: %s %v", r.Status, r.Reasons)
	}

	// a tag shortcut passes without a lookup
	files := ifiles(rel, "fpF")
	files[0].TagRecID = "R1"
	r = Identify(ctx, mk(), files, rel, IdentityOptions{TrustTags: true})
	if r.Tracks[0].Status != Pass || r.Tracks[0].By != "tag" {
		t.Errorf("tag shortcut: %+v", r.Tracks[0])
	}
}

func TestIdentifyNeverBlocks(t *testing.T) {
	srv, calls := fakeAcoustID(t, map[string]string{"fp1": ok("r1", "0.9")})
	rel := release("r1", "r2")
	ctx := context.Background()

	// no client at all
	r := Identify(ctx, nil, ifiles(rel, "fp1", "fp2"), rel, IdentityOptions{})
	if r.Status != Unknown {
		t.Errorf("nil client: %s", r.Status)
	}
	// wrong key: one refusal, then identity is off for the rest
	a := &AcoustID{AppKey: "wrong", BaseURL: srv.URL + "/v2"}
	r = Identify(ctx, a, ifiles(rel, "fp1", "fp2"), rel, IdentityOptions{})
	if r.Status != Unknown || a.Disabled() == nil || atomic.LoadInt32(calls) != 1 {
		t.Errorf("bad key: %s disabled=%v calls=%d", r.Status, a.Disabled(), *calls)
	}
	if strings.Contains(strings.Join(r.Reasons, " "), "wrong") {
		t.Error("key leaked into a reason")
	}
	// user key required (error 21) also turns identity off
	srv21, _ := fakeAcoustID(t, map[string]string{"fp1": `{"status":"error","error":{"code":21,"message":"user_key_required"}}`})
	a = &AcoustID{AppKey: "app-secret", BaseURL: srv21.URL + "/v2"}
	r = Identify(ctx, a, ifiles(rel, "fp1", "fp2"), rel, IdentityOptions{})
	if r.Status != Unknown || !IsKeyError(a.Disabled()) || !strings.Contains(strings.Join(r.Reasons, " "), "user key") {
		t.Errorf("error 21: %s %v", r.Status, r.Reasons)
	}
	// AcoustID down: transient, rest not checked, still unknown
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer down.Close()
	a = &AcoustID{AppKey: "app-secret", BaseURL: down.URL}
	r = Identify(ctx, a, ifiles(rel, "fp1", "fp2"), rel, IdentityOptions{})
	if r.Status != Unknown || a.Disabled() != nil {
		t.Errorf("down: %s disabled=%v", r.Status, a.Disabled())
	}
}

func TestAcoustIDCache(t *testing.T) {
	srv, calls := fakeAcoustID(t, map[string]string{"fp1": ok("r1", "0.9")})
	c, err := OpenCache(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	a := &AcoustID{AppKey: "app-secret", BaseURL: srv.URL + "/v2", Cache: c}
	for i := 0; i < 2; i++ {
		ms, err := a.Lookup(context.Background(), "fp1", 200)
		if err != nil || len(ms) != 1 || ms[0].RecordingID != "r1" {
			t.Fatalf("lookup %d: %v %v", i, ms, err)
		}
	}
	if *calls != 1 {
		t.Errorf("cache missed: %d calls", *calls)
	}
	// an offline client answers from the cache only
	off := &AcoustID{AppKey: "x", BaseURL: "http://127.0.0.1:9", Cache: c}
	if ms, err := off.Lookup(context.Background(), "fp1", 200); err != nil || len(ms) != 1 {
		t.Errorf("offline: %v %v", ms, err)
	}
}
