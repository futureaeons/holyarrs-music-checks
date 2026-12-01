package audit

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

// maxLine caps one stdin line; an adopt event's left_alone list is the
// biggest thing seen and is far below it.
const maxLine = 16 << 20

// Intake reads event lines from r (the plugin's stdin) until EOF or a read
// error, and journals each one it acts on with state.AddEvent before
// anything else happens to it. Run it on its own goroutine: HolyArrs drops
// live lines when a plugin reads slowly, so reading never waits on a check.
//
// HolyArrs moves its cursor when a line is written to the pipe, so a line
// is only safe once AddEvent has returned; lines lost in the pipe on a kill
// are left to the sweep (FilesKey shows what changed).
func (a *Auditor) Intake(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br)
		if len(line) > 0 {
			a.take(line)
		}
		if errors.Is(err, io.EOF) {
			a.log.Info("events: stdin closed")
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// readLine reads one line, dropping the rest of one longer than maxLine.
func readLine(br *bufio.Reader) ([]byte, error) {
	var out []byte
	tooLong := false
	for {
		frag, err := br.ReadSlice('\n')
		if !tooLong && len(out)+len(frag) <= maxLine {
			out = append(out, frag...)
		} else {
			tooLong, out = true, nil // keep reading to its end, then skip it
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}

// take handles one line. Nothing in a line is logged but its event name and
// id: the text can hold names from the owner's library.
func (a *Auditor) take(b []byte) {
	if a.cfg.Record != nil && len(bytes.TrimSpace(b)) > 0 {
		a.cfg.Record(b)
	}
	l, err := holyarrs.ParseLine(b)
	switch {
	case errors.Is(err, holyarrs.ErrBlankLine):
		return
	case err != nil:
		a.log.Warn("events: skipped a line that is not an event", "bytes", len(b))
		return
	}
	if l.Event == holyarrs.EventMissed {
		after, err := l.MissedAfter()
		if err != nil {
			a.log.Warn("events: unreadable missed line")
			return
		}
		a.log.Warn("events: HolyArrs missed events while the plugin was stopped; the sweep will find what changed", "after", after)
		if err := a.st.MarkMissed(after); err != nil {
			a.log.Error("state: could not save", "err", err)
		}
		return
	}
	j, ok := a.jobFor(l)
	if !ok {
		return
	}
	now := a.cfg.Now()
	added, err := a.st.AddEvent(l.ID, j, now.Add(a.cfg.Settle))
	if err != nil {
		// Not journalled: HolyArrs will not send it again; the sweep is the
		// backstop.
		a.log.Error("state: could not save an event", "id", l.ID, "err", err)
		return
	}
	if added {
		a.log.Debug("events: queued", "id", l.ID, "event", l.Event, "reason", j.Reason)
		a.Wake()
	}
}

// jobFor turns a Library event into a check job. ok false for events about
// films or shows, test events and events the auditor does not handle.
func (a *Auditor) jobFor(l holyarrs.EventLine) (state.Job, bool) {
	switch l.Event {
	case holyarrs.EventImport, holyarrs.EventUpgraded, holyarrs.EventAdopted:
	default:
		return state.Job{}, false
	}
	p, err := l.Decode()
	if err != nil {
		a.log.Warn("events: unreadable payload", "id", l.ID, "event", l.Event)
		return state.Job{}, false
	}
	if p.Test || p.Artist == nil || p.Artist.ID <= 0 {
		return state.Job{}, false // a film, a show, or "Send a test event"
	}
	j := state.Job{ArtistID: p.Artist.ID, Artist: p.Artist.Name, Added: a.cfg.Now()}
	if name, year, ok := p.AlbumHint(); ok {
		j.Hint, j.Year = name, year
	}
	switch l.Event {
	case holyarrs.EventAdopted:
		j.Reason = state.ReasonAdopted
		j.Hint, j.Year = "", 0 // artist-level: every album with changed files
	case holyarrs.EventUpgraded:
		j.Reason = state.ReasonUpgrade
		j.FileIDs = p.NewFileIDs()
		j.SlotIDs = p.SlotIDs()
	default:
		j.SlotIDs = p.SlotIDs()
		for _, n := range p.SkippedNames() {
			if musiccheck.IsAudio(n) {
				j.LeftOut++
			}
		}
		byHand, _ := p.Data["by_hand"].(bool)
		switch {
		case p.Upgraded():
			j.Reason = state.ReasonUpgrade
		case p.Partly():
			j.Reason = state.ReasonPartly
		case byHand:
			j.Reason = state.ReasonByHand
		default:
			j.Reason = state.ReasonImport
		}
	}
	if j.Reason != state.ReasonAdopted && len(j.SlotIDs) == 0 && len(j.FileIDs) == 0 {
		a.log.Warn("events: import event without slot or file ids; left to the sweep", "id", l.ID)
		return state.Job{}, false
	}
	return j, true
}
