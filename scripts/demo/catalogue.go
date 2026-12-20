package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// A demo library: invented titles under generic paths, chosen so that every
// verdict and remedy the doctor knows shows up at least once.

type demoStream struct {
	Type           string  `json:"Type"`
	Codec          string  `json:"Codec"`
	Profile        string  `json:"Profile,omitempty"`
	Language       string  `json:"Language,omitempty"`
	Channels       int     `json:"Channels,omitempty"`
	IsDefault      bool    `json:"IsDefault"`
	Index          int     `json:"Index"`
	Width          int     `json:"Width,omitempty"`
	Height         int     `json:"Height,omitempty"`
	BitDepth       int     `json:"BitDepth,omitempty"`
	VideoRangeType string  `json:"VideoRangeType,omitempty"`
	DvProfile      *int    `json:"DvProfile,omitempty"`
	ElPresentFlag  *int    `json:"ElPresentFlag,omitempty"`
	DvCompatID     *int    `json:"DvBlSignalCompatibilityId,omitempty"`
	FrameRate      float64 `json:"RealFrameRate,omitempty"`
	// A file beside the film (the stage 3 SRT sidecar), as Jellyfin lists it.
	IsExternal bool   `json:"IsExternal,omitempty"`
	Path       string `json:"Path,omitempty"`
}

type demoSource struct {
	ID           string       `json:"Id"`
	Path         string       `json:"Path"`
	Protocol     string       `json:"Protocol"`
	Container    string       `json:"Container"`
	Size         int64        `json:"Size"`
	MediaStreams []demoStream `json:"MediaStreams"`
}

type demoItem struct {
	ID           string       `json:"Id"`
	Name         string       `json:"Name"`
	Type         string       `json:"Type"`
	MediaType    string       `json:"MediaType"`
	LocationType string       `json:"LocationType"`
	Path         string       `json:"Path"`
	SeriesName   string       `json:"SeriesName,omitempty"`
	MediaSources []demoSource `json:"MediaSources"`

	// What the demo needs to know about the file beyond the media server's view.
	dvLayer string // "MEL" or "FEL" for profile 7 files
}

func intp(i int) *int { return &i }

func idOf(s string) string {
	h := sha256.Sum256([]byte("dpd-demo\x00" + s))
	return hex.EncodeToString(h[:16])
}

// Video stream shapes.
func dvP7(i int) demoStream {
	return demoStream{Type: "Video", Codec: "hevc", VideoRangeType: "DOVIWithEL", DvProfile: intp(7), ElPresentFlag: intp(1),
		DvCompatID: intp(6), Width: 3840, Height: 2160, BitDepth: 10, Index: i, FrameRate: 23.976}
}
func dvP81(i int) demoStream {
	return demoStream{Type: "Video", Codec: "hevc", VideoRangeType: "DOVIWithHDR10", DvProfile: intp(8), ElPresentFlag: intp(0),
		DvCompatID: intp(1), Width: 3840, Height: 2160, BitDepth: 10, Index: i, FrameRate: 23.976}
}
func dvP5(i int) demoStream {
	return demoStream{Type: "Video", Codec: "hevc", VideoRangeType: "DOVI", DvProfile: intp(5), ElPresentFlag: intp(0),
		DvCompatID: intp(0), Width: 3840, Height: 2160, BitDepth: 10, Index: i, FrameRate: 24}
}
func hdr10(i int) demoStream {
	return demoStream{Type: "Video", Codec: "hevc", VideoRangeType: "HDR10", Width: 3840, Height: 2160, BitDepth: 10, Index: i, FrameRate: 23.976}
}
func sdr(codec string, w, h, i int) demoStream {
	return demoStream{Type: "Video", Codec: codec, VideoRangeType: "SDR", Width: w, Height: h, BitDepth: 8, Index: i, FrameRate: 25}
}

// Audio and subtitle shapes.
func audio(codec, profile string, ch, i int, def bool) demoStream {
	return demoStream{Type: "Audio", Codec: codec, Profile: profile, Channels: ch, Language: "eng", IsDefault: def, Index: i}
}
func sub(codec string, i int) demoStream {
	return demoStream{Type: "Subtitle", Codec: codec, Language: "eng", Index: i}
}

func movie(title, container string, gb float64, layer string, streams ...demoStream) demoItem {
	ext := container
	if ext == "matroska" {
		ext = "mkv"
	}
	p := "/media/movies/" + title + "/" + title + "." + ext
	id := idOf(title)
	return demoItem{ID: id, Name: title, Type: "Movie", MediaType: "Video", LocationType: "FileSystem", Path: p,
		MediaSources: []demoSource{{ID: id, Path: p, Protocol: "File", Container: container, Size: int64(gb * 1e9), MediaStreams: streams}},
		dvLayer:      layer}
}

