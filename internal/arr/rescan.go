package arr

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// The rescan after a fix, a later replace or an undo: the *arr is asked to
// look at the item's files again, the command is waited for (bounded), and
// the item is read once more to see which file the *arr manages now and, when
// the file under that name is another one than before, whether what the *arr
// says about it describes the new file (mediainfo.go). Nothing is acted on: a
// file the *arr lost, a copy it took for its own, or old stream data is only
// reported.

// What a rescan found (RescanResult.State).
const (
	RescanOK       = "ok"       // the *arr manages the expected file
	RescanMismatch = "mismatch" // it manages another file, or none, or describes the old one
	RescanFailed   = "failed"   // it could not be asked, or did not finish
)

// Failure codes of a rescan, beyond the Fail codes of a read.
const (
	// FailTimeout: the rescan command had not finished when the wait ended.
	FailTimeout = "timeout"
	// FailCommand: the *arr ran the command and answered failed, aborted or
	// cancelled, or answered a command it cannot be asked about.
	FailCommand = "command_failed"
)

// Mismatch codes: how the file the *arr manages, or what it says about it,
// differs from the expected.
const (
	// MismatchNotReread: the *arr manages the expected file but still has
	// another size for it, so it did not read the file again.
	MismatchNotReread = "not_reread"
	// MismatchStaleMedia: the *arr manages the expected file and its size
	// does not differ, but its stream data describes another file.
	MismatchStaleMedia = "stale_media_info"
	// MismatchTookCopy: the *arr now names the service's copy as its file.
	MismatchTookCopy = "took_copy"
	// MismatchLostFile: the *arr has no file for the item any more.
	MismatchLostFile = "lost_file"
	// MismatchOtherFile: the *arr names a file that is neither the expected
	// one nor the copy.
	MismatchOtherFile = "other_file"
)

// RescanWait bounds the wait for a rescan command.
type RescanWait struct {
	Max   time.Duration // how long the command may take; 0 = DefaultRescanWait
	Every time.Duration // how often its state is read; 0 = DefaultRescanPoll
}

// Defaults of RescanWait.
const (
	DefaultRescanWait = 2 * time.Minute
	DefaultRescanPoll = 2 * time.Second
)

// RescanResult is what one rescan found.
type RescanResult struct {
	State string // RescanOK, RescanMismatch or RescanFailed
	// Code is a Fail code, FailTimeout or FailCommand when failed; a
	// Mismatch code when mismatched; "" when ok.
	Code string
	// Managed is the file the *arr manages after the rescan, as a local
	// path: the expected file, the copy, another file, or "" for none (and
	// when the rescan failed).
	Managed string
	// StreamData is what the stream data check said (StreamData*); "" when
	// there was none: the file was not said to have changed, or the *arr does
	// not manage it. Differences names what differs, the size included.
	StreamData  string
	Differences []Difference
	// CommandID is the *arr's id of the rescan command (0 when not sent).
	CommandID int
	Err       error
}

