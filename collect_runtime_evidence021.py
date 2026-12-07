"""Freeze an explicit inventory of reproducible runtime validation material."""
from pathlib import Path
import argparse
import hashlib
import json

ROOT = Path(__file__).resolve().parent
REVIEWS = [
    'review-apks-cache-0.2.1', 'review-apks-stored-layout-0.2.1',
    'review-runtime-sync-0.2.1', 'review-runtime-exit-0.2.1',
    'review-runtime-sync-exit-0.2.1', 'review-runtime-win-ipc-0.2.1',
    'review-runtime-win-state-0.2.1', 'review-windows-ipc-fd',
]
TEXT_SUFFIXES = {'.c', '.cpp', '.h', '.inc', '.s', '.py', '.java', '.xml',
                 '.json', '.txt', '.md', '.conf', '.sh', '.patch', '.log'}
PRIVATE_PARTS = {'cache', 'profiles', 'profile', 'userdata', 'device-root',
                 '__pycache__', '.git', 'wine-prefix', 'prefix', 'drive_c', 'home', 'test-home',
                 'relay-state', 'transport-profile', 'browser-profile', 'private'}


def describe(path):
    with path.open('rb') as stream:
        digest = hashlib.file_digest(stream, 'sha256').hexdigest()
    return {'path': path.relative_to(ROOT).as_posix(), 'bytes': path.stat().st_size,
            'sha256': digest}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--review', action='append', default=[],
                        help='Additional reviewed directory relative to tt zl project')
    parser.add_argument('--file', action='append', default=[],
                        help='Additional explicit receipt relative to tt zl project')
    args = parser.parse_args()
    files = {}
    for directory in REVIEWS + args.review:
        root = ROOT / directory
        if not root.is_dir() or not root.resolve().is_relative_to(ROOT):
            raise RuntimeError('Missing or external evidence directory: ' + directory)
        for path in root.rglob('*'):
            relative = path.relative_to(root)
            if any(part in PRIVATE_PARTS or part == 'data' or part.startswith(('data-', 'relay-', 'transport-profile'))
                   for part in relative.parts):
                continue
            if directory == 'review-windows-tiny-runtime' and relative.parts[0] == 'runtime':
                continue
            if relative.parts[0] == 'runtime' or relative.parts[0].startswith('runtime-'):
                continue
            if not path.is_file() or path.is_symlink():
                continue
            if path.suffix.lower() not in TEXT_SUFFIXES and path.name != 'Makefile':
                continue
            if path.stat().st_size > 32 << 20:
                raise RuntimeError('Review unusually large evidence explicitly: ' + str(path))
            files[path.relative_to(ROOT).as_posix()] = describe(path)
    for name in args.file:
        path = ROOT / name
        if not path.is_file() or path.is_symlink() or not path.resolve().is_relative_to(ROOT):
            raise RuntimeError('Missing or unsafe explicit evidence: ' + name)
        files[name] = describe(path)
    output = ROOT / 'evidence/runtime-validation-files-0.2.1.json'
    output.write_text(json.dumps({'schema': 1, 'files': [files[k] for k in sorted(files)],
                                 'excluded': 'Wine prefix, extracted runtime/profile data, generated binaries and credentials'},
                                indent=2) + '\n')
    print(str(output), len(files), 'files')


if __name__ == '__main__':
    main()
