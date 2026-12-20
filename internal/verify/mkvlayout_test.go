package verify

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// ebmlID writes an element ID as stored (its length marker is part of it).
func ebmlID(id uint32) []byte {
	switch {
	case id > 0xFFFFFF:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id > 0xFFFF:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id > 0xFF:
		return []byte{byte(id >> 8), byte(id)}
	}
	return []byte{byte(id)}
}

// el is one element with a known size, written as an 8-byte size (what
// mkvmerge writes for elements it may rewrite) or, for small bodies, one byte.
func el(id uint32, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	out := ebmlID(id)
	if len(b) < 0x7F {
		out = append(out, 0x80|byte(len(b)))
	} else {
		n := uint64(len(b))
		out = append(out, 0x01, byte(n>>48), byte(n>>40), byte(n>>32), byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return append(out, b...)
}

// unknownSize is one element whose size is the reserved "unknown" value.
func unknownSize(id uint32, body ...[]byte) []byte {
	return append(append(ebmlID(id), 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF), bytes.Join(body, nil)...)
}

func ebmlHead(doc string) []byte {
	return el(ebmlHeaderID, el(0x4286, []byte{1}), el(ebmlDocTypeID, []byte(doc)), el(0x4287, []byte{4}))
}

var (
	seekHead = el(0x114D9B74, el(0x4DBB, el(0x53AB, ebmlID(mkvTracksID)), el(0x53AC, []byte{0x40})))
	void     = el(0xEC, make([]byte, 200))
	info     = el(0x1549A966, el(0x2AD7B1, []byte{0x0F, 0x42, 0x40}))
	tracks   = el(mkvTracksID, el(0xAE, el(0xD7, []byte{1}), el(0x83, []byte{1})))
	cluster  = el(mkvClusterID, el(0xE7, []byte{0}), el(0xA3, []byte{0x81, 0, 0, 0x80, 1, 2, 3}))
	// attachment is a large body before Tracks: the scan seeks past it.
	attachments = el(0x1941A469, el(0x61A7, el(0x465C, make([]byte, 1<<20))))
)

func mkvFile(doc string, segment ...[]byte) []byte {
	return append(ebmlHead(doc), el(mkvSegmentID, segment...)...)
}

func TestMatroskaTracksFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		file []byte
		ok   bool
		want string // in the failure
	}{
		"tracks first":            {mkvFile("matroska", seekHead, void, info, tracks, cluster, cluster), true, ""},
		"webm":                    {mkvFile("webm", info, tracks, cluster), true, ""},
		"attachments before":      {mkvFile("matroska", seekHead, info, attachments, tracks, cluster), true, ""},
		"tracks with no cluster":  {mkvFile("matroska", info, tracks), true, ""},
		"cluster before tracks":   {mkvFile("matroska", seekHead, info, cluster, tracks, cluster), false, "Cluster at byte"},
		"no tracks, no cluster":   {mkvFile("matroska", seekHead, info), false, "ends before"},
		"another doctype":         {mkvFile("mp4ish", info, tracks, cluster), false, `DocType "mp4ish"`},
		"no doctype":              {append(el(ebmlHeaderID, el(0x4286, []byte{1})), el(mkvSegmentID, info, tracks)...), false, "no DocType"},
		"not ebml":                {[]byte("\x00\x00\x00\x20ftypisom and more bytes"), false, "invalid EBML number"},
		"text":                    {[]byte("converted film"), false, "not a Matroska file"},
		"empty":                   {nil, false, "ends before"},
		"no segment":              {append(ebmlHead("matroska"), info...), false, "no Segment"},
		"unknown-size segment":    {append(ebmlHead("matroska"), unknownSize(mkvSegmentID, info, tracks, unknownSize(mkvClusterID))...), true, ""},
		"unknown-size cluster":    {append(ebmlHead("matroska"), unknownSize(mkvSegmentID, info, unknownSize(mkvClusterID, tracks))...), false, "Cluster at byte"},
		"unknown-size other":      {append(ebmlHead("matroska"), unknownSize(mkvSegmentID, unknownSize(0x1549A966, tracks))...), false, "unknown size"},
		"child past its segment":  {append(ebmlHead("matroska"), append(el(mkvSegmentID, info[:len(info)-1]), tracks...)...), false, "past its Segment"},
		"segment past the file":   {mkvFile("matroska", info, tracks, cluster)[:len(ebmlHead("matroska"))+20], false, "ends before"},
		"huge ebml header claims": {append(ebmlID(ebmlHeaderID), 0x01, 0, 0, 0, 0, 0, 0x10, 0x01), false, "EBML header of"},
	} {
		t.Run(name, func(t *testing.T) {
			at, err := MatroskaTracksFirst(bytes.NewReader(tc.file))
			if tc.ok {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				if !bytes.HasPrefix(tc.file[at:], ebmlID(mkvTracksID)) {
					t.Fatalf("offset %d is not the Tracks element", at)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// Every cut of a good file before the Tracks header is complete fails
// cleanly (no panic, no pass); every cut after it still passes, since only
// the order is read.
func TestMatroskaTracksFirstTruncated(t *testing.T) {
	file := mkvFile("matroska", seekHead, void, info, tracks, cluster)
	at, err := MatroskaTracksFirst(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	headerEnd := int(at) + len(ebmlID(mkvTracksID)) + 1
	for n := range len(file) {
		_, err := MatroskaTracksFirst(bytes.NewReader(file[:n]))
		if n < headerEnd && err == nil {
			t.Fatalf("a file cut at %d bytes passed", n)
		}
	}
}

func TestMatroskaLayoutCheck(t *testing.T) {
	var r Report
	MatroskaLayout(&r, bytes.NewReader(mkvFile("matroska", info, tracks, cluster)))
	if !r.OK() || r.Checks[0].Name != CheckMatroskaLayout {
		t.Fatalf("good layout: %+v", r)
	}
	r = Report{}
	MatroskaLayout(&r, bytes.NewReader(mkvFile("matroska", info, cluster, tracks)))
	if r.OK() || len(r.Failed()) != 1 || r.Failed()[0].Name != CheckMatroskaLayout {
		t.Fatalf("cluster first: %+v", r)
	}
}

// A Matroska file ffmpeg writes has its Tracks before its first Cluster.
// Skips when ffmpeg is not on PATH (or not where PLAYDOCARR_FFMPEG points).
func TestRealMatroskaLayout(t *testing.T) {
	s := tools.Locate(os.Getenv)
	if s.FFmpegPath == "" {
		t.Skip("ffmpeg is needed for the real-file test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out := filepath.Join(t.TempDir(), "sample.mkv")
	cmd := exec.CommandContext(ctx, s.FFmpegPath, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "ffv1", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, b)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r Report
	MatroskaLayout(&r, f)
	if !r.OK() {
		t.Fatalf("ffmpeg's Matroska failed: %+v", r.Failed())
	}
}
