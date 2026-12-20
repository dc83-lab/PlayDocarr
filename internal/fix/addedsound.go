package fix

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// AudioDecoder decodes a window of one audio stream (tools.Set.DecodeAudio);
// tests pass a fake.
type AudioDecoder interface {
	DecodeAudio(ctx context.Context, path string, stream int, at, dur time.Duration, layout tools.AudioLayout) ([]float32, error)
}

var _ AudioDecoder = (*tools.Set)(nil)

// addedWindow is how much audio is decoded at each sample point: twice
// verify.LagSearch plus verify.MinCompared, with room to spare.
const addedWindow = time.Second

// addedWindowStarts places one window at each of sampleFractions of a film
// of the given duration (ffprobe's decimal seconds), every window wholly
// inside it: window f starts at f × (duration − addedWindow).
func addedWindowStarts(duration string) ([]time.Duration, error) {
	secs, err := strconv.ParseFloat(duration, 64)
	if err != nil || secs > 7*24*3600 {
		return nil, fmt.Errorf("%w: unreadable duration %q", ErrUnsupported, duration)
	}
	span := time.Duration(secs*float64(time.Second)) - addedWindow
	if span <= 0 {
		return nil, fmt.Errorf("%w: %s s is too short to sample a %v window of sound", ErrUnsupported, duration, addedWindow)
	}
	var out []time.Duration
	for _, f := range sampleFractions {
		out = append(out, time.Duration(f*float64(span)))
	}
	return out, nil
}

// addedSoundWindows decodes, at each start, addedWindow of the source track
// of orig and of the added track of conv, both to the added track's layout
// at tools.DecodeRate (the source down- or upmixed by the same decoder
// primitive), for verify.AddedLevels.
func addedSoundWindows(ctx context.Context, dec AudioDecoder, orig, conv string, a verify.AddedTrack, at []time.Duration) ([]verify.AudioWindow, error) {
	layout, ok := tools.AudioLayoutNamed(a.Layout)
	if !ok {
		return nil, fmt.Errorf("%w: channel layout %q", ErrUnsupported, a.Layout)
	}
	var out []verify.AudioWindow
	for _, p := range at {
		src, err := dec.DecodeAudio(ctx, orig, a.Source, p, addedWindow, layout)
		if err != nil {
			return nil, err
		}
		add, err := dec.DecodeAudio(ctx, conv, a.Index, p, addedWindow, layout)
		if err != nil {
			return nil, err
		}
		out = append(out, verify.AudioWindow{At: p, Channels: layout.Channels(), Source: src, Added: add})
	}
	return out, nil
}
