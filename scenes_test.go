package clipcut

import (
	"reflect"
	"testing"
)

// Captured from ffmpeg 9.1 on testdata fix.mp4 (cuts at 4 s and 8 s).
const scdetOut = `frame:0    pts:51200   pts_time:4
lavfi.scd.mafd=30.140
lavfi.scd.score=28.925
lavfi.scd.time=4
frame:1    pts:102400  pts_time:8
lavfi.scd.mafd=26.948
lavfi.scd.score=26.948
lavfi.scd.time=8
`

func TestParseScdet(t *testing.T) {
	got := ParseScdet([]byte(scdetOut))
	want := []Cut{{Time: 4, Score: 28.925}, {Time: 8, Score: 26.948}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	shots := BuildShots(got, 12)
	if !reflect.DeepEqual(shots, [][2]float64{{0, 4}, {4, 8}, {8, 12}}) {
		t.Fatalf("shots %v", shots)
	}
}

func TestParseScdetEmpty(t *testing.T) {
	got := ParseScdet(nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want empty non-nil slice", got)
	}
	if shots := BuildShots(got, 12); !reflect.DeepEqual(shots, [][2]float64{{0, 12}}) {
		t.Fatalf("shots %v", shots)
	}
}

func TestParseScdetJunkAndOrder(t *testing.T) {
	out := "noise\nframe:3 pts:1 pts_time:9.5\nlavfi.scd.time=9.5\nlavfi.scd.score=nan\n" +
		"frame:1 pts:1 pts_time:2.04\nlavfi.scd.score=12.3456\nlavfi.scd.time=2.04\n" +
		"frame:2\nlavfi.scd.score=11\n" // block without a time is dropped
	got := ParseScdet([]byte(out))
	want := []Cut{{Time: 2.04, Score: 12.346}, {Time: 9.5, Score: 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestBuildShotsIgnoresEdges(t *testing.T) {
	cuts := []Cut{{Time: 0}, {Time: 3}, {Time: 3}, {Time: 10}, {Time: 11}}
	if got := BuildShots(cuts, 10); !reflect.DeepEqual(got, [][2]float64{{0, 3}, {3, 10}}) {
		t.Fatalf("got %v", got)
	}
}
