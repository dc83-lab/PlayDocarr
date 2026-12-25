package server

import (
	"context"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The rescan after a fix, a later replace or an undo, for the fix worker
// (fixqueue.Config.Rescan): the *arr that manages the file — found in the
// index of the latest library read — is asked to rescan the item when its
// "rescan after a fix or undo" switch is on, and read again. The only change
// this makes in the *arr is the RescanMovie or RescanSeries command; a
// mismatch is reported, never acted on.

// RescanAfter asks for one rescan and answers what the *arr manages now. It
// answers nil — nothing to record — when no Radarr or Sonarr is connected,
// none manages the file, or the managing instance's switch is off; nothing
// is sent then.
// rescanFirstReadWait is how long the first rescan after a start waits for
// the *arr lists: it runs off the fix's path, so it may wait longer than a report.
const rescanFirstReadWait = 2 * time.Minute

func (s *Server) RescanAfter(ctx context.Context, ask fixqueue.RescanAsk) *fixqueue.ArrRescan {
	conns, err := s.Connections()
	if err != nil {
		s.logf("connections: %v", err)
	}
	if len(conns.Arr) == 0 || ask.Path == "" {
		return nil
	}
	ix := s.ArrIndex()
	if ix == nil { // no library read since the start: read the *arrs now, waiting longer than a report does
		s.readArrWaiting(ctx, rescanFirstReadWait)
		ix = s.ArrIndex()
	}
	if ix == nil {
		s.logf("rescan: the *arr lists are not read yet, so no rescan was asked for %s", ask.Path)
		return nil
	}
	find := func() (arr.Entry, bool) {
		e, ok := ix.Lookup(ask.Path)
		if !ok && ask.FormerCopy != "" { // an undo: the *arr may know the item by the copy it took
			e, ok = ix.Lookup(ask.FormerCopy)
		}
		return e, ok
	}
	e, ok := find()
	if !ok { // the one that manages it may be the one with no list yet: "no *arr manages it" needs every list
		if unread := s.unreadArr(conns.Arr); len(unread) > 0 {
			s.readArrPicked(ctx, rescanFirstReadWait, unread)
			ix = s.ArrIndex()
			e, ok = find()
		}
	}
	if !ok {
		return nil
	}
	var conn *ArrConnection
	for i := range conns.Arr {
		if conns.Arr[i].ID == e.Instance {
			conn = &conns.Arr[i]
		}
	}
	if conn == nil || !conn.RescanAfterFix || conn.Kind != e.Kind {
		return nil
	}
	pm, err := s.arrPathMap(*conn)
	if err != nil {
		s.RecordConnectionCheck(conn.ID, err, CodeBadPathMap)
		return &fixqueue.ArrRescan{Event: ask.Event, At: s.now(), Connection: conn.ID, Kind: conn.Kind, Name: conn.Name,
			ItemID: e.ItemID, State: arr.RescanFailed, Code: CodeBadPathMap, Expected: ask.Path,
			Note: rescanNote(*conn, arr.RescanResult{State: arr.RescanFailed, Code: CodeBadPathMap}, ask)}
	}
	in := arr.Instance{ID: conn.ID, Kind: conn.Kind, Name: conn.Name, Client: arr.New(conn.URL, conn.APIKey, s.arrHTTP), PathMap: pm}
	res := arr.RescanAndCheck(ctx, in, e, ask.Path, ask.Copy, arrFileFacts(ask.File), s.arrRescanWait)
	switch {
	case res.State != arr.RescanFailed:
		s.RecordConnectionCheck(conn.ID, nil, "")
	case res.Code != arr.FailTimeout && res.Code != arr.FailCommand:
		s.RecordConnectionCheck(conn.ID, res.Err, res.Code)
	}
	if res.Err != nil {
		s.logf("%s %q: rescan after %s of fix %s: %v", arr.Name(conn.Kind), conn.Name, ask.Event, ask.FixID, res.Err)
	}
	out := &fixqueue.ArrRescan{Event: ask.Event, At: s.now(), Connection: conn.ID, Kind: conn.Kind, Name: conn.Name,
		ItemID: e.ItemID, State: res.State, Code: res.Code, Expected: ask.Path, Managed: res.Managed,
		StreamData: res.StreamData, Note: rescanNote(*conn, res, ask)}
	for _, d := range res.Differences {
		out.Differences = append(out.Differences, fixqueue.ArrDifference(d))
	}
	return out
}

// arrFileFacts is the file a replace or its undo put in place as the *arr
// check compares it; nil when no other file was put there.
func arrFileFacts(f *fix.MediaFacts) *arr.FileFacts {
	if f == nil {
		return nil
	}
	out := &arr.FileFacts{Size: f.Size, VideoCodec: f.VideoCodec, Range: f.Range, HDR10PlusRead: f.HDR10PlusRead}
	for _, a := range f.Audio {
		out.Audio = append(out.Audio, arr.AudioTrack(a))
	}
	return out
}

// arrDiffNames names what the *arr and the file say differently
// (arr.Difference.What), for a sentence.
var arrDiffNames = map[string]string{
	arr.DiffSize: "size", arr.DiffVideoCodec: "video codec", arr.DiffDynamicRange: "dynamic range",
	arr.DiffAudioCodec: "audio codec", arr.DiffAudioChannels: "audio channels",
}

// rescanNote says in plain words what the rescan found.
func rescanNote(c ArrConnection, res arr.RescanResult, ask fixqueue.RescanAsk) string {
	who := arr.Name(c.Kind)
	if n := strings.TrimSpace(c.Name); n != "" && !strings.EqualFold(n, who) {
		who += " (" + n + ")"
	}
	item := "film"
	if c.Kind == arr.KindSonarr {
		item = "episode"
	}
	const untouched = " Nothing was changed in " // + the *arr's name
	switch res.State {
	case arr.RescanOK:
		if ask.Copy != "" {
			return who + " rescanned the " + item + " and still manages the original"
		}
		note := who + " rescanned the " + item + " and manages the file in its place"
		switch res.StreamData {
		case arr.StreamDataOK:
			note += "; its stream data matches the file"
		case arr.StreamDataNotTold:
			note += "; there was no stream data of the " + item + " to compare"
		}
		return note
	case arr.RescanMismatch:
		var what string
		switch res.Code {
		case arr.MismatchNotReread, arr.MismatchStaleMedia:
			// What a person can do there. An *arr reads a file again only when
			// its size changed, so a right size with old streams points at
			// its file analysis being off.
			page := "film"
			if c.Kind == arr.KindSonarr {
				page = "series"
			}
			do := "use Refresh & Scan on the " + page + " there"
			what = who + " manages the right file but did not read it again"
			if res.Code == arr.MismatchStaleMedia {
				what = who + " manages the right file but describes another one"
				do = "it reads a file again only when its size changed, so Refresh & Scan may not clear this; " +
					"it shows the old file's streams until it reads the file again"
			}
			var ds []string
			for _, d := range res.Differences {
				ds = append(ds, arrDiffNames[d.What]+" "+d.Arr+" there, "+d.File+" in the file")
			}
			if res.Code != arr.MismatchStaleMedia {
				do += ", or it keeps showing the old file's streams"
			}
			return what + ": " + strings.Join(ds, "; ") + "." + untouched + arr.Name(c.Kind) + "; " + do
		case arr.MismatchTookCopy:
			what = who + " took the copy as the " + item + "'s file instead of the original"
		case arr.MismatchLostFile:
			what = who + " no longer has a file for this " + item + "; it may search for a new download"
		default:
			what = who + " now manages another file for this " + item
		}
		return what + "." + untouched + arr.Name(c.Kind) + "; check the " + item + " there"
	}
	switch res.Code {
	case arr.FailTimeout:
		return who + " did not finish its rescan in time; the fix is unaffected"
	case arr.FailCommand:
		return who + " could not run its rescan; the fix is unaffected"
	}
	return who + " could not be asked to rescan: " + res.Code + "; the fix is unaffected"
}
