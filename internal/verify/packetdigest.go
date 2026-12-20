package verify

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// PacketDigest is one stream's packet list folded so that its size does not
// grow with the stream: a two-hour TrueHD track is millions of packets, and
// holding every stream's list of both files at once ran a 1 GB container
// out of memory. The first packet is kept whole, because the codec
// configuration may sit in its side data (takeConfig); every later packet —
// size, bytes and side data, in order — goes into a SHA-256, once as stored
// and once without the MPEG-TS PES stream_id (withoutPESStreamID), so the
// comparison can still choose which to use. Two digests are equal exactly
// when the packet lists they fold are, barring a SHA-256 collision.
type PacketDigest struct {
	Extradata *tools.Blob
	Count     int
	First     *tools.PacketHash // nil when Count is 0
	Rest      [32]byte          // packets 2..Count as stored
	RestNoPES [32]byte          // the same with every PES stream_id side data left out
}

// PacketFolder builds a PacketDigest from packets handed to Add one at a
// time (tools.EachPacketHash); it keeps only the first.
type PacketFolder struct {
	count       int
	first       *tools.PacketHash
	rest, noPES hash.Hash
}

// NewPacketFolder returns an empty folder.
func NewPacketFolder() *PacketFolder {
	return &PacketFolder{rest: sha256.New(), noPES: sha256.New()}
}

// Add folds the next packet in file order.
func (f *PacketFolder) Add(p tools.PacketHash) error {
	f.count++
	if f.first == nil {
		c := p
		c.SideData = slices.Clone(p.SideData)
		f.first = &c
		return nil
	}
	writePacket(f.rest, p, false)
	writePacket(f.noPES, p, true)
	return nil
}

// Digest returns the folded list with the stream's codec configuration.
func (f *PacketFolder) Digest(extradata *tools.Blob) *PacketDigest {
	d := &PacketDigest{Extradata: extradata, Count: f.count, First: f.first}
	copy(d.Rest[:], f.rest.Sum(nil))
	copy(d.RestNoPES[:], f.noPES.Sum(nil))
	return d
}

// DigestOf folds a whole packet list (tests, and callers that already hold
// one). nil stays nil.
func DigestOf(h *tools.StreamHashes) *PacketDigest {
	if h == nil {
		return nil
	}
	f := NewPacketFolder()
	for _, p := range h.Packets {
		_ = f.Add(p)
	}
	return f.Digest(h.Extradata)
}

// writePacket writes one packet unambiguously: every field is length- or
// count-prefixed.
func writePacket(w hash.Hash, p tools.PacketHash, dropPES bool) {
	n := 0
	for _, b := range p.SideData {
		if !(dropPES && pesStreamIDs[b]) {
			n++
		}
	}
	writeBlob(w, tools.Blob{Size: p.Size, Hash: p.Hash})
	writeInt(w, int64(n))
	for _, b := range p.SideData {
		if !(dropPES && pesStreamIDs[b]) {
			writeBlob(w, b)
		}
	}
}

func writeBlob(w hash.Hash, b tools.Blob) {
	writeInt(w, b.Size)
	writeInt(w, int64(len(b.Hash)))
	_, _ = io.WriteString(w, b.Hash)
}

func writeInt(w hash.Hash, v int64) {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(v))
	_, _ = w.Write(buf[:])
}
