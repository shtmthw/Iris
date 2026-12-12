#!/bin/sh
# Builds clipcut test fixtures with ffmpeg lavfi sources. Fixtures are not committed.
# Usage: testdata/gen.sh [outdir]   (default: testdata/fixtures next to this script)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-"$here/fixtures"}
mkdir -p "$out"
cd "$out"
ff="ffmpeg -hide_banner -v error -nostdin -y"

# 12 s, 25 fps, keyframes only at 0 s and 10 s, hard cuts at 4 s and 8 s, with audio
$ff \
  -f lavfi -i "testsrc2=s=320x240:r=25:d=4" \
  -f lavfi -i "smptebars=s=320x240:r=25:d=4" \
  -f lavfi -i "mandelbrot=s=320x240:r=25,trim=duration=4" \
  -f lavfi -i "sine=f=440:d=12" \
  -filter_complex "[0:v][1:v][2:v]concat=n=3:v=1:a=0,format=yuv420p[v]" \
  -map "[v]" -map 3:a -c:v libx264 -g 250 -keyint_min 250 -sc_threshold 0 \
  -c:a aac -shortest fix.mp4

# video only, no audio stream
$ff -f lavfi -i "testsrc2=s=320x240:r=25:d=4" -c:v libx264 -pix_fmt yuv420p noaudio.mp4

# 2 s WebM (VP9 + Opus) and Ogg (Theora + Vorbis)
$ff -f lavfi -i "testsrc2=s=320x240:r=25:d=2" -f lavfi -i "sine=f=330:d=2" \
  -c:v libvpx-vp9 -b:v 200k -deadline realtime -cpu-used 8 -c:a libopus -shortest clip.webm
$ff -f lavfi -i "testsrc2=s=320x240:r=25:d=2" -f lavfi -i "sine=f=330:d=2" \
  -c:v libtheora -q:v 5 -c:a libvorbis -shortest clip.ogv

# audio only
$ff -f lavfi -i "sine=f=440:d=3" -c:a aac audioonly.m4a

# HLS playlist that points at another local file
cat > evil.m3u8 <<'M3U'
#EXTM3U
#EXT-X-TARGETDURATION:12
#EXTINF:12,
fix.mp4
#EXT-X-ENDLIST
M3U
