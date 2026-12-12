package ffmpeg

import (
	"reflect"
	"slices"
	"testing"
)

var safe = []string{"-hide_banner", "-nostdin", "-v", "error", "-protocol_whitelist", "file", "-format_whitelist", "mov,matroska,ogg"}

func cat(parts ...[]string) []string { return join(parts...) }

var opts = ExactOptions{CRF: 18, Preset: "medium", AudioBitrate: "192k"}

func TestBuildersGolden(t *testing.T) {
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		{
			"probe",
			ProbeArgs("/in/a.mp4"),
			[]string{"-hide_banner", "-v", "error", "-protocol_whitelist", "file", "-format_whitelist", "mov,matroska,ogg",
				"-print_format", "json", "-show_format", "-show_streams", "/in/a.mp4"},
		},
		{
			"scdet",
			ScdetArgs("/in/a.mp4", 10),
			cat(safe, []string{"-i", "/in/a.mp4", "-map", "0:v:0", "-an",
				"-vf", "scdet=threshold=10:sc_pass=1,metadata=mode=print:file=-", "-f", "null", "-"}),
		},
		{
			"scdet fractional",
			ScdetArgs("/in/a.mp4", 7.5),
			cat(safe, []string{"-i", "/in/a.mp4", "-map", "0:v:0", "-an",
				"-vf", "scdet=threshold=7.5:sc_pass=1,metadata=mode=print:file=-", "-f", "null", "-"}),
		},
		{
			"frame",
			FrameArgs("/in/a.mp4", 5, 512, "/out/r/frames/a/0.jpg"),
			cat(safe, []string{"-ss", "5.000", "-i", "/in/a.mp4", "-frames:v", "1", "-vf", "scale=512:-2", "-q:v", "3", "-y", "/out/r/frames/a/0.jpg"}),
		},
		{
			"thumb",
			ThumbArgs("/out/r/clips/c.mp4", 1.0005, 512, "/out/r/thumbs/c.jpg"),
			cat(safe, []string{"-ss", "1.000", "-i", "/out/r/clips/c.mp4", "-frames:v", "1", "-vf", "scale=512:-2", "-q:v", "3", "-y", "/out/r/thumbs/c.jpg"}),
		},
		{
			"exact",
			CutArgs(ModeExact, "/in/a.mp4", 5, 7, "/out/r/clips/c.mp4", opts, false),
			cat(safe, []string{"-ss", "5.000", "-i", "/in/a.mp4", "-t", "2.000",
				"-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-c:v", "libx264", "-preset", "medium", "-crf", "18", "-pix_fmt", "yuv420p",
				"-c:a", "aac", "-b:a", "192k", "-movflags", "+faststart", "-y", "/out/r/clips/c.mp4"}),
		},
		{
			"fast",
			CutArgs(ModeFast, "/in/a.mp4", 5, 7, "/out/r/previews/c.mp4", opts, false),
			cat(safe, []string{"-ss", "5.000", "-i", "/in/a.mp4", "-t", "2.000",
				"-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-c", "copy", "-avoid_negative_ts", "make_zero", "-movflags", "+faststart", "-y", "/out/r/previews/c.mp4"}),
		},
		{
			"fast transcode fallback",
			CutArgs(ModeFast, "/in/a.ogv", 0.1, 1.3, "/out/r/previews/c.mp4", opts, true),
			cat(safe, []string{"-ss", "0.100", "-i", "/in/a.ogv", "-t", "1.200",
				"-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
				"-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p",
				"-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", "-y", "/out/r/previews/c.mp4"}),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !reflect.DeepEqual(c.got, c.want) {
				t.Errorf("got\n  %q\nwant\n  %q", c.got, c.want)
			}
		})
	}
}

// Every -i must be immediately preceded by the full SafeIn prefix (at the
// start of the list, possibly followed by -ss <t>).
func TestSafeInPrecedesEveryInput(t *testing.T) {
	all := [][]string{
		ScdetArgs("/in/a.mp4", 10),
		FrameArgs("/in/a.mp4", 1, 512, "/o.jpg"),
		ThumbArgs("/in/a.mp4", 1, 512, "/o.jpg"),
		CutArgs(ModeExact, "/in/a.mp4", 1, 2, "/o.mp4", opts, false),
		CutArgs(ModeFast, "/in/a.mp4", 1, 2, "/o.mp4", opts, false),
		CutArgs(ModeFast, "/in/a.mp4", 1, 2, "/o.mp4", opts, true),
	}
	for _, args := range all {
		if !slices.Equal(args[:len(safe)], safe) {
			t.Errorf("args do not start with SafeIn: %q", args)
		}
		for i, a := range args {
			if a != "-i" {
				continue
			}
			before := args[:i]
			if len(before) >= 2 && before[len(before)-2] == "-ss" {
				before = before[:len(before)-2]
			}
			if !slices.Equal(before, safe) {
				t.Errorf("-i at %d not preceded by SafeIn: %q", i, args)
			}
		}
	}
	p := ProbeArgs("/in/a.mp4")
	if !slices.Equal(p[:len(SafeProbeIn)], SafeProbeIn) {
		t.Errorf("probe args do not start with SafeProbeIn: %q", p)
	}
}

func TestT(t *testing.T) {
	for in, want := range map[float64]string{0: "0.000", 5: "5.000", 1.23456: "1.235", 2.5: "2.500"} {
		if got := T(in); got != want {
			t.Errorf("T(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestCanCopyToMP4(t *testing.T) {
	cases := []struct {
		v, a string
		want bool
	}{
		{"h264", "aac", true},
		{"h264", "", true},
		{"vp9", "opus", true},
		{"theora", "vorbis", false},
		{"vp8", "vorbis", false},
		{"h264", "vorbis", false},
	}
	for _, c := range cases {
		if got := CanCopyToMP4(c.v, c.a); got != c.want {
			t.Errorf("CanCopyToMP4(%q,%q) = %v", c.v, c.a, got)
		}
	}
}

func TestTailBuffer(t *testing.T) {
	tb := &tailBuffer{max: 5}
	tb.Write([]byte("abc"))
	tb.Write([]byte("defg"))
	if string(tb.Bytes()) != "cdefg" {
		t.Fatalf("got %q", tb.Bytes())
	}
	tb.Write([]byte("0123456789"))
	if string(tb.Bytes()) != "56789" {
		t.Fatalf("got %q", tb.Bytes())
	}
}
