package verify

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// CheckMatroskaLayout: a Matroska copy's Segment declares its Tracks before
// its first Cluster. Some players read the track list only from where it
// sits before the media data and fail to play a file whose first Cluster
// comes first (jellyfin-androidtv #5732), though every stream in it is
// right.
const CheckMatroskaLayout = "matroska_layout"

// EBML element IDs the layout scan reads (the Matroska specification's
// values, marker bits included).
const (
	ebmlHeaderID   = 0x1A45DFA3
	ebmlDocTypeID  = 0x4282
	mkvSegmentID   = 0x18538067
	mkvTracksID    = 0x1654AE6B
	mkvClusterID   = 0x1F43B675
	maxEBMLHeader  = 4096 // the EBML header holds a few short values
	maxSegmentKids = 4096 // top-level elements read before Tracks or a Cluster
)

// errLayoutTruncated: the file ends inside an element the scan reads, or
// before Tracks or a Cluster appears.
var errLayoutTruncated = errors.New("the file ends before its Tracks or first Cluster")

// MatroskaLayout reads the top of a Matroska copy and checks that its
// Segment's Tracks element comes before its first Cluster
// (MatroskaTracksFirst). An unreadable or truncated file fails the check:
// nothing is assumed about a layout that was not read.
func MatroskaLayout(r *Report, rs io.ReadSeeker) {
	tracks, err := MatroskaTracksFirst(rs)
	if err != nil {
		r.add(CheckMatroskaLayout, false, "%v", err)
		return
	}
	r.add(CheckMatroskaLayout, true, "Tracks at byte %d, before the first Cluster", tracks)
}

// MatroskaTracksFirst scans the EBML header and the top-level children of
// the first Segment of a Matroska (or WebM) file and returns the file offset
// of the Segment's Tracks element when it comes before the first Cluster.
// Only element headers are read; every other element's body is skipped by
// seeking, so the read is bounded whatever the file holds before Tracks
// (attachments included). A Cluster first, a DocType other than matroska or
// webm, a truncated file, an element that does not fit its Segment or the
// file, or an element of unknown size other than Tracks or a Cluster (its
// end cannot be found without reading its children) is an error that says
// which.
func MatroskaTracksFirst(rs io.ReadSeeker) (int64, error) {
	end, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	s := ebmlScanner{r: rs, end: end}

	id, size, unknown, err := s.header()
	if err != nil {
		return 0, err
	}
	if id != ebmlHeaderID {
		return 0, fmt.Errorf("not a Matroska file: it starts with element 0x%X, not the EBML header", id)
	}
	if unknown || size > maxEBMLHeader {
		return 0, fmt.Errorf("not a Matroska file: an EBML header of %s", sizeText(size, unknown))
	}
	if err := s.fits(size, end); err != nil {
		return 0, err
	}
	head := make([]byte, size)
	if _, err := io.ReadFull(rs, head); err != nil {
		return 0, s.readErr(err)
	}
	s.pos += int64(size)
	if err := docType(head); err != nil {
		return 0, err
	}

	id, size, unknown, err = s.header()
	if err != nil {
		return 0, err
	}
	if id != mkvSegmentID {
		return 0, fmt.Errorf("no Segment after the EBML header: element 0x%X", id)
	}
	segEnd := end
	if !unknown {
		if err := s.fits(size, end); err != nil {
			return 0, err
		}
		segEnd = s.pos + int64(size)
	}

	for range maxSegmentKids {
		if s.pos >= segEnd {
			return 0, errLayoutTruncated
		}
		at := s.pos
		id, size, unknown, err := s.header()
		if err != nil {
			return 0, err
		}
		switch id {
		case mkvTracksID:
			return at, nil
		case mkvClusterID:
			return 0, fmt.Errorf("a Cluster at byte %d comes before the Segment's Tracks", at)
		}
		if unknown {
			return 0, fmt.Errorf("element 0x%X at byte %d has an unknown size before the Segment's Tracks", id, at)
		}
		if err := s.fits(size, segEnd); err != nil {
			return 0, err
		}
		if _, err := rs.Seek(int64(size), io.SeekCurrent); err != nil {
			return 0, err
		}
		s.pos += int64(size)
	}
	return 0, fmt.Errorf("no Tracks or Cluster among the Segment's first %d elements", maxSegmentKids)
}

