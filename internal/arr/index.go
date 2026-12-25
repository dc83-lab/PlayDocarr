package arr

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// Instance is one connected *arr as the index reads it.
type Instance struct {
	ID      string // the connection's stable id
	Kind    string // KindRadarr or KindSonarr
	Name    string // the name the owner gave it
	Client  *Client
	PathMap libpath.PathMap // the *arr's paths → this machine's
	// Roots are the library folders here. With them, ReadInstance works the
	// path map out itself where none is given or the given one finds no file.
	Roots []string
}

// Entry is what an *arr says about one library file it manages.
type Entry struct {
	Instance string `json:"instance"` // the connection's id
	Kind     string `json:"kind"`
	// ItemID is the film's id (Radarr) or the series' id (Sonarr).
	ItemID int `json:"item_id"`
	// FileID is the movie file's or the episode file's id.
	FileID int `json:"file_id"`
	// ArrPath is the file's path as the *arr names it, before the path map.
	ArrPath string `json:"arr_path"`
	Size    int64  `json:"size"`
}

// ReadFailure is an instance the index could not read; the index holds the
// others.
type ReadFailure struct {
	Instance, Kind, Name string
	Code                 string // a Fail code
	Err                  error
}

// Message is the one line a report shows: "Radarr could not be read:
// unreachable", naming the instance when the owner gave it its own name.
func (f ReadFailure) Message() string {
	who := Name(f.Kind)
	if n := strings.TrimSpace(f.Name); n != "" && !strings.EqualFold(n, who) {
		who += " (" + n + ")"
	}
	return who + " could not be read: " + f.Code
}

// Index maps a local library path to the *arr item that manages the file. A
// file no *arr manages is simply absent. The zero or nil Index knows nothing.
type Index struct {
	Built     time.Time
	entries   map[string]Entry
	instances map[string]Instance
}

// localKey is how a local path is looked up: cleaned and with its symlinks
// followed (libpath.Canonical), the form libpath.Resolve gives the fix
// records, so a library root reached through a symlink still matches.
func localKey(p string) string { return libpath.Canonical(p) }

// seriesReaders bounds the episode-file reads of one Sonarr that run at
// once: one call per series, a few at a time.
const seriesReaders = 4

// Part is the managed files of one instance, read by ReadInstance: the
// index's share of that instance.
type Part struct {
	Instance Instance
	Entries  map[string]Entry // by local key
	Read     time.Time        // when it was read
	Paths    Paths            // how the paths were matched; Instance.PathMap is the map in force
}

// Build reads every instance's managed files: Radarr's films with a file,
// Sonarr's episode files series by series. Each *arr path goes through the
// instance's path map. An instance that fails is left out and named in the
// failures; Build never fails as a whole. It only reads.
func Build(ctx context.Context, insts []Instance, now time.Time) (*Index, []ReadFailure) {
	var parts []Part
	var fails []ReadFailure
	for _, in := range insts {
		p, err := ReadInstance(ctx, in, now)
		if err != nil {
			fails = append(fails, ReadFailure{Instance: in.ID, Kind: in.Kind, Name: in.Name, Code: Failure(err), Err: err})
			continue
		}
		parts = append(parts, p)
	}
	return Assemble(now, parts), fails
}

// Assemble makes an index of instances read one by one. When two instances
// claim one file, the first part listed keeps it.
func Assemble(built time.Time, parts []Part) *Index {
	ix := &Index{Built: built, entries: map[string]Entry{}, instances: map[string]Instance{}}
	for _, p := range parts {
		ix.instances[p.Instance.ID] = p.Instance
		for local, e := range p.Entries {
			if _, dup := ix.entries[local]; !dup {
				ix.entries[local] = e
			}
		}
	}
	return ix
}

// ReadInstance reads one instance's managed files. A Sonarr's series are
// read a few at a time (seriesReaders); the first failure ends the read. It
// only reads.
func ReadInstance(ctx context.Context, in Instance, now time.Time) (Part, error) {
	files, err := readInstance(ctx, in)
	if err != nil {
		return Part{}, err
	}
	p := Part{Entries: map[string]Entry{}, Read: now}
	in.PathMap, p.Paths = findPaths(files, in.PathMap, in.Roots)
	p.Instance = in
	for _, f := range files {
		p.Entries[localKey(in.PathMap.Map(f.file))] = f.entry
	}
	return p, nil
}

