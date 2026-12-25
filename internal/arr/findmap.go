package arr

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// How the folders of an instance were matched to this machine's.
const (
	PathsGiven   = "given"   // the owner's own path map is used
	PathsSame    = "same"    // both see the files at the same paths
	PathsFound   = "found"   // the service worked the map out and checked it on files
	PathsUnknown = "unknown" // some folder could not be matched: its files are treated as not managed
)

// Why a folder could not be matched.
const (
	FolderNotHere  = "not_here"  // none of its files is in a library folder
	FolderFewFiles = "few_files" // too few files to be sure
	FolderUnclear  = "unclear"   // more than one place fits
)

const (
	pathMatches  = 3  // files that must be where the map says, with the size the *arr gives
	pathSample   = 12 // files looked at per folder
	pathSubdirs  = 64 // a library root with more folders than this holds films, not libraries
	pathTailsMax = 4  // trailing parts of the *arr's folder tried below a library root
)

// FolderMatch is one folder of an instance (a Radarr or Sonarr root folder)
// and where it is here.
type FolderMatch struct {
	Folder  string `json:"folder"`          // as the *arr names it
	Local   string `json:"local,omitempty"` // here; "" when it is not known
	Matched int    `json:"matched"`         // files found at Local with the right size
	Checked int    `json:"checked"`         // files looked for
	Why     string `json:"why,omitempty"`   // a Folder code when Local is ""
}

// Paths says how an instance's paths are read, for the page.
type Paths struct {
	State   string        `json:"state"`
	Folders []FolderMatch `json:"folders,omitempty"`
}

// managed is one file of an instance before its path is translated.
type managed struct {
	item, file string // the item's folder and the file, as the *arr names them
	entry      Entry
}

// cutLast splits a path at its last separator, for either system's paths.
func cutLast(p string) (dir, base string) {
	p = strings.TrimRight(p, `/\`)
	i := strings.LastIndexAny(p, `/\`)
	if i < 0 {
		return "", p
	}
	if i == 0 {
		return p[:1], p[1:]
	}
	return p[:i], p[i+1:]
}

// folderOf is the *arr's root folder of a file: the one that holds the item's folder.
func (m managed) folderOf() string {
	item := m.item
	if item == "" {
		item, _ = cutLast(m.file)
	}
	dir, _ := cutLast(item)
	return dir
}

// relTo is the file below dir with this machine's separators, "" when it is not below it.
func relTo(file, dir string) string {
	if dir == "" || !strings.HasPrefix(file, dir) {
		return ""
	}
	rest := file[len(dir):]
	last := dir[len(dir)-1]
	if last != '/' && last != '\\' && (rest == "" || rest[0] != '/' && rest[0] != '\\') {
		return ""
	}
	if strings.Contains(dir, `\`) {
		rest = strings.ReplaceAll(rest, `\`, "/")
	}
	rest = strings.TrimLeft(rest, "/")
	for _, part := range strings.Split(rest, "/") {
		if part == ".." {
			return ""
		}
	}
	return rest
}

// findPaths chooses the path map of an instance. A map the owner gave stays
// while it finds one of the sampled files, or while nothing better is known.
// Otherwise each folder of the *arr is looked for in the library roots, and a
// place counts only when at least pathMatches of its files are there with the
// very size the *arr gives, and no other place fits as well. It only reads
// names and sizes.
func findPaths(files []managed, given libpath.PathMap, roots []string) (libpath.PathMap, Paths) {
	hasGiven := len(given.Entries()) > 0
	keep := Paths{State: PathsSame}
	if hasGiven {
		keep.State = PathsGiven
	}
	if len(roots) == 0 || len(files) == 0 {
		return given, keep
	}
	byFolder := map[string][]managed{}
	for _, f := range files {
		if d := f.folderOf(); d != "" && f.entry.Size > 0 && relTo(f.file, d) != "" {
			byFolder[d] = append(byFolder[d], f)
		}
	}
	folders := make([]string, 0, len(byFolder))
	for d := range byFolder {
		folders = append(folders, d)
	}
	sort.Strings(folders)
	samples := map[string][]managed{}
	for _, d := range folders {
		samples[d] = spread(byFolder[d], pathSample)
	}
	if hasGiven {
		for _, d := range folders {
			for _, f := range samples[d] {
				if sameFile(given.Map(f.file), f.entry.Size) {
					return given, keep
				}
			}
		}
	}
	bases := localBases(roots)
	var entries []libpath.Mapping
	out := Paths{State: PathsSame}
	unknown := false
	for _, d := range folders {
		m := matchFolder(d, samples[d], roots, bases)
		out.Folders = append(out.Folders, m)
		if m.Local == "" {
			unknown = true
			continue
		}
		// A folder at the same path is an entry too: another one may be above it.
		entries = append(entries, libpath.Mapping{Server: d, Local: m.Local})
		if m.Local != d {
			out.State = PathsFound
		}
	}
	if hasGiven && len(entries) == 0 {
		return given, Paths{State: PathsUnknown, Folders: out.Folders} // it finds nothing, and nothing else does
	}
	if unknown {
		out.State = PathsUnknown
	}
	return libpath.NewPathMap(entries), out
}

// spread takes at most n of the files, evenly over the list.
func spread(list []managed, n int) []managed {
	if len(list) <= n {
		return list
	}
	out := make([]managed, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, list[i*len(list)/n])
	}
	return out
}

func sameFile(p string, size int64) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Size() == size
}

// localBases are the library roots and the folders right below them.
func localBases(roots []string) []string {
	out := append([]string(nil), roots...)
	for _, r := range roots {
		list, err := os.ReadDir(r)
		if err != nil {
			continue
		}
		var subs []string
		for _, e := range list {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				subs = append(subs, filepath.Join(r, e.Name()))
			}
		}
		if len(subs) <= pathSubdirs {
			out = append(out, subs...)
		}
	}
	return out
}

func matchFolder(folder string, sample []managed, roots, bases []string) FolderMatch {
	m := FolderMatch{Folder: folder, Checked: len(sample)}
	count := func(local string) (n int) {
		for _, f := range sample {
			if sameFile(filepath.Join(local, filepath.FromSlash(relTo(f.file, folder))), f.entry.Size) {
				n++
			}
		}
		return n
	}
	// The same path on both sides is no guess: one file is enough.
	if n := count(folder); filepath.IsAbs(folder) && n > 0 {
		m.Local, m.Matched = folder, n
		return m
	}
	cands := append([]string(nil), bases...)
	for _, r := range roots {
		tail, dir := "", folder
		for i := 0; i < pathTailsMax; i++ {
			d, b := cutLast(dir)
			if b == "" || b == ".." {
				break
			}
			tail, dir = filepath.Join(b, tail), d
			cands = append(cands, filepath.Join(r, tail))
		}
	}
	seen, fit, best := map[string]bool{}, 0, 0
	for _, c := range cands {
		real := libpath.Canonical(c)
		if seen[real] {
			continue
		}
		seen[real] = true
		n := count(c)
		best = max(best, n)
		if n >= pathMatches && n*2 >= len(sample) {
			fit++
			m.Local, m.Matched = filepath.Clean(c), n
		}
	}
	switch {
	case fit == 1:
		return m
	case fit > 1:
		m.Local, m.Matched, m.Why = "", 0, FolderUnclear
	case best > 0:
		m.Matched, m.Why = best, FolderFewFiles
	default:
		m.Why = FolderNotHere
	}
	return m
}
