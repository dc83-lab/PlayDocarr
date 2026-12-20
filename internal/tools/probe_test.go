package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestProbeFile(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "a film, 2160p.mkv")
	p, err := s.ProbeFile(context.Background(), media)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Streams) != 3 || p.Format.Duration != "6.006000" || len(p.Chapters) != 1 {
		t.Fatalf("%+v", p)
	}
	dv, ok := p.Streams[0].DoviConfig()
	if !ok || dv.DVProfile != 8 || dv.Compatibility != 1 || dv.ELPresent != 0 || dv.BLPresent != 1 || dv.RPUPresent != 1 {
		t.Fatalf("DV record %+v %v", dv, ok)
	}
	if _, ok := p.Streams[1].DoviConfig(); ok {
		t.Fatal("audio stream reported a DV record")
	}
	if p.Streams[2].Disposition["forced"] != 1 || p.Streams[1].Tags["title"] != "Main" {
		t.Fatalf("flags or tags lost: %+v", p.Streams)
	}
}

// TestHDR10SideData reads the HDR10 static metadata as ffprobe prints it
// for a Matroska video stream.
func TestHDR10SideData(t *testing.T) {
	const out = `{"codec_type":"video","codec_name":"hevc","color_transfer":"smpte2084","side_data_list":[
		{"side_data_type":"Mastering display metadata","red_x":"34000/50000","red_y":"16000/50000",
		 "green_x":"13250/50000","green_y":"34500/50000","blue_x":"7500/50000","blue_y":"3000/50000",
		 "white_point_x":"15635/50000","white_point_y":"16450/50000",
		 "min_luminance":"50/10000","max_luminance":"40000000/10000"},
		{"side_data_type":"Content light level metadata","max_content":1000,"max_average":400}]}`
	var s Stream
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatal(err)
	}
	md, ok := s.MasteringDisplay()
	if !ok || md.RedX != "34000/50000" || md.WhitePointY != "16450/50000" || md.MaxLuminance != "40000000/10000" {
		t.Fatalf("mastering display %+v %v", md, ok)
	}
	cl, ok := s.ContentLight()
	if !ok || cl.MaxContent != 1000 || cl.MaxAverage != 400 {
		t.Fatalf("content light %+v %v", cl, ok)
	}
	if _, ok := s.DoviConfig(); ok {
		t.Fatal("an HDR10 stream reported a DV record")
	}
}

func TestProbeFailures(t *testing.T) {
	for _, mode := range []string{"probe_fail", "probe_garbage"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envMode, mode)
			media, _ := fixture(t, "film.mkv")
			if _, err := s.ProbeFile(context.Background(), media); err == nil {
				t.Fatal("a failure passed")
			}
		})
	}
}

func TestPackets(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv")
	var got []Packet
	if err := s.Packets(context.Background(), media, 0, func(p Packet) error {
		got = append(got, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []Packet{
		{PTS: 0, HasPTS: true, Duration: 42, Key: true},
		{PTS: 125, HasPTS: true, DTS: 42, HasDTS: true, Duration: 42},
		{DTS: 84, HasDTS: true, Duration: 42},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("packet %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestPacketsGarbageIsAnError(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "packets_garbage")
	media, _ := fixture(t, "film.mkv")
	n := 0
	err := s.Packets(context.Background(), media, 0, func(Packet) error { n++; return nil })
	if err == nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestPacketsStopsWhenTheCallerDoes(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "packets_many")
	media, _ := fixture(t, "film.mkv")
	stop := errors.New("enough")
	n := 0
	err := s.Packets(context.Background(), media, 0, func(Packet) error {
		n++
		if n == 10 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 10 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestProbeWithoutTheTool(t *testing.T) {
	s := &Set{}
	media, _ := fixture(t, "film.mkv")
	if _, err := s.ProbeFile(context.Background(), media); !errors.Is(err, ErrToolMissing) {
		t.Fatal(err)
	}
	if err := s.Packets(context.Background(), media, 0, func(Packet) error { return nil }); !errors.Is(err, ErrToolMissing) {
		t.Fatal(err)
	}
}