func readInstance(ctx context.Context, in Instance) ([]managed, error) {
	var out []managed
	add := func(item, arrPath string, e Entry) {
		if arrPath == "" {
			return
		}
		e.Instance, e.Kind, e.ArrPath = in.ID, in.Kind, arrPath
		out = append(out, managed{item, arrPath, e})
	}
	switch in.Kind {
	case KindRadarr:
		movies, err := in.Client.Movies(ctx)
		if err != nil {
			return nil, err
		}
		for _, m := range movies {
			f := m.MovieFile
			if f == nil || f.ID == 0 {
				continue
			}
			p := f.Path
			if p == "" {
				p = joinArr(m.Path, f.RelativePath)
			}
			add(m.Path, p, Entry{ItemID: m.ID, FileID: f.ID, Size: f.Size})
		}
	case KindSonarr:
		series, err := in.Client.Series(ctx)
		if err != nil {
			return nil, err
		}
		files, err := episodeFilesOf(ctx, in.Client, series)
		if err != nil {
			return nil, err
		}
		for i, s := range series { // in the series' order: the result does not depend on timing
			for _, f := range files[i] {
				p := f.Path
				if p == "" {
					p = joinArr(s.Path, f.RelativePath)
				}
				add(s.Path, p, Entry{ItemID: s.ID, FileID: f.ID, Size: f.Size})
			}
		}
	default:
		return nil, &KindError{Want: in.Kind}
	}
	return out, nil
}

// episodeFilesOf reads the episode files of each series, seriesReaders at a
// time; files[i] are series[i]'s. The first failure cancels the rest.
func episodeFilesOf(ctx context.Context, c *Client, series []Series) ([][]EpisodeFile, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	files := make([][]EpisodeFile, len(series))
	next := make(chan int)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for w := 0; w < seriesReaders && w < len(series); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				fs, err := c.EpisodeFiles(ctx, series[i].ID)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					cancel()
					continue
				}
				files[i] = fs
			}
		}()
	}
feed:
	for i := range series {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil && len(series) > 0 {
		return nil, err
	}
	return files, nil
}

// Len is the number of files the index knows.
func (ix *Index) Len() int {
	if ix == nil {
		return 0
	}
	return len(ix.entries)
}

// Lookup finds the *arr entry of a local library path.
func (ix *Index) Lookup(local string) (Entry, bool) {
	if ix == nil {
		return Entry{}, false
	}
	e, ok := ix.entries[localKey(local)]
	return e, ok
}

// Instance returns the instance an entry came from.
func (ix *Index) Instance(id string) (Instance, bool) {
	if ix == nil {
		return Instance{}, false
	}
	in, ok := ix.instances[id]
	return in, ok
}

// ImportDownloadIDs are the download ids of the imports that put a file at
// this local path, read from the managing item's history: the records whose
// event is downloadFolderImported and whose importedPath is this file. Newest
// first, each id once. The first is the import of the file there now; any
// other is an earlier file at the same path (an upgrade kept the name), since
// replaced. A file no *arr manages, or one with no import record (a manual
// import, pruned history), has none: nil and no error. A failure to read the
// history is an error, never an empty answer.
func (ix *Index) ImportDownloadIDs(ctx context.Context, local string) ([]string, error) {
	e, ok := ix.Lookup(local)
	if !ok {
		return nil, nil
	}
	in, ok := ix.Instance(e.Instance)
	if !ok {
		return nil, nil
	}
	q := HistoryQuery{MovieID: e.ItemID}
	if e.Kind == KindSonarr {
		q = HistoryQuery{SeriesID: e.ItemID}
	}
	recs, err := in.Client.History(ctx, q)
	if err != nil {
		return nil, err
	}
	want := localKey(local)
	var ids []string
	seen := map[string]bool{}
	for _, r := range recs { // newest first
		if !strings.EqualFold(r.EventType, EventImported) || r.DownloadID == "" {
			continue
		}
		imp := r.Data["importedPath"]
		if imp == "" || (imp != e.ArrPath && localKey(in.PathMap.Map(imp)) != want) {
			continue
		}
		// A torrent's download id is its info hash; the *arr writes it upper
		// case, qBittorrent lower case. Kept as written, compared without case.
		if k := strings.ToLower(r.DownloadID); !seen[k] {
			seen[k] = true
			ids = append(ids, r.DownloadID)
		}
	}
	return ids, nil
}
