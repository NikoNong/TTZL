"""Build 0.2.1 artifacts one at a time; all multi-GB reads are streamed."""
import argparse
import hashlib
import json
from pathlib import Path
import tarfile
import zipfile

ROOT = Path(__file__).resolve().parent
VERSION = '0.2.1'


def digest(path):
    with Path(path).open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def verify_file(path, expected):
    path = Path(path)
    if path.stat().st_size != expected['bytes'] or digest(path) != expected['sha256']:
        raise ValueError('Frozen input changed: ' + str(path))


def inventory(path, kind):
    path = Path(path)
    parts, full = [], hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(8 << 20), b''):
            full.update(block)
            parts.append({'bytes': len(block), 'sha256': hashlib.sha256(block).hexdigest()})
    suffixes = {'pc-portable': ('zip', 'application/zip'),
                'pc-setup': ('exe', 'application/vnd.microsoft.portable-executable'),
                'pc-source': ('zip', 'application/zip'), 'pc-video': ('mp4', 'video/mp4'),
                'pc-crownless': ('apks', 'application/zip')}
    ext, mime = suffixes[kind]
    route = '/pc-demo.mp4' if kind == 'pc-video' else '/' + kind + '.' + ext
    return {'fileName': path.name, 'downloadPath': route, 'contentType': mime,
            'bytes': path.stat().st_size, 'sha256': full.hexdigest(),
            'partBytes': 8 << 20, 'parts': parts}


def portable(output, runtime, docs):
    receipt = json.loads((ROOT / 'next-installer/TTZL-Desktop-Inner-Setup.exe.build.json').read_text())
    if receipt['version'] != VERSION:
        raise ValueError('Wrong installer version')
    setup = ROOT / 'next-installer/TTZL-Desktop-Inner-Setup.exe'
    verify_file(setup, receipt['installer'])
    for item in receipt['payload']:
        verify_file(item['path'], item)
    actual = {p.relative_to(runtime).as_posix() for p in runtime.rglob('*') if p.is_file()}
    if actual != {item['path'] for item in receipt['runtime']['files']}:
        raise ValueError('Runtime inventory changed')
    for item in receipt['runtime']['files']:
        verify_file(runtime / item['path'], item)
    apk = Path('/dev/shm/ttzl-pc/original/latest-input.apk')
    verify_file(apk, {'bytes': 2721091488, 'sha256': '67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947'})
    base = 'TTZL Desktop/'
    with zipfile.ZipFile(output, 'x', compression=zipfile.ZIP_DEFLATED, compresslevel=6, allowZip64=True) as out:
        out.write(ROOT / 'next-launcher/TTZL-Desktop.exe', base + 'TTZL-Desktop.exe')
        # The small inner installer uses the adjacent APK; do not duplicate
        # the 2.7 GB APK by embedding the self-extracting installer in this ZIP.
        out.write(setup, base + '安装到电脑.exe')
        for name in ('使用说明.txt', '交付检查.txt'):
            out.write(docs / name, base + name)
        out.write(ROOT / 'next-installer/THIRD-PARTY-NOTICES.txt', base + '第三方许可.txt')
        out.write(ROOT / 'Go-LICENSE.txt', base + 'Go-LICENSE.txt')
        out.writestr(base + '游戏包/crownless/放入游戏包.txt',
                     '把 Crownless 的完整 APKS 放在这里，或在主页选择 Crownless 后点“导入 / 更新”。不需要解压 APKS。\n')
        for path in sorted(runtime.rglob('*')):
            if path.is_file():
                out.write(path, base + 'runtime/' + path.relative_to(runtime).as_posix())
        out.write(apk, base + '游戏包/ttzl/TTZL.apk', compress_type=zipfile.ZIP_STORED)


def source(output, runtime_source, docs):
    delivery = json.loads((ROOT / 'evidence/standalone-runtime/runtime-delivery-0.2.1.json').read_text())
    verify_file(runtime_source, delivery['correspondingSource'])
    required = {entry['path']: entry for entry in delivery['sourceFiles']}
    with tarfile.open(runtime_source, 'r:gz') as archive:
        for name, expected in required.items():
            member = archive.getmember('lunaria-runtime-source/source/' + name)
            if not member.isfile() or member.size != expected['bytes']:
                raise ValueError('Wrong corresponding source member: ' + name)
            with archive.extractfile(member) as stream:
                actual_hash = hashlib.file_digest(stream, 'sha256').hexdigest()
            if actual_hash != expected['sha256']:
                raise ValueError('Stale corresponding source member: ' + name)
    validations = json.loads((ROOT / 'evidence/runtime-validation-files-0.2.1.json').read_text())
    for item in validations['files']:
        verify_file(ROOT / item['path'], item)
    with zipfile.ZipFile(output, 'x', compression=zipfile.ZIP_DEFLATED, compresslevel=6, allowZip64=True) as out:
        base = 'TTZL-Desktop-Source/'
        for directory, destination in [('next-launcher', 'launcher'), ('next-installer', 'installer'),
                                       ('installer-bootstrap', 'installer-bootstrap')]:
            for path in sorted((ROOT / directory).rglob('*')):
                if not path.is_file() or path.suffix in ('.exe', '.pyc') or '__pycache__' in path.parts:
                    continue
                out.write(path, base + destination + '/' + path.relative_to(ROOT / directory).as_posix())
        for name in ('使用说明.txt', '交付检查.txt', 'build-source.txt'):
            out.write(docs / name, base + name)
        out.write(ROOT / 'Go-LICENSE.txt', base + 'Go-LICENSE.txt')
        out.write(Path(__file__), base + 'package_release_021.py')
        out.write(ROOT / 'freeze_runtime_final021.py', base + 'freeze_runtime_final021.py')
        out.write(ROOT / 'collect_runtime_evidence021.py', base + 'collect_runtime_evidence021.py')
        out.write(runtime_source, base + 'lunaria-corresponding-source.tar.gz', compress_type=zipfile.ZIP_STORED)
        for name in ('go-toolchain.json', 'save-format-audit.json', 'save-format-audit.md',
                     'save-ui-four-paths-0.2.1.json', 'launcher-build-0.2.1.json',
                     'standalone-runtime/runtime-freeze-0.2.1.json',
                     'standalone-runtime/runtime-freeze-final-0.2.1.json',
                     'standalone-runtime/runtime-delivery-0.2.1.json',
                     'runtime-validation-files-0.2.1.json',
                     'standalone-runtime/save-compat-real-window-validation.json'):
            out.write(ROOT / 'evidence' / name, base + 'evidence/' + name)
        for item in validations['files']:
            out.write(ROOT / item['path'], base + 'evidence/' + item['path'])


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('mode', choices=['portable', 'source', 'metadata'])
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--runtime', type=Path)
    parser.add_argument('--runtime-source', type=Path)
    parser.add_argument('--docs', type=Path)
    parser.add_argument('--kind', choices=['pc-portable', 'pc-setup', 'pc-source', 'pc-video', 'pc-crownless'])
    parser.add_argument('--file', type=Path)
    args = parser.parse_args()
    if args.mode == 'portable':
        portable(args.output, args.runtime, args.docs)
    elif args.mode == 'source':
        source(args.output, args.runtime_source, args.docs)
    else:
        result = inventory(args.file, args.kind)
        args.output.write_text(json.dumps(result, indent=2) + '\n')
        print(json.dumps({k: result[k] for k in ('fileName', 'bytes', 'sha256')}))


if __name__ == '__main__':
    main()
