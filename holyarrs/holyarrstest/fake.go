// Package holyarrstest is a HolyArrs 1.3.6 stand-in for tests: it serves
// recorded (synthetic) API answers from a folder in the shapes the
// holyarrs package reads, and lets a test make calls fail, swap an answer
// or watch what was sent. Only tests import it.
package holyarrstest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Token is the only plugin token the fake accepts.
const Token = "tok-0123456789abcdef0123456789abcdef"

// Server answers like HolyArrs. Keys are "METHOD /path" (no query).
type Server struct {
	*httptest.Server
	Dir string // folder of answers: albums_<artist>.json, tracks_<album>.json, ...

	mu     sync.Mutex
	fail   map[string][]int
	calls  map[string]int
	bodies map[string][][]byte
	over   map[string][]byte // swapped answers; nil value = 404
	answer map[string]answer // swapped status + body, any method
	checks chan []byte       // import-check jobs waiting to be polled
	// PollWait is how long an empty import-check poll waits before its 204
	// (HolyArrs waits 25 s; tests want it short).
	PollWait time.Duration
}

// PushImportCheck queues an import-check job (op "check") with id and the
// payload as JSON; the next poll gets it.
func (s *Server) PushImportCheck(id string, payload []byte) {
	b, _ := json.Marshal(map[string]any{"id": id, "op": "check", "payload": json.RawMessage(payload)})
	s.checks <- b
}

// New starts a fake serving the answers in dir; it stops with the test.
func New(t testing.TB, dir string) *Server {
	t.Helper()
	s := &Server{Dir: dir, fail: map[string][]int{}, calls: map[string]int{}, bodies: map[string][][]byte{}, over: map[string][]byte{}, answer: map[string]answer{},
		checks: make(chan []byte, 64), PollWait: 20 * time.Millisecond}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// Fail makes the next calls of key answer these statuses, in order, before
// the real answer.
func (s *Server) Fail(key string, statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[key] = append(s.fail[key], statuses...)
}

// Set swaps the answer of a GET key (e.g. "GET /api/v1/albums/9001/tracks")
// for body; a nil body makes it 404.
func (s *Server) Set(key string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over[key] = body
}

// Calls is how many times key was called.
func (s *Server) Calls(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[key]
}

// Body is the last request body sent to key.
func (s *Server) Body(key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.bodies[key]; len(b) > 0 {
		return b[len(b)-1]
	}
	return nil
}

// Bodies is every request body sent to key, in order.
func (s *Server) Bodies(key string) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.bodies[key]...)
}

// AllBodies is every request body the fake was sent, any key.
func (s *Server) AllBodies() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]byte
	for _, b := range s.bodies {
		out = append(out, b...)
	}
	return out
}

// Answer swaps the answer of any key (method + path) for status + body,
// e.g. a 429 on notify for every call until swapped back with Answer(key, 0, nil).
func (s *Server) Answer(key string, status int, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.answer, key)
		return
	}
	s.answer[key] = answer{status, body}
}

type answer struct {
	status int
	body   []byte
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	s.mu.Lock()
	s.calls[key]++
	if q := s.fail[key]; len(q) > 0 {
		s.fail[key] = q[1:]
		s.mu.Unlock()
		w.WriteHeader(q[0])
		_, _ = io.WriteString(w, `{"error":"made to fail"}`)
		return
	}
	b, _ := io.ReadAll(r.Body)
	if len(b) > 0 {
		s.bodies[key] = append(s.bodies[key], b)
	}
	over, swapped := s.over[key]
	ans, answered := s.answer[key]
	s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+Token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"plugin token not accepted"}`)
		return
	}
	if answered {
		w.WriteHeader(ans.status)
		_, _ = w.Write(ans.body)
		return
	}
	if swapped {
		if over == nil {
			notFound(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(over)
		return
	}
	p := r.URL.Path
	file := ""
	switch {
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/titles/") && strings.HasSuffix(p, "/albums"):
		file = "albums_" + strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/titles/"), "/albums") + ".json"
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/albums/") && strings.HasSuffix(p, "/tracks"):
		file = "tracks_" + strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/albums/"), "/tracks") + ".json"
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/albums/") && !strings.Contains(strings.TrimPrefix(p, "/api/v1/albums/"), "/"):
		file = "album_" + strings.TrimPrefix(p, "/api/v1/albums/") + ".json"
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/titles/") && !strings.Contains(strings.TrimPrefix(p, "/api/v1/titles/"), "/"):
		file = "title_" + strings.TrimPrefix(p, "/api/v1/titles/") + ".json"
	case r.Method == "GET" && p == "/api/v1/library-folders":
		file = "library_folders.json"
	case r.Method == "GET" && p == "/api/v1/titles" && r.URL.Query().Has("brief"):
		file = "titles_brief.json"
	case r.Method == "POST" && p == "/api/v1/plugin-hooks/notify",
		r.Method == "PUT" && p == "/api/v1/plugin-hooks/home-widget",
		r.Method == "PUT" && p == "/api/v1/plugin-hooks/pages",
		r.Method == "POST" && p == "/api/v1/plugin-hooks/pages":
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == "POST" && p == "/api/v1/plugin-hooks/import-check":
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == "GET" && p == "/api/v1/plugin-hooks/import-check":
		select {
		case b := <-s.checks:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		case <-time.After(s.PollWait):
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
		return
	case r.Method == "GET" && p == "/api/v1/downloads/view":
		file = "downloads_view.json"
	case r.Method == "GET" && p == "/api/v1/plugin-hooks/pages":
		_, _ = io.WriteString(w, `{"id":"j1","op":"file","payload":{"path":"index.html"}}`)
		return
	}
	if file == "" || strings.ContainsAny(file, `/\`) {
		notFound(w)
		return
	}
	body, err := os.ReadFile(filepath.Join(s.Dir, file))
	if err != nil {
		notFound(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":"not found"}`)
}
