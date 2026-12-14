package report

import (
	"strings"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// Problem is one kind of trouble a finding can have: the findings page
// filters by it and the widget counts it. A finding can have several.
type Problem struct {
	ID    string // [a-z]+, used in the page's data-tags
	Label string
	Hint  string // what it means, shown as the chip's title
}

// Problems in the order the page lists their chips: the ones with a quick
// fix first, then by how bad they usually are.
var Problems = []Problem{
	{"pressing", "Other pressing", "The files fit, or are tagged as, another pressing of this album. One press fixes it."},
	{"damaged", "Damaged files", "A file fails its own integrity check: cut short, broken frames or junk data."},
	{"missing", "Missing tracks", "Tracks of the chosen pressing with no file found."},
	{"length", "Wrong length", "Tracks run longer or shorter than the chosen pressing says."},
	{"boundary", "Moved split", "Two tracks' split point moved; together they are the right length."},
	{"recording", "Wrong recording", "AcoustID hears another recording than this track should be."},
	{"tags", "Recording tags", "A file's MusicBrainz recording tag is missing, names another recording, or names one MusicBrainz has merged. Only read: retag the files, then Re-check."},
	{"edition", "Other edition", "The files fit another release better than this album."},
	{"notfound", "Files not found", "The album's folder or files could not be found in the music folders."},
	{"unverified", "Not verified", "Nothing in the album could be checked."},
	{"other", "Other", "Anything else."},
}

// problemLabel is a problem's label by id ("" if unknown).
func problemLabel(id string) string {
	for _, p := range Problems {
		if p.ID == id {
			return p.Label
		}
	}
	return ""
}

// Why prefixes (audit.Why): one part per check, joined by "; ".
const (
	prefTagged  = "files are tagged as another pressing: "
	prefFits    = "files fit another pressing: "
	prefFiles   = "files: "
	prefShape   = "shape: "
	prefID      = "identity: "
	prefEdition = "edition: "
	prefTags    = "tags: "
	// The tail audit.Why puts after a pressing; the page's button says it.
	choosePressing = "choose it on the album page if that is the one you have"
)

// whyPart is one check's part of a finding's Why.
type whyPart struct {
	Label string // what the page shows before it
	Text  string
	Tags  []string
}

// splitWhy cuts a Why into its checks' parts. Pieces that start with no
// known prefix belong to the part before them (a pressing's "choose it…"
// tail, a capped Why's last words), except identity notes that stand alone.
func splitWhy(why string) []whyPart {
	var out []whyPart
	for _, s := range strings.Split(why, "; ") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, ok := classify(s)
		if !ok && len(out) > 0 && !strings.HasPrefix(s, "identity") {
			if s != choosePressing {
				out[len(out)-1].Text += "; " + s
			}
			continue
		}
		out = append(out, p)
	}
	return out
}

