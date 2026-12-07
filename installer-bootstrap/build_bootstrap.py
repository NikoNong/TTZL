#!/usr/bin/env python3
"""Build a GUI Windows wrapper around an unchanged, receipted NSIS installer.
The NSIS installer and original APK remain byte-for-byte unchanged payloads.
"""
import argparse,hashlib,json,os,pathlib,re,shutil,struct,subprocess,tempfile
ROOT=pathlib.Path(__file__).resolve().parent
MAGIC=b'TTZLDESKTOPSFX1\0'
assert len(MAGIC)==16
FOOTER=struct.Struct('<16sIIQQQQQ')
APK_SHA='67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947'
APK_BYTES=2721091488

def digest(path):
 h=hashlib.sha256()
 with path.open('rb') as f:
  for chunk in iter(lambda:f.read(4<<20),b''):h.update(chunk)
 return h.hexdigest()

def verify_gui_pe(path):
 with path.open('rb') as f:
  dos=f.read(64)
  if dos[:2]!=b'MZ':raise ValueError('Missing DOS header')
  f.seek(struct.unpack_from('<I',dos,60)[0]);pe=f.read(96)
 if pe[:4]!=b'PE\0\0' or struct.unpack_from('<H',pe,4)[0]!=0x8664 or struct.unpack_from('<H',pe,24)[0]!=0x20b or struct.unpack_from('<H',pe,24+68)[0]!=2:raise ValueError('Bootstrap must be Windows x64 GUI PE')

def main():
 p=argparse.ArgumentParser()
 p.add_argument('--setup',type=pathlib.Path,required=True)
 p.add_argument('--setup-receipt',type=pathlib.Path)
 p.add_argument('--apk',type=pathlib.Path,required=True)
 p.add_argument('--version',required=True)
 p.add_argument('--output',type=pathlib.Path,required=True)
 p.add_argument('--go',default=str(pathlib.Path('/dev/shm/ttzl-pc/toolchain/go/bin/go')) if pathlib.Path('/dev/shm/ttzl-pc/toolchain/go/bin/go').is_file() else 'go')
 p.add_argument('--stub-only',action='store_true',help='Cross-compile only; this file is not an installable release')
 a=p.parse_args();a.setup=a.setup.resolve();a.apk=a.apk.resolve();a.output=a.output.absolute()
 if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+',a.version):raise ValueError('Version must be x.y.z')
 if a.output.exists() or a.output.resolve() in (a.setup,a.apk):raise ValueError('Refusing to overwrite an existing file')
 receipt_path=a.setup_receipt or pathlib.Path(str(a.setup)+'.build.json');receipt=json.loads(receipt_path.read_text())
 if receipt['version']!=a.version:raise ValueError('NSIS receipt version differs from requested release')
 signed=receipt['installer'];setup_size=a.setup.stat().st_size;setup_sha=digest(a.setup)
 if setup_size!=signed['bytes'] or setup_sha!=signed['sha256']:raise ValueError('NSIS bytes changed after its build receipt')
 if a.apk.stat().st_size!=APK_BYTES or digest(a.apk)!=APK_SHA:raise ValueError('Original APK identity differs from the approved source')
 entries=[dict(path='Setup.exe',offset=0,bytes=setup_size,sha256=setup_sha),dict(path='游戏包/ttzl/TTZL.apk',offset=setup_size,bytes=APK_BYTES,sha256=APK_SHA)]
 manifest={'schema':1,'product':'TTZL Desktop','version':a.version,'payloadBytes':setup_size+APK_BYTES,'files':entries}
 raw=json.dumps(manifest,ensure_ascii=False,sort_keys=True,separators=(',',':')).encode('utf-8');manifest_sha=hashlib.sha256(raw).hexdigest()
 a.output.parent.mkdir(parents=True,exist_ok=True)
 env=dict(os.environ,GOOS='windows',GOARCH='amd64',CGO_ENABLED='0');env.setdefault('GOCACHE','/dev/shm/ttzl-pc/gocache')
 with tempfile.TemporaryDirectory(prefix='.ttzl-bootstrap-build-',dir=a.output.parent) as work:
  work=pathlib.Path(work);stub=work/'bootstrap.exe'
  cmd=[a.go,'build','-trimpath','-buildvcs=false','-ldflags','-H=windowsgui -s -w -X main.expectedManifestSHA='+manifest_sha,'-o',str(stub),'.']
  subprocess.run(cmd,cwd=ROOT,env=env,check=True);verify_gui_pe(stub)
  stub_size=stub.stat().st_size;stub_sha=digest(stub);output_hash=hashlib.sha256();total=0
  temporary=work/'complete.exe'
  if a.stub_only:
   shutil.copyfile(stub,temporary);total=stub_size;output_sha=stub_sha
  else:
   total_size=stub_size+manifest['payloadBytes']+len(raw)+FOOTER.size
   if shutil.disk_usage(a.output.parent).free<total_size+(32<<20):raise ValueError('Not enough disk space for the complete installer')
   with temporary.open('xb') as out:
    for source,expected_size,expected_sha in [(stub,stub_size,stub_sha),(a.setup,setup_size,setup_sha),(a.apk,APK_BYTES,APK_SHA)]:
     h=hashlib.sha256();n=0
     with source.open('rb') as incoming:
      for block in iter(lambda:incoming.read(4<<20),b''):out.write(block);output_hash.update(block);h.update(block);n+=len(block)
     if n!=expected_size or h.hexdigest()!=expected_sha:raise ValueError('A payload input changed during assembly')
     total+=n
    footer=FOOTER.pack(MAGIC,1,0,stub_size,manifest['payloadBytes'],total,len(raw),total_size)
    out.write(raw);out.write(footer);output_hash.update(raw);output_hash.update(footer);total+=len(raw)+len(footer);out.flush();os.fsync(out.fileno())
   if total!=total_size:raise ValueError('Installer size mismatch')
   output_sha=output_hash.hexdigest()
  # Same-volume exclusive commit; no partial or prior output can be overwritten.
  os.link(temporary,a.output)
 report={'version':a.version,'assembled':not a.stub_only,'publishablePackaging':not a.stub_only,'windowsExecutionTested':False,'subsystem':'Windows GUI','architecture':'amd64','manifestSHA256':manifest_sha,'manifest':manifest,'stub':{'bytes':stub_size,'sha256':stub_sha},'installer':{'path':str(a.output),'bytes':total,'sha256':output_sha},'payloadSources':{'setup':str(a.setup),'apk':str(a.apk)},'setupReceiptSHA256':digest(receipt_path),'payloadBytesUnchanged':True,'nsisImplementationChanged':False,'temporaryFilePolicy':'fresh per-run OS temp directory; remove only that directory after installer exits'}
 pathlib.Path(str(a.output)+'.build.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
 pathlib.Path(str(a.output)+'.manifest.json').write_bytes(raw)
 print(json.dumps({k:report[k] for k in ('version','assembled','windowsExecutionTested','manifestSHA256','installer')},ensure_ascii=False))

if __name__=='__main__':main()
