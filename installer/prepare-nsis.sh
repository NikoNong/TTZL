#!/usr/bin/env bash
# User-level fallback for environments without cloud-agent-packages/sudo.
set -euo pipefail
ttzl_nsis_root="${TTZL_NSIS_ROOT:-/dev/shm/ttzl-pc/nsis}"
mkdir -p "$ttzl_nsis_root/packages"
python - "$ttzl_nsis_root" <<'PY'
import hashlib, pathlib, subprocess, sys, urllib.request
root = pathlib.Path(sys.argv[1])
packages = {
 'nsis_3.11-1_amd64.deb': 'e6eb6ffb70f0df09e95dedb2d2cf55ad3c2679f7c2ae357d0c00cc4c83178690',
 'nsis-common_3.11-1_all.deb': '103a3284c1a5356efa0aba90fdfc391c3cde8e7df8726377cef0f98471584047',
}
for name, expected in packages.items():
 path = root / 'packages' / name
 if not path.exists() or hashlib.sha256(path.read_bytes()).hexdigest() != expected:
  url = 'https://deb.debian.org/debian/pool/main/n/nsis/' + name
  with urllib.request.urlopen(url, timeout=60) as response: data=response.read(8*1024*1024+1)
  if len(data)>8*1024*1024: raise SystemExit('Unexpected NSIS package size')
  if hashlib.sha256(data).hexdigest()!=expected: raise SystemExit('SHA256 mismatch: '+name)
  path.write_bytes(data)
 subprocess.run(['dpkg-deb','-x',str(path),str(root)],check=True)
 print('Verified and extracted:',name)
PY
NSISDIR="$ttzl_nsis_root/usr/share/nsis" "$ttzl_nsis_root/usr/bin/makensis" -VERSION
printf 'NSISDIR=%s\nMAKENSIS=%s\n' "$ttzl_nsis_root/usr/share/nsis" "$ttzl_nsis_root/usr/bin/makensis"