func episode(series, name string, season, ep int, gb float64, streams ...demoStream) demoItem {
	code := "S0" + string(rune('0'+season)) + "E0" + string(rune('0'+ep))
	p := "/media/shows/" + series + "/Season 0" + string(rune('0'+season)) + "/" + series + " - " + code + " - " + name + ".mkv"
	id := idOf(series + code)
	return demoItem{ID: id, Name: name, Type: "Episode", MediaType: "Video", LocationType: "FileSystem", Path: p, SeriesName: series,
		MediaSources: []demoSource{{ID: id, Path: p, Protocol: "File", Container: "mkv", Size: int64(gb * 1e9), MediaStreams: streams}}}
}

var atmos = "Dolby TrueHD + Dolby Atmos"

// library is sorted by name, as Jellyfin's SortBy=SortName returns it.
var library = []demoItem{
	movie("Copper Skies (2023)", "mkv", 21.4, "", hdr10(0), audio("eac3", "Dolby Digital Plus", 6, 1, true), sub("subrip", 2)),
	movie("Distant Shores (2012)", "mkv", 14.8, "", sdr("h264", 1920, 1080, 0), audio("dts", "DTS-HD MA", 6, 1, true), sub("pgssub", 2)),
	movie("Ember and Ash (2014)", "mkv", 31.2, "", hdr10(0), audio("truehd", atmos, 8, 1, true)),
	movie("Glass Harbour (2022)", "mkv", 58.3, "", dvP7(0), audio("truehd", atmos, 8, 1, true), audio("ac3", "", 6, 2, false), sub("pgssub", 3)),
	episode("Harbour Lights", "The Tide Table", 1, 1, 2.1, sdr("h264", 1920, 1080, 0), audio("aac", "LC", 2, 1, true)),
	episode("Harbour Lights", "Fog Signals", 1, 2, 2.3, sdr("h264", 1920, 1080, 0), audio("aac", "LC", 2, 1, true), sub("ass", 2)),
	// A QuickTime file whose streams the TV plays: only the file type stops
	// direct play, so the report offers the remux (stage3.go).
	movie("Lantern Street (2009)", "mov", 6.8, "", sdr("h264", 1920, 1080, 0), audio("aac", "LC", 2, 1, true)),
	movie("Midnight Cartography (2016)", "mkv", 26.9, "", hdr10(0), audio("eac3", "Dolby Digital Plus + Dolby Atmos", 8, 1, true)),
	movie("Northern Static (2019)", "mkv", 64.7, "FEL", dvP7(0), audio("truehd", atmos, 8, 1, true), audio("ac3", "", 6, 2, false)),
	movie("Old Reel Stories (2004)", "avi", 1.4, "", sdr("mpeg4", 720, 400, 0), audio("mp3", "", 2, 1, true)),
	movie("Paper Moons (2018)", "mkv", 47.5, "MEL", dvP7(0), audio("truehd", atmos, 8, 1, true), audio("ac3", "", 6, 2, false)),
	movie("Saltwater Rooms (2017)", "mkv", 39.0, "MEL", dvP7(0), audio("dts", "DTS-HD MA", 8, 1, true), audio("ac3", "", 6, 2, false)),
	movie("The Clockmaker's Daughter (2019)", "mp4", 18.6, "", dvP5(0), audio("eac3", "Dolby Digital Plus", 6, 1, true)),
	movie("The Lighthouse Keeper (2021)", "mkv", 52.1, "MEL", dvP7(0), audio("truehd", atmos, 8, 1, true), audio("ac3", "", 6, 2, false), sub("subrip", 3)),
	movie("The Long Signal (2015)", "mkv", 24.3, "", dvP81(0), audio("eac3", "Dolby Digital Plus", 6, 1, true)),
	movie("The Quiet Orchard (2020)", "mkv", 44.8, "MEL", dvP7(0), audio("truehd", atmos, 8, 1, true), audio("ac3", "", 6, 2, false)),
	movie("Velvet Frequency (2013)", "mkv", 9.7, "", sdr("h264", 1920, 1080, 0), audio("ac3", "", 6, 1, true), sub("ass", 2), sub("ass", 3)),
}

// byTitle finds a library entry; the seed names files by title.
func byTitle(prefix string) demoItem {
	for _, it := range library {
		if strings.HasPrefix(it.Name, prefix) || strings.HasPrefix(it.SeriesName+" — "+it.Name, prefix) {
			return it
		}
	}
	panic("demo: no item " + prefix)
}