// docType finds the EBML header's DocType and accepts matroska or webm.
// A header without one is refused: the scan reads only what it knows.
func docType(head []byte) error {
	s := ebmlScanner{r: bytes.NewReader(head), end: int64(len(head))}
	for s.pos < s.end {
		id, size, unknown, err := s.header()
		if err != nil {
			return fmt.Errorf("unreadable EBML header: %w", err)
		}
		if unknown {
			return fmt.Errorf("unreadable EBML header: element 0x%X of unknown size", id)
		}
		if err := s.fits(size, s.end); err != nil {
			return fmt.Errorf("unreadable EBML header: %w", err)
		}
		body := head[s.pos : s.pos+int64(size)]
		s.pos += int64(size)
		if _, err := s.r.Seek(int64(size), io.SeekCurrent); err != nil {
			return err
		}
		if id == ebmlDocTypeID {
			dt := string(bytes.TrimRight(body, "\x00"))
			if dt != "matroska" && dt != "webm" {
				return fmt.Errorf("not a Matroska file: DocType %q", dt)
			}
			return nil
		}
	}
	return errors.New("not a Matroska file: the EBML header names no DocType")
}

// ebmlScanner reads element headers (an ID and a size, both EBML variable
// length integers) from r, keeping its own position; end is r's length.
type ebmlScanner struct {
	r   io.ReadSeeker
	pos int64
	end int64
}

// header reads one element header. unknown reports the reserved
// "unknown size" value (every value bit set), for which size means nothing.
func (s *ebmlScanner) header() (id uint32, size uint64, unknown bool, err error) {
	raw, n, err := s.vint(4)
	if err != nil {
		return 0, 0, false, err
	}
	id = uint32(raw) // an ID keeps its length marker
	raw, n, err = s.vint(8)
	if err != nil {
		return 0, 0, false, err
	}
	value := raw &^ (1 << (7 * n))
	if value == 1<<(7*n)-1 {
		return id, 0, true, nil
	}
	return id, value, false, nil
}

// vint reads one EBML variable length integer of at most max bytes and
// returns it with its length marker kept and its length in bytes.
func (s *ebmlScanner) vint(max int) (uint64, int, error) {
	var b [8]byte
	if _, err := io.ReadFull(s.r, b[:1]); err != nil {
		return 0, 0, s.readErr(err)
	}
	n := 1
	for mask := byte(0x80); n <= 8 && b[0]&mask == 0; mask >>= 1 {
		n++
	}
	if n > max {
		return 0, 0, fmt.Errorf("an invalid EBML number at byte %d", s.pos)
	}
	if n > 1 {
		if _, err := io.ReadFull(s.r, b[1:n]); err != nil {
			return 0, 0, s.readErr(err)
		}
	}
	var v uint64
	for _, c := range b[:n] {
		v = v<<8 | uint64(c)
	}
	s.pos += int64(n)
	return v, n, nil
}

// fits checks that an element body of size bytes from the current position
// ends within limit (its Segment or the file).
func (s *ebmlScanner) fits(size uint64, limit int64) error {
	if limit < s.pos || size > uint64(limit-s.pos) {
		if limit == s.end {
			return errLayoutTruncated
		}
		return fmt.Errorf("an element at byte %d runs past its Segment", s.pos)
	}
	return nil
}

func (s *ebmlScanner) readErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errLayoutTruncated
	}
	return err
}

func sizeText(size uint64, unknown bool) string {
	if unknown {
		return "unknown size"
	}
	return fmt.Sprintf("%d bytes", size)
}
