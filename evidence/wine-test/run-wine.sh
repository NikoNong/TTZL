#!/bin/sh
export WINEPREFIX=/workspace/ttzl-pc/wine-test/prefix
export WINEARCH=win64
export WINEDEBUG="${WINEDEBUG:--all}"
export WINEDLLOVERRIDES='mscoree,mshtml='
export WINESERVER=/workspace/ttzl-pc/wine-test/root/usr/lib/wine/wineserver64
export WINELOADER=/workspace/ttzl-pc/wine-test/root/usr/lib/wine/wine64
export LD_LIBRARY_PATH=/workspace/ttzl-pc/wine-test/root/usr/lib/x86_64-linux-gnu
export DISPLAY=:92
exec /workspace/ttzl-pc/wine-test/root/usr/lib/wine/wine64 "$@"
