#!/usr/bin/env python3
"""Create explicit NSIS payload/removal lists for a frozen local runtime bundle."""
import argparse
import hashlib
import json
import os
import pathlib
import re
import struct

REQUIRED_DLLS = (
    "libunwind.dll", "libc++.dll", "libwinpthread-1.dll", "libz-1.dll",
    "libssl-4-x64.dll", "libcrypto-4-x64.dll", "libgnurx-0.dll", "glfw3.dll",
    "libGLESv2.dll", "zlib1.dll", "libstdc++-6.dll", "libgcc_s_seh-1.dll", "libEGL.dll",
)
REQUIRED_DIRECTORIES = ("runtime", "syslib-arm64", "licenses")
REQUIRED_SYSLIBS = ("libc-pure.so", "liblunaria_guest.so", "libm.so", "libz.so")
FORBIDDEN_SUFFIXES = {".apk", ".apks", ".xapk", ".apkm", ".aab", ".key", ".p12", ".pfx", ".jks", ".keystore"}
FORBIDDEN_COMPONENTS = {"data", "profiles", "cache", "sessions", "logs", "downloads", "screenshots", "id_rsa", "id_ed25519"}
MAX_FILE_BYTES = 128 * 1024 * 1024
MAX_TOTAL_BYTES = 512 * 1024 * 1024


def nsis_string(value):
    if any(c in str(value) for c in "\r\n\0"):
        raise ValueError("NSIS input contains a control character")
    return str(value).replace("$", "$$").replace('"', '$\\"')


def nsis_source(value):
    # File/include paths are compile-time literals: unlike runtime strings,
    # NSIS does not turn $$ back into $. Reject preprocessor syntax instead.
    value = str(value)
    if any(c in value for c in '\r\n\0"') or "${" in value or "$%" in value:
        raise ValueError("Unsafe NSIS compile-time source path")
    return value


def digest(path):
    value = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            value.update(chunk)
    return value.hexdigest()


def check_name(relative):
    for part in relative.parts:
        if part in ("", ".", "..") or part.rstrip(". ") != part or "${" in part or "$%" in part or re.search(r'[<>:"/\\|?*\x00-\x1f]', part):
            raise ValueError(f"Unsafe Windows runtime path: {relative}")
        stem = part.split(".", 1)[0].upper()
        if stem in {"CON", "PRN", "AUX", "NUL"} or re.fullmatch(r"(?:COM|LPT)[1-9]", stem):
            raise ValueError(f"Reserved Windows filename: {relative}")
        if part.casefold() in FORBIDDEN_COMPONENTS:
            raise ValueError(f"User data/private-key path is not runtime payload: {relative}")
    if relative.suffix.casefold() in FORBIDDEN_SUFFIXES:
        raise ValueError(f"APK or private-key payload is forbidden: {relative}")


def check_pe_x64(path):
    with path.open("rb") as stream:
        header = stream.read(64)
        if len(header) < 64 or header[:2] != b"MZ":
            raise ValueError(f"Missing Windows PE header: {path.name}")
        offset = struct.unpack_from("<I", header, 0x3C)[0]
        if offset > path.stat().st_size - 6:
            raise ValueError(f"Invalid PE offset: {path.name}")
        stream.seek(offset)
        signature = stream.read(6)
        if signature[:4] != b"PE\0\0" or struct.unpack_from("<H", signature, 4)[0] != 0x8664:
            raise ValueError(f"Runtime binary must be Windows x64 PE: {path.name}")


