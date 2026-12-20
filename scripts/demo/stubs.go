package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// stubTools are the media tools run.sh points playdocarr at. Each is a stand-in
// script: the server locates it and asks its version at start; any real call
// fails loudly, so nothing reads or writes a media file.
var stubTools = []string{"ffmpeg", "ffprobe", "dovi_tool", "mkvmerge", "mkvpropedit"}

// stubEncoders is what the ffmpeg stand-in answers to `-hide_banner
// -encoders`: the listing's legend, its dashes line and a few audio and
// subtitle encoders, eac3 among them, so the added-track fix shows as on the
// way it does with a real ffmpeg built with that encoder.
const stubEncoders = `Encoders:
 V..... = Video
 A..... = Audio
 S..... = Subtitle
 .F.... = Frame-level multithreading
 ..S... = Slice-level multithreading
 ...X.. = Codec is experimental
 ....B. = Supports draw_horiz_band
 .....D = Supports direct rendering method 1
 ------
 A....D aac                  AAC (Advanced Audio Coding)
 A....D ac3                  ATSC A/52A (AC-3)
 A....D eac3                 ATSC A/52 E-AC-3
 S..... srt                  SubRip subtitle
 S..... subrip               SubRip subtitle
`

// stubScript is the stand-in for one tool: the version question for every
// tool, the encoder list for ffmpeg, and a failure for anything else.
func stubScript(tool string) string {
	s := "#!/bin/sh\n" +
		"case \"$*\" in -version|--version) echo \"" + tool + " demo-stub (does nothing)\"; exit 0;; esac\n"
	if tool == "ffmpeg" {
		s += "if [ \"$#\" -eq 2 ] && [ \"$1\" = -hide_banner ] && [ \"$2\" = -encoders ]; then\n" +
			"cat <<'ENCODERS'\n" + stubEncoders + "ENCODERS\nexit 0\nfi\n"
	}
	return s + "echo \"" + tool + ": demo stub, does nothing\" >&2\nexit 1\n"
}

// writeStubs writes the stand-in tools into dir.
func writeStubs(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, t := range stubTools {
		if err := os.WriteFile(filepath.Join(dir, t), []byte(stubScript(t)), 0o755); err != nil {
			return fmt.Errorf("stub %s: %w", t, err)
		}
	}
	return nil
}
