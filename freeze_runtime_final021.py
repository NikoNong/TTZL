"""Prepare the final 0.2.1 runtime candidate without rewriting historical freezes.

Game-level Windows validation is deliberately a separate release record. This
assembler preserves the executed backend evidence and its unsupported scopes.
"""
from pathlib import Path
import argparse
import datetime
import gzip
import hashlib
import importlib.util
import json
import os
import re
import shutil
import struct
import subprocess
import tarfile

PROJECT = Path(__file__).resolve().parent
BUILD = Path('/dev/shm/ttzl-pc/lunaria-win-build')
ORIGIN = Path('/dev/shm/ttzl-pc/lunaria-test/source/release')
VERSION = '0.2.1'
EXPECTED_WIN = '513dc972c4c7fe1d5f46976c55fc69735410dcca48d051bea4335781732aeeed'
GUEST = ['libc-pure.so', 'libm.so', 'libz.so', 'liblunaria_guest.so']
REVIEW_DIRS = ['review-apks-cache-0.2.1', 'review-apks-stored-layout-0.2.1',
              'review-runtime-sync-0.2.1', 'review-runtime-exit-0.2.1',
              'review-runtime-sync-exit-0.2.1', 'review-runtime-win-ipc-0.2.1',
              'review-runtime-win-state-0.2.1', 'review-windows-ipc-fd',
              'review-windows-tiny-runtime']
TEXT_SUFFIXES = {'.c','.cpp','.h','.inc','.s','.py','.java','.xml','.json','.txt','.md','.conf','.sh','.patch','.log'}
EXCLUDED_PARTS = {'cache','profiles','profile','userdata','device-root','__pycache__','.git','prefix','drive_c','runtime','before'}


def sha(path):
    with Path(path).open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def item(path, relative=None):
    path = Path(path)
    return {'path': path.relative_to(relative).as_posix() if relative else str(path),
            'bytes': path.stat().st_size, 'sha256': sha(path)}