def inventory(root):
    root = pathlib.Path(root).resolve(strict=True)
    if not root.is_dir():
        raise ValueError("--runtime-dir must identify a directory")
    files, directories, seen = [], [], set()
    total = 0
    for parent, subdirs, names in os.walk(root, followlinks=False):
        for name in sorted(subdirs + names):
            path = pathlib.Path(parent) / name
            relative = path.relative_to(root)
            check_name(relative)
            folded = relative.as_posix().casefold()
            if folded in seen:
                raise ValueError(f"Case-insensitive filename collision: {relative}")
            seen.add(folded)
            if path.is_symlink():
                raise ValueError(f"Runtime symlinks are forbidden: {relative}")
            if path.is_dir():
                directories.append(relative.as_posix())
                continue
            if not path.is_file():
                raise ValueError(f"Runtime entry is not a regular file: {relative}")
            size = path.stat().st_size
            if size > MAX_FILE_BYTES:
                raise ValueError(f"Runtime file exceeds 128 MiB: {relative}")
            total += size
            if total > MAX_TOTAL_BYTES:
                raise ValueError("Runtime payload exceeds 512 MiB; APKs/data must remain outside it")
            files.append({"path": relative.as_posix(), "bytes": size, "sha256": digest(path)})
    paths = {item["path"] for item in files}
    required = ["lunaria.exe", *REQUIRED_DLLS, *("syslib-arm64/" + name for name in REQUIRED_SYSLIBS)]
    missing = sorted((set(required) - paths) | (set(REQUIRED_DIRECTORIES) - set(directories)))
    if missing:
        raise ValueError("Runtime bundle is incomplete: " + ", ".join(missing))
    if not any(path.startswith("licenses/") for path in paths):
        raise ValueError("Runtime licenses directory must contain its license files")
    for name in ("lunaria.exe", *REQUIRED_DLLS):
        check_pe_x64(root / name)
    return {"schema": 1, "totalBytes": total, "files": sorted(files, key=lambda item: item["path"]), "directories": sorted(directories)}


def destination(relative=""):
    suffix = "\\" + nsis_string(relative.replace("/", "\\")) if relative else ""
    return "$INSTDIR\\runtime" + suffix


def render_plan(root, manifest):
    install = ["; Generated from the frozen runtime file inventory. No recursive/glob payload.", "!macro TTZL_INSTALL_RUNTIME", f' CreateDirectory "{destination()}"']
    uninstall = ["; Exact installed files only. Preserve unknown files and all user data.", "!macro TTZL_UNINSTALL_RUNTIME"]
    for directory in manifest["directories"]:
        install.append(f' CreateDirectory "{destination(directory)}"')
    current = None
    for index, item in enumerate(manifest["files"]):
        path = pathlib.PurePosixPath(item["path"])
        parent = "" if str(path.parent) == "." else str(path.parent)
        if parent != current:
            install.append(f' SetOutPath "{destination(parent)}"')
            current = parent
        install.append(f' File "/oname={nsis_string(path.name)}" "{nsis_source(root / item["path"])}"')
        target = destination(item["path"])
        uninstall.extend([
            f" runtime_remove_{index}:",
            f' IfFileExists "{target}" 0 runtime_removed_{index}',
            " ClearErrors", f' Delete "{target}"',
            f" IfErrors runtime_locked_{index} runtime_removed_{index}",
            f" runtime_locked_{index}:",
            f' MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "无法删除运行环境文件，请关闭游戏窗口与 TTZL Desktop 后重试。存档、日志和 APK 不会删除。" IDRETRY runtime_remove_{index}',
            " Abort", f" runtime_removed_{index}:",
        ])
    for directory in sorted(manifest["directories"], key=lambda value: (value.count("/"), value), reverse=True):
        uninstall.append(f' RMDir "{destination(directory)}"')
    uninstall.extend([f' RMDir "{destination()}"', "!macroend"])
    install.extend([' SetOutPath "$INSTDIR"', "!macroend"])
    return "\n".join(install) + "\n", "\n".join(uninstall) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runtime_dir", type=pathlib.Path)
    parser.add_argument("plan_dir", type=pathlib.Path)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    root = args.runtime_dir.resolve(strict=True)
    manifest = inventory(root)
    path = args.plan_dir / "runtime-files.json"
    if args.check:
        if manifest != json.loads(path.read_text(encoding="utf-8")):
            raise SystemExit("Runtime bundle changed during compilation; discard the temporary installer and rebuild from frozen input")
        return
    args.plan_dir.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    install, uninstall = render_plan(root, manifest)
    (args.plan_dir / "runtime-install.nsh").write_text(install, encoding="utf-8")
    (args.plan_dir / "runtime-uninstall.nsh").write_text(uninstall, encoding="utf-8")
    print(json.dumps({"runtimeFiles": len(manifest["files"]), "runtimeBytes": manifest["totalBytes"]}))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError) as error:
        raise SystemExit(str(error))
