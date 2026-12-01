// Package musiccheck checks music files for damage, for the shape of the
// album they claim to be, and (optionally) for their AcoustID identity.
//
// It is pure Go with no cgo and no helper programs, so it runs inside the
// HolyArrs plugin sandbox. It holds no HolyArrs code: callers pass a
// filesystem, the album's expected tracks, and options.
package musiccheck

import "fmt"

// Status is the outcome of one check, or of a whole album.
//
// A check answers pass, fail or unknown; identity can also answer unsure.
// An album answers pass, unsure or fail. Unknown never counts as a fail.
type Status string

const (
	Pass    Status = "pass"
	Fail    Status = "fail"
	Unsure  Status = "unsure"
	Unknown Status = "unknown"
)

// findings collects reasons (why a check failed or is unsure) and notes
// (worth knowing, never a fail).
type findings struct {
	Reasons []string `json:"reasons,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

func (f *findings) reason(format string, a ...any) {
	f.Reasons = append(f.Reasons, fmt.Sprintf(format, a...))
}

func (f *findings) note(format string, a ...any) {
	f.Notes = append(f.Notes, fmt.Sprintf(format, a...))
}

// worst folds check outcomes into an album outcome: any fail is a fail,
// then any unsure is unsure. Unknown is ignored.
func worst(ss ...Status) Status {
	out := Pass
	for _, s := range ss {
		switch s {
		case Fail:
			return Fail
		case Unsure:
			out = Unsure
		}
	}
	return out
}

// Verb picks the singular or plural form for a count ("1 of 3 tracks
// has", "2 of 3 tracks have").
func Verb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func verb(n int, one, many string) string { return Verb(n, one, many) }
