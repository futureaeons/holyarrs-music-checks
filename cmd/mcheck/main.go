// mcheck runs the musiccheck engine outside HolyArrs, for development and
// corpus runs. Output is JSON lines on stdout.
//
//	mcheck file <file>...                integrity per file
//	mcheck fp <file>...                  fingerprint per file (FLAC, MP3, Ogg)
//	mcheck check [flags] <dir>...        one verdict per album folder
//	mcheck locate <root> < cases         one LocateResult per case line
//	mcheck audit [flags] <root> < cases  Locate + verdict per case line
//
// A case line is {"id","artist","album","year","album_info":{release_mbid,
// release_group_mbid, tracks:[{disc,number,name,length_ms,recording_id,
// has_file}]}}.
//
// AcoustID keys come from MCHECK_ACOUSTID_APP_KEY and MCHECK_ACOUSTID_USER_KEY
// (or files named by --app-key-file / --user-key-file) and are never printed.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

const userAgent = "holyarrs-music-checks-mcheck/0.1 ( https://github.com/futureaeons/holyarrs-music-checks )"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "file":
		for _, p := range args {
			fr := musiccheck.CheckFile(os.DirFS(filepath.Dir(p)), filepath.Base(p), musiccheck.FileOptions{})
			_ = enc.Encode(fr)
		}
	case "fp":
		for _, p := range args {
			fr := musiccheck.CheckFile(os.DirFS(filepath.Dir(p)), filepath.Base(p), musiccheck.FileOptions{FingerprintSeconds: musiccheck.FingerprintSeconds})
			_ = enc.Encode(map[string]any{"path": p, "integrity": fr.Integrity, "seconds": fr.Seconds, "fingerprint": fr.Fingerprint, "elapsed_ms": fr.ElapsedMS})
		}
	case "locate":
		if len(args) != 1 {
			usage()
		}
		root := os.DirFS(args[0])
		eachCase(func(c auditCase) {
			t := time.Now()
			r := musiccheck.Locate(root, c.Artist, c.Album, c.Year, c.AlbumInfo.Tracks)
			_ = enc.Encode(map[string]any{"id": c.ID, "ms": time.Since(t).Milliseconds(), "result": r})
		})
	case "check":
		fl, opt := engineFlags(cmd)
		albumFile := fl.String("album", "", "album JSON {release_mbid, tracks:[...]} the folder should match")
		_ = fl.Parse(args)
		if fl.NArg() == 0 {
			usage()
		}
		o := opt()
		o.ExpectAll = true
		var album *musiccheck.Album
		if *albumFile != "" {
			b, err := os.ReadFile(*albumFile)
			if err != nil {
				die("album: %v", err)
			}
			album = &musiccheck.Album{}
			if err := json.Unmarshal(b, album); err != nil {
				die("album: %v", err)
			}
		}
		for _, dir := range fl.Args() {
			fsys := os.DirFS(dir)
			var loc musiccheck.LocateResult
			if album != nil {
				loc = musiccheck.LocateInFolder(fsys, ".", album.Tracks)
			} else {
				loc = musiccheck.LocateResult{AlbumDir: "."}
			}
			v := musiccheck.CheckAlbum(ctx, fsys, loc, album, o)
			v.AlbumDir = dir
			_ = enc.Encode(map[string]any{"dir": dir, "verdict": v, "peak_rss_kib": peakRSSKiB()})
		}
	case "audit":
		fl, opt := engineFlags(cmd)
		_ = fl.Parse(args)
		if fl.NArg() != 1 {
			usage()
		}
		o := opt()
		root := os.DirFS(fl.Arg(0))
		eachCase(func(c auditCase) {
			if ctx.Err() != nil {
				return
			}
			t := time.Now()
			loc := musiccheck.Locate(root, c.Artist, c.Album, c.Year, c.AlbumInfo.Tracks)
			lms := time.Since(t).Milliseconds()
			album := c.AlbumInfo
			v := musiccheck.CheckAlbum(ctx, root, loc, &album, o)
			_ = enc.Encode(map[string]any{"id": c.ID, "artist": c.Artist, "album": c.Album, "locate_ms": lms, "verdict": v, "peak_rss_kib": peakRSSKiB()})
		})
	default:
		usage()
	}
}

type auditCase struct {
	ID        int64            `json:"id"`
	Artist    string           `json:"artist"`
	Album     string           `json:"album"`
	Year      int              `json:"year"`
	AlbumInfo musiccheck.Album `json:"album_info"`
}

func eachCase(fn func(auditCase)) {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var c auditCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			fmt.Fprintf(os.Stderr, "skipping bad case line: %v\n", err)
			continue
		}
		fn(c)
	}
}

func engineFlags(name string) (*flag.FlagSet, func() musiccheck.Options) {
	fl := flag.NewFlagSet(name, flag.ExitOnError)
	level := fl.String("level", "all", "integrity | shape | all")
	acoustid := fl.Bool("acoustid", false, "look fingerprints up in AcoustID (needs a key)")
	appKeyFile := fl.String("app-key-file", "", "file holding the AcoustID application key")
	userKeyFile := fl.String("user-key-file", "", "file holding the AcoustID user key")
	acoustidURL := fl.String("acoustid-url", "", "AcoustID base URL (tests)")
	trustTags := fl.Bool("trust-tags", false, "a matching recording tag passes without a lookup")
	siblings := fl.Bool("siblings", false, "compare with the other releases in the release group (MusicBrainz)")
	mbURL := fl.String("mb-url", "", "MusicBrainz base URL (tests)")
	cacheDir := fl.String("cache", "", "cache directory for AcoustID and MusicBrainz answers")
	offline := fl.Bool("offline", false, "answers from the cache only; never call AcoustID or MusicBrainz")
	return fl, func() musiccheck.Options {
		o := musiccheck.Options{Level: musiccheck.Level(*level), Siblings: *siblings}
		o.Identity.TrustTags = *trustTags
		var cache *musiccheck.Cache
		if *cacheDir != "" {
			var err error
			if cache, err = musiccheck.OpenCache(*cacheDir, 0); err != nil {
				die("cache: %v", err)
			}
		}
		dead := "http://127.0.0.1:9" // discard port: offline runs fail fast instead of calling out
		if *acoustid {
			a := &musiccheck.AcoustID{
				AppKey:    key("MCHECK_ACOUSTID_APP_KEY", *appKeyFile),
				UserKey:   key("MCHECK_ACOUSTID_USER_KEY", *userKeyFile),
				BaseURL:   *acoustidURL,
				UserAgent: userAgent,
				Cache:     cache,
			}
			if *offline {
				a.BaseURL = dead
				if a.AppKey == "" {
					a.AppKey = "offline"
				}
			}
			o.AcoustID = a
		}
		if *siblings {
			m := &musiccheck.MusicBrainz{BaseURL: *mbURL, UserAgent: userAgent, Cache: cache}
			if *offline {
				m.BaseURL = dead
			}
			o.MusicBrainz = m
		}
		return o
	}
}

func key(env, file string) string {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			die("key file: %v", err)
		}
		return strings.TrimSpace(string(b))
	}
	return strings.TrimSpace(os.Getenv(env))
}

func die(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "mcheck: "+f+"\n", a...)
	os.Exit(1)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  mcheck file <file>...
  mcheck fp <file>...
  mcheck check [--album album.json] [--level L] [--acoustid] [--siblings] [--cache DIR] <dir>...
  mcheck locate <root> < cases
  mcheck audit [--level L] [--acoustid] [--siblings] [--cache DIR] <root> < cases`)
	os.Exit(2)
}
