package musiccheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Cache is a directory of JSON files keyed by a hash. Every write is
// tmp + fsync + rename, so a kill at any moment leaves either the old
// entry or the new one, never half a file. HolyArrs stops plugins with
// SIGKILL and no notice.
type Cache struct {
	Dir string
	TTL time.Duration // 0 = entries never expire
}

// OpenCache creates dir if needed and removes stale .tmp files left by a kill.
func OpenCache(dir string, ttl time.Duration) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return &Cache{Dir: dir, TTL: ttl}, nil
}

// Key hashes parts into a cache key.
func Key(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Get loads the entry into v; false if absent, expired or unreadable.
func (c *Cache) Get(key string, v any) bool {
	if c == nil {
		return false
	}
	p := filepath.Join(c.Dir, key+".json")
	if c.TTL > 0 {
		st, err := os.Stat(p)
		if err != nil || time.Since(st.ModTime()) > c.TTL {
			return false
		}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

// Put stores v under key.
func (c *Cache) Put(key string, v any) error {
	if c == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(c.Dir, key+".json"), b, 0o600)
}

// WriteFileAtomic writes data to path via a fsynced temp file and a rename.
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// limiter spaces calls at least every interval apart.
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func (l *limiter) wait(ctx context.Context) error {
	l.mu.Lock()
	now := time.Now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.interval)
	l.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// backoff pushes the next allowed call out (after a 429 or 503).
func (l *limiter) backoff(d time.Duration) {
	l.mu.Lock()
	if n := time.Now().Add(d); n.After(l.next) {
		l.next = n
	}
	l.mu.Unlock()
}
