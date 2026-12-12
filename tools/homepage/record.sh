#!/bin/bash
# Records the homepage's hero video and close-ups from the real product and writes them into website/: run it from the
# repository's root on Linux with tmux and an NVIDIA GPU, then commit website/. Playwright takes the frames and the GPU
# encodes them (NVENC, with its JPEG decoder), so it stops rather than encode on the CPU.
set -euo pipefail

out=$PWD/tests/e2e-output/homepage
max_size=$((4 * 1024 * 1024))

codecs=$(ffmpeg -hide_banner -encoders 2>/dev/null; ffmpeg -hide_banner -decoders 2>/dev/null)
[[ $codecs == *h264_nvenc* && $codecs == *mjpeg_cuvid* ]] ||
  { echo "record.sh needs ffmpeg with h264_nvenc and mjpeg_cuvid, which take an NVIDIA GPU" >&2; exit 1; }
command -v tmux >/dev/null || { echo "record.sh needs tmux for the agent host" >&2; exit 1; }

rm -rf "$out"
mkdir -p "$out"
HOMEPAGE_OUT=$out GITEA_TEST_E2E_FLAGS="--config tools/homepage/playwright.config.ts" make test-e2e
node tools/homepage/assemble.ts "$out" website/index.html

nvidia-smi --query-gpu=utilization.gpu,utilization.encoder,utilization.decoder,memory.used --format=csv,noheader -lms 250 > "$out/gpu.log" &
gpu=$!
trap 'kill "$gpu" 2>/dev/null || true' EXIT
ffmpeg -nostdin -hide_banner -loglevel error -y -hwaccel cuda -hwaccel_output_format cuda -c:v mjpeg_cuvid -f mjpeg -framerate 30 -i "$out/hero.mjpeg" \
  -vf 'colorspace_cuda=range=tv,setparams=range=tv:color_primaries=bt709:color_trc=iec61966-2-1:colorspace=smpte170m' \
  -c:v h264_nvenc -preset p7 -tune hq -profile:v high -rc vbr -cq 28 -b:v 0 -maxrate 8M -bufsize 16M -g 60 -spatial-aq 1 \
  -movflags +faststart -an "$out/hero.mp4"
kill "$gpu"
trap - EXIT
echo "GPU while encoding (gpu, encoder, decoder, memory): $(sort -t, -k2 -n "$out/gpu.log" | tail -1)"

size=$(stat -c %s "$out/hero.mp4")
((size <= max_size)) || { echo "hero.mp4 is $size bytes, over the $max_size cap" >&2; exit 1; }
cp "$out/hero.mp4" website/hero.mp4
cp "$out/still.jpg" website/hero.jpg
cp "$out/review-loop.png" "$out/canvas.png" "$out/agent-card.png" "$out/ask-permission.png" "$out/phone.png" website/
echo "website/hero.mp4 is $size bytes"