// RescanAndCheck asks the *arr of in to rescan the item of e, waits for the
// command, and reads the item again: which file does it manage now? expected
// is the local path the *arr should still name (the original's place);
// copyPath is the service's copy beside it ("" when none is in view). changed
// is the file at expected when a replace or its undo put another one there:
// the *arr's size and media info are then compared with it; nil = that file is
// the one the *arr knew, and nothing is compared. It sends one command and
// never retries it.
func RescanAndCheck(ctx context.Context, in Instance, e Entry, expected, copyPath string, changed *FileFacts, wait RescanWait) RescanResult {
	if wait.Max <= 0 {
		wait.Max = DefaultRescanWait
	}
	if wait.Every <= 0 {
		wait.Every = DefaultRescanPoll
	}
	res := RescanResult{}
	failed := func(code string, err error) RescanResult {
		return RescanResult{State: RescanFailed, Code: code, CommandID: res.CommandID, Err: err}
	}
	cmd, err := in.Client.Rescan(ctx, e.Kind, e.ItemID)
	if err != nil {
		return failed(Failure(err), err)
	}
	res.CommandID = cmd.ID
	if !cmd.Done() && cmd.ID == 0 {
		return failed(FailCommand, errors.New("arr: the rescan command came back without an id"))
	}
	deadline := time.NewTimer(wait.Max)
	defer deadline.Stop()
	for !cmd.Done() {
		tick := time.NewTimer(wait.Every)
		select {
		case <-ctx.Done():
			tick.Stop()
			return failed(FailTimeout, ctx.Err())
		case <-deadline.C:
			tick.Stop()
			return failed(FailTimeout, errors.New("arr: the rescan command "+strconv.Itoa(res.CommandID)+" is still "+cmd.Status))
		case <-tick.C:
		}
		if cmd, err = in.Client.CommandStatus(ctx, res.CommandID); err != nil {
			return failed(Failure(err), err)
		}
	}
	if cmd.Status != "completed" {
		return failed(FailCommand, errors.New("arr: the rescan command ended "+cmd.Status))
	}
	files, err := in.Client.ItemFiles(ctx, e.Kind, e.ItemID)
	if err != nil {
		return failed(Failure(err), err)
	}
	var at ItemFile
	res.State, res.Code, res.Managed, at = judge(in, e, files, expected, copyPath)
	if res.State == RescanOK && changed != nil {
		res.StreamData, res.Code, res.Differences = compareMedia(at, *changed)
		if res.Code != "" {
			res.State = RescanMismatch
		}
	}
	return res
}

// judge compares the files the *arr names for the item with the expected one;
// at is the *arr's file there when it is ok.
func judge(in Instance, e Entry, files []ItemFile, expected, copyPath string) (state, code, managed string, at ItemFile) {
	want, cp := localKey(expected), localKey(copyPath)
	var byID, atCopy string
	for _, f := range files {
		local := localKey(in.PathMap.Map(f.Path))
		switch {
		case local == want:
			return RescanOK, "", want, f
		case cp != "" && local == cp:
			atCopy = local
		case f.ID == e.FileID:
			byID = local
		}
	}
	switch {
	case atCopy != "":
		return RescanMismatch, MismatchTookCopy, atCopy, at
	case byID != "":
		return RescanMismatch, MismatchOtherFile, byID, at
	case e.Kind == KindRadarr && len(files) > 0:
		// A film has one file: whichever it names now is another one.
		return RescanMismatch, MismatchOtherFile, localKey(in.PathMap.Map(files[0].Path)), at
	}
	return RescanMismatch, MismatchLostFile, "", at
}

// ItemFile is one file an *arr manages for an item, under its own path, with
// what the *arr stored about it (Size 0 and Media nil: not told).
type ItemFile struct {
	ID    int
	Path  string
	Size  int64
	Media *MediaInfo
}

// ItemFiles reads the files the *arr manages for one item now: the film's
// file (Radarr GET /api/v3/movie/{id}; none when it has no file) or the
// series' episode files (Sonarr).
func (c *Client) ItemFiles(ctx context.Context, kind string, itemID int) ([]ItemFile, error) {
	switch kind {
	case KindRadarr:
		var m Movie
		if err := c.get(ctx, "/api/v3/movie/"+strconv.Itoa(itemID), &m); err != nil {
			return nil, err
		}
		f := m.MovieFile
		if f == nil || f.ID == 0 {
			return nil, nil
		}
		p := f.Path
		if p == "" {
			p = joinArr(m.Path, f.RelativePath)
		}
		return []ItemFile{{ID: f.ID, Path: p, Size: f.Size, Media: f.MediaInfo}}, nil
	case KindSonarr:
		files, err := c.EpisodeFiles(ctx, itemID)
		if err != nil {
			return nil, err
		}
		var series *Series // read only when a file names no full path
		out := make([]ItemFile, 0, len(files))
		for _, f := range files {
			p := f.Path
			if p == "" {
				if series == nil {
					series = &Series{}
					if err := c.get(ctx, "/api/v3/series/"+strconv.Itoa(itemID), series); err != nil {
						return nil, err
					}
				}
				p = joinArr(series.Path, f.RelativePath)
			}
			out = append(out, ItemFile{ID: f.ID, Path: p, Size: f.Size, Media: f.MediaInfo})
		}
		return out, nil
	}
	return nil, &KindError{Want: kind}
}
