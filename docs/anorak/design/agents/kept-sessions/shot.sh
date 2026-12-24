#!/bin/bash
# shot.sh <sdk dir> <dir with node_modules/playwright-core>: ../kept-sessions.html -> ../kept-sessions-*.png
set -e
cd "$(dirname "$0")"
T=$1
export LD_LIBRARY_PATH=$T/pwlibs/root/usr/lib/x86_64-linux-gnu FONTCONFIG_FILE=$T/pwlibs/fonts.conf NODE_PATH=$2/node_modules TZ=UTC
"$T/node/bin/node" shot.cjs "$(ls -d "$T"/pw/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell | tail -1)" ../kept-sessions.html ..
