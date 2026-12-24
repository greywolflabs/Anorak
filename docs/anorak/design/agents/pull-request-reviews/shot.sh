#!/bin/bash
# shot.sh <toolchain dir>: index.html -> mockup.png and scenes/*.png (needs Playwright in NODE_PATH and a chrome-headless-shell under <toolchain>/pw)
set -e
cd "$(dirname "$0")"
T=$1
export LD_LIBRARY_PATH=$T/pwlibs/usr/lib/x86_64-linux-gnu FONTCONFIG_FILE=$T/fonts/fonts.conf
"$T/node/bin/node" shot.js "$(ls -d "$T"/pw/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell | tail -1)" index.html mockup.png scenes