def write(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    text = json.dumps(value, indent=2) + '\n'
    if path.exists():
        if path.read_text() == text:
            return
        raise RuntimeError('Refusing to relabel an existing receipt: ' + str(path))
    path.write_text(text)


def load(path):
    return json.loads(Path(path).read_text())


def verify(record):
    path = Path(record['path'])
    expected_size = record.get('bytes', record.get('size'))
    if path.stat().st_size != expected_size or sha(path) != record['sha256']:
        raise RuntimeError('Frozen input changed: ' + str(path))


def source_files(root):
    return [p for p in sorted(root.rglob('*')) if p.is_file() and '__pycache__' not in p.parts and p.suffix != '.pyc']


def copy(source, destination):
    source, destination = Path(source), Path(destination)
    if not source.is_file():
        raise RuntimeError('Missing input: ' + str(source))
    destination.parent.mkdir(parents=True, exist_ok=True)
    if destination.exists():
        if destination.stat().st_size == source.stat().st_size and sha(destination) == sha(source):
            return
        raise RuntimeError('Refusing to overwrite: ' + str(destination))
    shutil.copyfile(source, destination)


def keep_history(meta):
    paths = [BUILD / name for name in ('runtime-freeze.json','lunaria-patch-files.json','release-status.json',
             'build-receipt.json','linux-build-receipt.json','pe-validation.json','soundpool-sync.json',
             'sync-soundpool.py','build.sh','build-linux.sh','record-build.py','record-linux-build.py',
             'create-bundle.py','validate-pe.py')]
    paths += [PROJECT/'freeze_runtime_021.py', PROJECT/'evidence/standalone-runtime/runtime-freeze-0.2.1.json']
    expected = []
    for path in paths:
        label = 'build/'+path.name if path.is_relative_to(BUILD) else 'project/'+path.relative_to(PROJECT).as_posix()
        copy(path, meta/'historical'/label)
        expected.append(item(path))
    saved = meta/'historical-inputs.json'
    if saved.exists():
        if load(saved) != expected:
            raise RuntimeError('Historical bytes changed since initial preparation')
    else:
        write(saved, expected)
    return expected


def check_reviews():
    review = PROJECT/'review-runtime-win-ipc-0.2.1/final-integration-review.json'
    integrated = load(review)
    if not integrated['requiredWindowsBackendChecksPassed']:
        raise RuntimeError('Windows backend regression incomplete')
    candidate = load(integrated['fullBuildAndSourceReview']['path'])
    verify(integrated['fullBuildAndSourceReview'])
    for record in [candidate['executable'], candidate['buildScript'], *candidate['source']]:
        verify(record)
    if candidate['executable']['sha256'] != EXPECTED_WIN:
        raise RuntimeError('Unexpected final Windows executable')
    for name in ('fd','processState','androidActivityAndJNI'):
        verify(integrated['evidence'][name])
    tiny = load(integrated['evidence']['androidActivityAndJNI']['path'])
    if tiny['runtimeSHA256'] != EXPECTED_WIN or not tiny['requestedActivityAndJNIChecksPassed']:
        raise RuntimeError('Android component evidence does not match final Windows executable')
    # The additional provider probe is not silently promoted to a passing test.
    if tiny['fullFixturePassed'] or not tiny['providerFileDescriptorCheck']['knownUnsupportedAPI']:
        raise RuntimeError('Unexpected provider support scope')
    return integrated, candidate


def prepare_sources(meta, candidate):
    names = {i['path'] for i in load(BUILD/'lunaria-patch-files.json')}
    names |= {Path(i['path']).relative_to(BUILD/'source').as_posix() for i in candidate['deltaAgainstPreviousBuild']}
    if len(names) != 28:
        raise RuntimeError('Expected the explicit 28-file production patch union')
    manifest = []
    for name in sorted(names):
        record = item(BUILD/'source'/name, BUILD/'source')
        for root in [ORIGIN, BUILD/'linux-source']:
            if name.startswith('test/') and root == BUILD/'linux-source':
                continue
            other = root/name
            if not other.is_file() or sha(other) != record['sha256']:
                raise RuntimeError('Unsynchronized production source: '+str(other))
        manifest.append(record)
    write(meta/'lunaria-patch-files-final-0.2.1.json', manifest)
    all_sources = [item(path, BUILD/'source') for path in source_files(BUILD/'source')]
    write(meta/'source-files-final-0.2.1.json', all_sources)
    # New synchronizer, rather than altering the old 19-file script/receipt.
    sync = '''#!/usr/bin/env python3
from pathlib import Path
import argparse,hashlib,json,shutil
p=argparse.ArgumentParser();p.add_argument('--origin',type=Path,required=True);p.add_argument('--target',type=Path,required=True);p.add_argument('--manifest',type=Path,default=Path(__file__).with_name('lunaria-patch-files-final-0.2.1.json'));a=p.parse_args()
rows=json.loads(a.manifest.read_text())
for r in rows:
 f=a.origin/r['path']
 if f.stat().st_size!=r['bytes'] or hashlib.sha256(f.read_bytes()).hexdigest()!=r['sha256']:raise RuntimeError('Frozen source changed: '+str(f))
for r in rows:
 f=a.target/r['path'];f.parent.mkdir(parents=True,exist_ok=True);shutil.copyfile(a.origin/r['path'],f)
print('Copied',len(rows),'explicit source inputs')
'''
    target = meta/'sync-runtime-final-0.2.1.py'
    if target.exists() and target.read_text() != sync:
        raise RuntimeError('Synchronizer changed')
    target.write_text(sync)
    return manifest, all_sources


def prepare_linux_driver():
    source = PROJECT/'review-runtime-sync-exit-0.2.1/build-linux.sh'
    text = source.read_text()
    text = text.replace('task_root=/dev/shm/ttzl-pc/lunaria-win-build', 'task_root=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)')
    text = text.replace('test_root=/dev/shm/ttzl-pc/lunaria-test', 'test_root=${LUNARIA_TEST_ROOT:-/dev/shm/ttzl-pc/lunaria-test}')
    text = text.replace('target=${1:-exe}', 'target=${1:-all}\nif [ "$target" = all ]; then\n  "$0" jvm\n  "$0" exe\n  exit 0\nfi')
    text = text.replace('  dynarmic) make_target=dynarmic-build ;;', '  jvm) make_target=runtime/libjvm.so ;;\n  dynarmic) make_target=dynarmic-build ;;')
    text = text.replace('lunaria-sync-exit-candidate', 'lunaria-final-0.2.1')
    text = text.replace('${LUNARIA_LINUX_JVM:-$test_root/source/release/runtime/libjvm.so}', '${LUNARIA_LINUX_JVM:-$task_root/linux-source/runtime/libjvm.so}')
    text = text.replace('[dynarmic|objects|exe]', '[all|jvm|dynarmic|objects|exe]')
    driver = BUILD/'build-linux-final-0.2.1.sh'
    if driver.exists() and driver.read_text() != text:
        raise RuntimeError('Final Linux build driver changed')
    driver.write_text(text); driver.chmod(0o755)
    return driver


def build_linux(meta):
    driver = prepare_linux_driver()
    receipt = meta/'linux-build-final-0.2.1.json'
    inputs = [item(path) for path in source_files(BUILD/'linux-source') if path.name == 'Makefile' or path.is_relative_to(BUILD/'linux-source/src')]
    if receipt.exists():
        data = load(receipt)
        if data['sourceInputs'] != inputs or data['buildScript'] != item(driver):
            raise RuntimeError('Linux source/driver changed after final build')
        verify(data['executable']); verify(data['jvm']); return data
    executable = BUILD/'linux-obj/lunaria-final-0.2.1'
    jvm = BUILD/'linux-source/runtime/libjvm.so'
    # These are new task-owned outputs, never the live/original executable or JVM.
    executable.unlink(missing_ok=True); jvm.unlink(missing_ok=True)
    n = len(list(meta.glob('linux-build-attempt-*.log'))) + 1
    log = meta/f'linux-build-attempt-{n}.log'
    started = datetime.datetime.now(datetime.timezone.utc).isoformat()
    with log.open('wb') as stream:
        completed = subprocess.run([str(driver)], stdout=stream, stderr=subprocess.STDOUT)
    if completed.returncode:
        raise RuntimeError('Linux build failed; retained log '+str(log))
    if inputs != [item(Path(row['path'])) for row in inputs]:
        raise RuntimeError('Linux source changed during build')
    for path in [executable,jvm]:
        header = path.read_bytes()[:20]
        if header[:6] != b'\x7fELF\x02\x01' or struct.unpack_from('<H',header,18)[0] != 62:
            raise RuntimeError('Expected x86_64 ELF: '+str(path))
    env = os.environ.copy()
    env['LD_LIBRARY_PATH'] = ':'.join(['/dev/shm/ttzl-pc/lunaria-test/deps/usr/lib/x86_64-linux-gnu',
        str(BUILD/'linux-source/runtime'),'/dev/shm/ttzl-pc/lunaria-test/lunaria-2026-11-24-linux-x86_64/runtime',env.get('LD_LIBRARY_PATH','')])
    help_log = meta/'linux-final-help.log'
    with help_log.open('wb') as stream:
        result = subprocess.run([str(executable),'--help'],stdout=stream,stderr=subprocess.STDOUT,env=env,timeout=30)
    if result.returncode:
        raise RuntimeError('Fresh Linux CLI validation failed: '+str(help_log))
    data = {'executable':item(executable),'jvm':item(jvm),'sourceInputs':inputs,'buildScript':item(driver),
        'startedAt':started,'buildExitCode':0,'buildLog':item(log),'helpExitCode':0,'helpLog':item(help_log),
        'compiler':subprocess.check_output(['g++','--version'],text=True).splitlines()[0],
        'dynamicDependencies':subprocess.check_output(['readelf','-d',str(executable)],text=True),
        'dynarmicArchives':[item(path) for path in sorted((BUILD/'linux-obj/dynarmic').rglob('*.a'))],
        'scope':'Fresh isolated Linux executable and JVM build plus CLI execution. This receipt does not claim a new full game session.'}
    write(receipt,data)
    return data


def validate_pe(meta, executable):
    tc = BUILD/'tools/llvm-mingw-20261202-ucrt-ubuntu-22.04-x86_64'
    tool = tc/'bin/x86_64-w64-mingw32-objdump'
    spec = importlib.util.spec_from_file_location('upstream_windows_bundle_final',BUILD/'source/scripts/bundle-windows.py')
    upstream = importlib.util.module_from_spec(spec); spec.loader.exec_module(upstream)
    index = {}
    for directory in [tc/'x86_64-w64-mingw32/bin',BUILD/'deps/ucrt64/bin',tc/'bin']:
        for path in directory.glob('*.dll'):index.setdefault(path.name.lower(),path)
    queue,seen,files = [Path(executable)],set(),[]
    while queue:
        path=queue.pop()
        if path.resolve() in seen:continue
        seen.add(path.resolve())
        output=subprocess.check_output([str(tool),'-p',str(path)],text=True)
        if not re.search(r'file format (?:pei|coff)-x86-64\b',output):raise RuntimeError('Wrong PE architecture: '+str(path))
        imports=re.findall(r'DLL Name:\s*(\S+)',output)
        for name in imports:
            key=name.lower()
            if key in upstream.SYSTEM_DLLS or key.startswith(('api-ms-win-','ext-ms-win-')):continue
            if key not in index:raise RuntimeError(f'{path.name}: missing PE import {name}')
            queue.append(index[key])
        files.append({**item(path),'name':'lunaria.exe' if path==Path(executable) else path.name,'imports':imports})
    data={'passed':True,'scope':'Final PE32+ x86_64 recursive import closure; actual execution is bound separately',
          'objdump':item(tool.resolve()),'files':files,'totalBytes':sum(x['bytes'] for x in files)}
    write(meta/'pe-validation-final-0.2.1.json',data)
    return data


def collect_reviews(meta):
    files=[]
    for name in REVIEW_DIRS:
        root=PROJECT/name
        if not root.is_dir():raise RuntimeError('Missing review directory '+str(root))
        for path in sorted(root.rglob('*')):
            rel=path.relative_to(root)
            if any(p in EXCLUDED_PARTS or p=='data' or p.startswith('data-') for p in rel.parts):continue
            if not path.is_file() or path.is_symlink():continue
            if path.suffix.lower() not in TEXT_SUFFIXES and path.name!='Makefile':continue
            if path.stat().st_size>32<<20:raise RuntimeError('Unexpected large review '+str(path))
            destination=meta/'reviews'/name/rel
            copy(path,destination);files.append(item(destination,meta))
    write(meta/'review-materials.json',files)


def archive_sources(destination,meta,freeze,all_sources):
    members={}
    for directory in ['source','third-party-sources','legal-inputs']:
        for path in source_files(BUILD/directory):members[directory+'/'+path.relative_to(BUILD/directory).as_posix()]=path
    for path in BUILD.glob('*-provenance.json'):members[path.name]=path
    for name in ['prepare-dependencies.py','prepare-legal.py','inspect-framework.py','README-REBUILD.txt','BUILD-NOTES.txt','THIRD-PARTY-NOTICES.txt','framework-review.json']:
        members[name]=BUILD/name
    for path in (BUILD/'patches').glob('*.patch'):members['patches/'+path.name]=path
    for path in source_files(BUILD/'verification'):members['verification/historical/'+path.relative_to(BUILD/'verification').as_posix()]=path
    for path in source_files(meta):
        # Do not recursively include the tar/PE/runtime outputs or future delivery records.
        if path.suffix in ('.exe','.o','.gz'):continue
        members['verification/final-0.2.1/'+path.relative_to(meta).as_posix()]=path
    members['freeze_runtime_final021.py']=Path(__file__)
    members['build-linux-final-0.2.1.sh']=BUILD/'build-linux-final-0.2.1.sh'
    members['sync-runtime-final-0.2.1.py']=meta/'sync-runtime-final-0.2.1.py'
    members['lunaria-patch-files-final-0.2.1.json']=meta/'lunaria-patch-files-final-0.2.1.json'
    # Relocatable rebuild helper; the actual executed script remains in the review.
    windows=(PROJECT/'review-runtime-win-ipc-0.2.1/build-windows.sh').read_text().replace(
        'task_root=/dev/shm/ttzl-pc/lunaria-win-build','task_root=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)')
    helper=meta/'build-windows-final-0.2.1.sh';helper.write_text(windows);helper.chmod(0o755)
    members['build-windows-final-0.2.1.sh']=helper
    instructions=meta/'FINAL-REBUILD.txt'
    instructions.write_text('Final 0.2.1 source/build record\n\n'
        'source/ is the complete exact Windows production source (including the Windows IPC, FD, process registry and JNI fixes).\n'
        'Prepare the pinned toolchain/dependencies described in README-REBUILD.txt and the provenance records.\n'
        'Run ./build-windows-final-0.2.1.sh exe from this root. Output: obj/lunaria-win-ipc-candidate.exe.\n'
        'The Linux validation helper additionally needs linux-source/, Linux dependencies and LUNARIA_TEST_ROOT as documented by its actual script.\n'
        'Old build/freeze/status records are retained under verification/final-0.2.1/historical. They describe historical builds, not this executable.\n'
        'The new final freeze and tested scope are under verification/final-0.2.1. Windows tests ran through Wine; physical Windows and complete game QA are separate release records.\n'
        'Rebuilding or modifying these sources does not transfer the old test results to a new executable. Re-run the validation for a changed build.\n',encoding='utf-8')
    members['FINAL-REBUILD.txt']=instructions
    destination.parent.mkdir(parents=True,exist_ok=True)
    if destination.exists():raise RuntimeError('Refusing to overwrite source archive')
    with destination.open('xb') as raw,gzip.GzipFile(fileobj=raw,mode='wb',mtime=0,filename='') as gz:
        with tarfile.open(fileobj=gz,mode='w|',dereference=True) as archive:
            for name,path in sorted(members.items()):
                info=archive.gettarinfo(str(path),arcname='lunaria-runtime-source/'+name)
                info.uid=info.gid=0;info.uname=info.gname='';info.mtime=0
                with path.open('rb') as stream:archive.addfile(info,stream)
    # Verify exactly the source members that the outer packager will require.
    with tarfile.open(destination,'r:gz') as archive:
        for row in all_sources:
            member=archive.getmember('lunaria-runtime-source/source/'+row['path'])
            if not member.isfile() or member.size!=row['bytes']:raise RuntimeError('Wrong archived source '+row['path'])
            with archive.extractfile(member) as stream:actual=hashlib.file_digest(stream,'sha256').hexdigest()
            if actual!=row['sha256']:raise RuntimeError('Archived source changed '+row['path'])


def bundle(output,pe,archive):
    if output.exists():raise RuntimeError('Refusing to overwrite bundle '+str(output))
    output.mkdir(parents=True)
    for row in pe['files']:verify(row);copy(row['path'],output/row['name'])
    for name in GUEST:
        path=BUILD/'upstream-assets/syslib-arm64'/name;header=path.read_bytes()[:20]
        if header[:6]!=b'\x7fELF\x02\x01' or struct.unpack_from('<H',header,18)[0]!=183:raise RuntimeError('Invalid ARM64 guest library')
        copy(path,output/'syslib-arm64'/name)
    copy(BUILD/'source/lunaria.conf.sample',output/'lunaria.conf.sample')
    for path in (BUILD/'source/keymaps').glob('*.conf'):copy(path,output/'keymaps'/path.name)
    for path in source_files(BUILD/'source'):
        if path.name.lower().startswith(('license','copying','copyright','notice')):copy(path,output/'licenses/lunaria'/path.relative_to(BUILD/'source'))
    for source,dest in [(BUILD/'deps/ucrt64/share/licenses','msys2'),(BUILD/'upstream-assets/licenses','upstream-runtime')]:
        shutil.copytree(source,output/'licenses'/dest)
    fixed=[(BUILD/'tools/llvm-mingw-20261202-ucrt-ubuntu-22.04-x86_64/LICENSE.TXT','licenses/llvm-mingw/LICENSE.TXT'),
           (BUILD/'tools/host/usr/share/doc/libboost1.83-dev/copyright','licenses/boost/copyright'),
           (BUILD/'third-party-sources/libgnurx/COPYING.LIB','licenses/libgnurx/COPYING.LIB'),
           (BUILD/'THIRD-PARTY-NOTICES.txt','THIRD-PARTY-NOTICES.txt'),(BUILD/'source/LICENSE','LICENSE'),
           (archive,'sources/lunaria-corresponding-source.tar.gz')]
    for source,dest in fixed:copy(source,output/dest)
    for directory in ['android-build-tools-34','bionic','android-zlib']:shutil.copytree(BUILD/'legal-inputs'/directory,output/'licenses'/directory)
    (output/'runtime').mkdir()
    (output/'runtime/README.txt').write_text('Windows JVM and Android compatibility code are linked into lunaria.exe. Keep this directory with the runtime.\n')
    files=[item(path,output) for path in source_files(output)]
    if any('openh264' in x['path'].lower() for x in files):raise RuntimeError('Excluded OpenH264 in bundle')
    write(output/'bundle-manifest.json',{'version':VERSION,'executableSHA256':EXPECTED_WIN,'files':files,
        'scope':'Candidate runtime with exact corresponding source and actual backend Wine evidence; complete game QA is recorded externally.',
        'excludes':['APKs','profiles','saves','credentials','SDK/framework resources','browser','OpenH264']})
    return [item(path,output) for path in source_files(output)]


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('--create',action='store_true');args=parser.parse_args()
    meta=BUILD/'final-0.2.1-release';output=BUILD/'bundle-0.2.1-release';archive=BUILD/'artifacts/lunaria-corresponding-source-0.2.1-release.tar.gz'
    if not args.create:
        print(json.dumps({'bundle':str(output),'sourceArchive':str(archive),'metadata':str(meta),'action':'--create verifies, builds isolated Linux outputs, and writes new final records; historical files are never overwritten'},indent=2));return
    evidence=PROJECT/'evidence/standalone-runtime';delivery_path=evidence/'runtime-delivery-0.2.1.json'
    if delivery_path.exists():
        delivery=load(delivery_path);verify(delivery['correspondingSource']);verify(delivery['windowsExecutable'])
        for row in delivery['bundleFiles']:verify({**row,'path':str(output/row['path'])})
        print('Existing final candidate is unchanged:',delivery_path);return
    meta.mkdir(parents=True,exist_ok=True)
    historical=keep_history(meta)
    integrated,candidate=check_reviews()
    patches,all_sources=prepare_sources(meta,candidate)
    linux=build_linux(meta)
    pe=validate_pe(meta,candidate['executable']['path'])
    collect_reviews(meta)
    freeze={'version':VERSION,'scope':'Final runtime candidate preparation. Backend/Activity/JNI Wine checks passed within recorded scope; full game/physical Windows QA remains separate.',
        'patchFileCount':len(patches),'sourceFileCount':len(all_sources),'patchManifest':item(meta/'lunaria-patch-files-final-0.2.1.json'),
        'sourceManifest':item(meta/'source-files-final-0.2.1.json'),'windowsExecutable':candidate['executable'],
        'linuxExecutable':linux['executable'],'linuxJVM':linux['jvm'],'linuxBuildReview':item(meta/'linux-build-final-0.2.1.json'),
        'windowsBackendReview':item(PROJECT/'review-runtime-win-ipc-0.2.1/final-integration-review.json'),
        'peValidation':item(meta/'pe-validation-final-0.2.1.json'),'historicalInputs':historical,
        'tinyActivityAndJNIChecksPassed':True,'tinyProviderProbePassed':False,'unsupportedAPI':'ContentResolver.openFileDescriptor(Uri,String)',
        'windowsExecutedThroughWine':True,'nativeWindowsMachineTested':False,'fullGameSessionValidated':False,
        'packagingAllowed':True,'status':'candidate_ready_for_release_game_qa'}
    write(meta/'runtime-freeze-final-0.2.1.json',freeze)
    archive_sources(archive,meta,freeze,all_sources)
    files=bundle(output,pe,archive)
    for row in historical:verify(row)
    for row in all_sources:verify({**row,'path':str(BUILD/'source'/row['path'])})
    copy(meta/'runtime-freeze-final-0.2.1.json',evidence/'runtime-freeze-final-0.2.1.json')
    copy(meta/'lunaria-patch-files-final-0.2.1.json',evidence/'lunaria-patch-files-final-0.2.1.json')
    delivery={'version':VERSION,'bundle':str(output),'windowsExecutable':candidate['executable'],
        'correspondingSource':item(archive),'sourceFiles':all_sources,'bundleFiles':files,
        'bundleManifest':item(output/'bundle-manifest.json'),'freeze':item(evidence/'runtime-freeze-final-0.2.1.json'),
        'linuxExecutable':linux['executable'],'linuxJVM':linux['jvm'],
        'backendChecksPassed':True,'completeWindowsGameQA':'pending separate release review','nativeWindowsMachineTested':False}
    write(delivery_path,delivery)
    print(json.dumps({'bundle':str(output),'correspondingSource':item(archive),'windowsExecutable':candidate['executable'],
                      'linuxExecutable':linux['executable'],'delivery':item(delivery_path),'freeze':item(evidence/'runtime-freeze-final-0.2.1.json')},indent=2))

if __name__=='__main__':main()
