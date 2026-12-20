package tools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// ADTSConfig is the AAC configuration one ADTS header declares: the audio
// object type (profile), the sampling frequency index and the channel
// configuration (ISO/IEC 13818-7, adts_fixed_header).
type ADTSConfig struct {
	Profile, FrequencyIndex, Channels int
}

// ADTSConfigs reads one AAC stream carried with ADTS headers (MPEG-TS) as
// stored, nothing decoded, and returns every distinct configuration its
// headers declare, in the order first seen. aac_adtstoasc keeps only the
// first frame's configuration, so a stream that changes it mid-way cannot be
// proved by the ADTS normaliser: the caller refuses more than one. The file
// is only read; ffmpeg runs at the lowest priority.
func (s *Set) ADTSConfigs(ctx context.Context, mediaPath string, stream int) ([]ADTSConfig, error) {
	if _, err := ffmpegRawStreamArgs("/", stream); err != nil {
		return nil, err
	}
	var out []ADTSConfig
	err := s.readFFmpeg(ctx, mediaPath, fmt.Sprintf("ADTS headers of stream %d", stream), func(media string) ([]string, error) {
		return ffmpegRawStreamArgs(media, stream)
	}, func(r io.Reader) error {
		var err error
		out, err = parseADTS(r)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ffmpegRawStreamArgs copies one stream (absolute stream index), unchanged,
// to stdout as the bare bytes of its packets, one after another.
func ffmpegRawStreamArgs(absMediaPath string, stream int) ([]string, error) {
	if stream < 0 {
		return nil, fmt.Errorf("stream index %d is negative", stream)
	}
	return []string{
		"-nostdin", "-v", "error",
		"-i", "file:" + absMediaPath,
		"-map", "0:" + strconv.Itoa(stream), "-c", "copy",
		"-f", "data", "-",
	}, nil
}

// parseADTS walks a stream of ADTS frames by their frame_length and collects
// the distinct configurations. Anything that is not an ADTS frame where one
// must start is an error, never a silent pass; so is an empty stream.
func parseADTS(r io.Reader) ([]ADTSConfig, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	var (
		out    []ADTSConfig
		seen   = map[ADTSConfig]bool{}
		frames int
		hdr    [7]byte
	)
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("ADTS frame %d: truncated header", frames+1)
		}
		if hdr[0] != 0xFF || hdr[1]&0xF6 != 0xF0 {
			return nil, fmt.Errorf("ADTS frame %d: no sync word", frames+1)
		}
		c := ADTSConfig{
			Profile:        int(hdr[2] >> 6),
			FrequencyIndex: int(hdr[2]>>2) & 0x0F,
			Channels:       int(hdr[2]&0x01)<<2 | int(hdr[3]>>6),
		}
		length := int(hdr[3]&0x03)<<11 | int(hdr[4])<<3 | int(hdr[5]>>5)
		if length < len(hdr) {
			return nil, fmt.Errorf("ADTS frame %d: frame length %d shorter than its header", frames+1, length)
		}
		if _, err := br.Discard(length - len(hdr)); err != nil {
			return nil, fmt.Errorf("ADTS frame %d: truncated (%d bytes declared)", frames+1, length)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
		frames++
	}
	if frames == 0 {
		return nil, errors.New("ADTS: the stream holds no frames")
	}
	return out, nil
}