// classify reads one part by its prefix; ok is false for a piece with no
// known prefix (it is then a note).
func classify(s string) (whyPart, bool) {
	has := func(subs ...string) bool {
		for _, x := range subs {
			if strings.Contains(s, x) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasPrefix(s, prefTagged):
		return whyPart{"Tagged as another pressing", strings.TrimPrefix(s, prefTagged), []string{"pressing"}}, true
	case strings.HasPrefix(s, prefFits):
		return whyPart{"Fits another pressing", strings.TrimPrefix(s, prefFits), []string{"pressing"}}, true
	case strings.HasPrefix(s, prefFiles):
		p := whyPart{Label: "Files", Text: strings.TrimPrefix(s, prefFiles)}
		switch {
		case has("couldn't find the files", "none found in the music folders"):
			p.Tags = []string{"notfound"}
		case has("nothing could be verified"):
			p.Tags = []string{"unverified"}
		}
		if has("files damaged") {
			p.Tags = append(p.Tags, "damaged")
		}
		if has("file not found") {
			p.Tags = append(p.Tags, "missing")
		}
		return p, true
	case strings.HasPrefix(s, prefShape):
		p := whyPart{Label: "Tracks", Text: strings.TrimPrefix(s, prefShape)}
		if has("the wrong length", "album runs") {
			p.Tags = append(p.Tags, "length")
		}
		if has("boundary between tracks") {
			p.Tags = append(p.Tags, "boundary")
		}
		if has("tracks missing", "file not found") {
			p.Tags = append(p.Tags, "missing")
		}
		return p, true
	case strings.HasPrefix(s, prefID):
		p := whyPart{Label: "Identity", Text: strings.TrimPrefix(s, prefID)}
		if has("recording", "sound like another track") {
			p.Tags = []string{"recording"}
		}
		return p, true
	case strings.HasPrefix(s, prefEdition):
		return whyPart{"Edition", strings.TrimPrefix(s, prefEdition), []string{"edition"}}, true
	case strings.HasPrefix(s, prefTags):
		return whyPart{tagsLabel, strings.TrimPrefix(s, prefTags), []string{"tags"}}, true
	}
	return whyPart{Label: "Note", Text: s}, false
}

// tagsLabel is the recording-tag part's label on a card.
const tagsLabel = "Recording tags"

// tagIssues says whether the album's recording tags were read and some
// didn't match (0.18.0).
func tagIssues(a state.Album) bool { return a.Tags != nil && a.Tags.Issues() > 0 }

// tagNoteOnly: a pass listed only for its recording tags.
func tagNoteOnly(a state.Album) bool { return a.Result == "pass" && tagIssues(a) }

// ProblemsOf is a finding's problem ids, in Problems order; "other" when
// none of the known ones fits. Nil for a pass or unknown, except a pass
// with recording-tag issues ("tags").
func ProblemsOf(a state.Album) []string {
	if tagNoteOnly(a) {
		return []string{"tags"}
	}
	if a.Result != "fail" && a.Result != "unsure" {
		return nil
	}
	set := map[string]bool{"tags": tagIssues(a)}
	if a.PressingID > 0 {
		set["pressing"] = true
	}
	for _, p := range splitWhy(a.Why) {
		for _, t := range p.Tags {
			set[t] = true
		}
	}
	var out []string
	for _, p := range Problems {
		if set[p.ID] {
			out = append(out, p.ID)
		}
	}
	if len(out) == 0 {
		out = []string{"other"}
	}
	return out
}

// Next steps: what fixes a finding, one per finding (the page's second
// filter row).
const (
	StepPressing = "pressing" // Use this pressing (rescans and re-checks)
	StepReplace  = "replace"  // Turn down and search (keeps the files: delete them to replace)
	StepSource   = "source"   // HolyArrs can't replace them: fix them where they come from
	StepRescan   = "rescan"   // Rescan and Re-check
	StepRetag    = "retag"    // HolyArrs doesn't write tags: retag, then Re-check
)

// Steps are the next-step filters in page order.
var Steps = []Problem{
	{StepPressing, "Use another pressing", "One press: choose the pressing the files fit; HolyArrs rescans and the plugin re-checks."},
	{StepReplace, "Turn down and search", "One press: turn the release down and search for another. Nothing is grabbed and no files are removed; to replace them, delete the bad files, Rescan and re-check, then pick a release."},
	{StepRescan, "Rescan and re-check", "HolyArrs looks at the folder again, then the plugin checks it once the files are linked."},
	{StepSource, "Fix at the source", "Look-only folder: HolyArrs can't replace these files."},
	{StepRetag, "Retag the files", "Neither HolyArrs nor the plugin writes tags: retag the files (Picard), then Re-check."},
}

// otherAlbum says the tags alone made the album unsure and they name
// recordings from another album: the files want replacing, not retagging.
func otherAlbum(a state.Album) bool {
	return a.TagsMade && a.Tags != nil && a.Tags.FromKind == musiccheck.FromAlbum
}

// StepOf is a finding's next step.
func StepOf(a state.Album) string {
	switch {
	case a.PressingID > 0:
		return StepPressing
	case a.Result == "fail" && a.Writable:
		return StepReplace
	case a.Result == "fail" && a.LookOnly:
		return StepSource
	case otherAlbum(a) && a.Writable:
		// recordings from another album: retagging can't fix that
		return StepReplace
	case otherAlbum(a) && a.LookOnly:
		return StepSource
	case otherAlbum(a):
		return StepRescan
	case (tagNoteOnly(a) || a.TagsMade) && a.Tags.Issues() > a.Tags.Old:
		// a tag to fix in the files; HolyArrs' own old ids want a refresh
		return StepRetag
	}
	return StepRescan
}
