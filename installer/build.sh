#!/usr/bin/env bash
set -euo pipefail
ttzl_script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ttzl_runtime=""
ttzl_positionals=()
while [ "$#" -gt 0 ]; do
 case "$1" in
  --runtime-dir) [ "$#" -ge 2 ] || { printf 'Missing --runtime-dir value.\n' >&2; exit 2; }; ttzl_runtime="$2"; shift 2 ;;
  --runtime-dir=*) ttzl_runtime="${1#*=}"; shift ;;
  -h|--help) printf 'Usage: bash build.sh --runtime-dir DIR [APP_EXE] [OUTPUT_EXE] [README] [VERSION]\n'; exit 0 ;;
  --) shift; ttzl_positionals+=("$@"); break ;;
  --*) printf 'Unknown option: %s\n' "$1" >&2; exit 2 ;;
  *) ttzl_positionals+=("$1"); shift ;;
 esac
done
if [ -z "$ttzl_runtime" ] || [ "${#ttzl_positionals[@]}" -gt 4 ]; then
 printf 'An explicit --runtime-dir is required. Use --help for the build arguments.\n' >&2; exit 2
fi
ttzl_exe="${ttzl_positionals[0]:-$ttzl_script_dir/../TTZL-Desktop.exe}"
ttzl_output="${ttzl_positionals[1]:-$ttzl_script_dir/TTZL-Desktop-Setup.exe}"
ttzl_readme="${ttzl_positionals[2]:-$ttzl_script_dir/installer-readme.txt}"
ttzl_version="${ttzl_positionals[3]:-0.2.1}"
ttzl_notices="$ttzl_script_dir/THIRD-PARTY-NOTICES.txt"
if ! [[ "$ttzl_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
 printf 'Version must have three numeric components.\n' >&2; exit 2
fi
if [ -n "${MAKENSIS:-}" ]; then
 ttzl_makensis="$MAKENSIS"
elif command -v makensis >/dev/null 2>&1; then
 ttzl_makensis="$(command -v makensis)"
else
 ttzl_nsis_root="${TTZL_NSIS_ROOT:-/dev/shm/ttzl-pc/nsis}"
 ttzl_makensis="$ttzl_nsis_root/usr/bin/makensis"
 export NSISDIR="$ttzl_nsis_root/usr/share/nsis"
fi
if [ ! -x "$ttzl_makensis" ]; then
 printf 'NSIS is missing; this build never downloads tools automatically.\n' >&2; exit 2
fi
ttzl_exe="$(realpath -- "$ttzl_exe")"
ttzl_readme="$(realpath -- "$ttzl_readme")"
ttzl_runtime="$(realpath -- "$ttzl_runtime")"
ttzl_output="$(realpath -m -- "$ttzl_output")"
ttzl_build_dir="$(mktemp -d /tmp/ttzl-installer.XXXXXXXX)"
trap 'rm -rf -- "$ttzl_build_dir"' EXIT
python3 "$ttzl_script_dir/runtime_manifest.py" "$ttzl_runtime" "$ttzl_build_dir"
python3 - "$ttzl_script_dir" "$ttzl_build_dir" "$ttzl_exe" "$ttzl_readme" "$ttzl_notices" "$ttzl_version" "$ttzl_output" "$ttzl_runtime" <<'PY'
import json,pathlib,sys
sys.path.insert(0,sys.argv[1])
from runtime_manifest import digest,nsis_source,check_pe_x64
script,plan,exe,readme,notices=map(pathlib.Path,sys.argv[1:6])
output,runtime_root=map(pathlib.Path,sys.argv[7:9])
if output.suffix.lower()!='.exe' or output in (exe,readme,notices) or runtime_root==output or runtime_root in output.parents:
 raise SystemExit('Output must be a separate .exe artifact outside runtime-dir and must not overwrite input files')
payload=[]
for index,path in enumerate((exe,readme,notices)):
 if not path.is_file() or path.is_symlink(): raise SystemExit('Missing/non-regular payload: '+str(path))
 size=path.stat().st_size
 if size>64*1024*1024: raise SystemExit('Launcher/document payload exceeds 64 MiB: '+str(path))
 if index==0: check_pe_x64(path)
 payload.append({'path':str(path),'bytes':size,'sha256':digest(path)})
runtime=json.loads((plan/'runtime-files.json').read_text(encoding='utf-8'))
estimated=(sum(item['bytes'] for item in payload)+runtime['totalBytes']+1023)//1024+128
definitions={'APP_EXE':exe,'APP_README':readme,'APP_NOTICES':notices,'APP_VERSION':sys.argv[6],
 'APP_FILE_VERSION':sys.argv[6]+'.0','APP_ESTIMATED_KB':estimated,'OUTPUT_FILE':plan/'Setup.exe',
 'RUNTIME_INSTALL_INCLUDE':plan/'runtime-install.nsh','RUNTIME_UNINSTALL_INCLUDE':plan/'runtime-uninstall.nsh',
 'RUNTIME_MANIFEST':plan/'runtime-files.json'}
(plan/'build-inputs.nsh').write_text('\n'.join('!define '+key+' "'+nsis_source(value)+'"' for key,value in definitions.items())+'\n',encoding='utf-8')
(plan/'launcher-inputs.json').write_text(json.dumps(payload,ensure_ascii=False,indent=2)+'\n',encoding='utf-8')
PY
python3 "$ttzl_script_dir/verify-installer.py" "$ttzl_script_dir/setup.nsi" --runtime-plan "$ttzl_build_dir"
"$ttzl_makensis" -V3 "-DBUILD_INPUTS_INCLUDE=$ttzl_build_dir/build-inputs.nsh" "$ttzl_script_dir/setup.nsi"
python3 "$ttzl_script_dir/runtime_manifest.py" "$ttzl_runtime" "$ttzl_build_dir" --check
python3 "$ttzl_script_dir/verify-installer.py" "$ttzl_script_dir/setup.nsi" "$ttzl_build_dir/Setup.exe" --runtime-plan "$ttzl_build_dir"
python3 - "$ttzl_script_dir" "$ttzl_build_dir" "$ttzl_output" "$ttzl_runtime" "$ttzl_version" <<'PY'
import datetime,json,pathlib,shutil,sys
sys.path.insert(0,sys.argv[1])
from runtime_manifest import digest
script,plan,output,runtime=map(pathlib.Path,sys.argv[1:5])
payload=json.loads((plan/'launcher-inputs.json').read_text(encoding='utf-8'))
for item in payload:
 if digest(pathlib.Path(item['path']))!=item['sha256']: raise SystemExit('Launcher/documents changed during compilation; rebuild from frozen input')
output.parent.mkdir(parents=True,exist_ok=True)
shutil.move(str(plan/'Setup.exe'),str(output))
def describe(path): return {'path':str(path),'bytes':path.stat().st_size,'sha256':digest(path)}
report={'builtAt':datetime.datetime.now(datetime.timezone.utc).isoformat(),'version':sys.argv[5],
 'installer':describe(output),'payload':payload,'runtimeDirectory':str(runtime),
 'runtime':json.loads((plan/'runtime-files.json').read_text(encoding='utf-8')),
 'script':describe(script/'setup.nsi'),'compression':'zlib','windowsExecutionTested':False,'codeSigned':False,
 'scope':'Current-user launcher plus bundled Lunaria; APK sidecars are copied at install time, never embedded, and installed game APK directories survive uninstall'}
pathlib.Path(str(output)+'.build.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n',encoding='utf-8')
print(json.dumps({'installer':str(output),'sha256':digest(output),'runtimeFiles':len(report['runtime']['files'])},ensure_ascii=False))
PY
