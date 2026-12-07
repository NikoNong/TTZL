#!/usr/bin/env python3
"""Static manifest/uninstall-scope and PE checks, not Windows execution tests."""
import argparse
import json
import pathlib
import re
import struct
from runtime_manifest import check_name, destination

if not __debug__:
    raise SystemExit("Installer verification requires assertions; unset PYTHONOPTIMIZE")


def commands(path):
    return [line.strip() for line in path.read_text(encoding="utf-8").splitlines() if line.strip() and not line.lstrip().startswith(";")]


def verify(script, plan, installer=None):
    lines = commands(script)
    install = commands(plan / "runtime-install.nsh")
    uninstall = commands(plan / "runtime-uninstall.nsh")
    manifest = json.loads((plan / "runtime-files.json").read_text(encoding="utf-8"))
    assert "RequestExecutionLevel user" in lines, "Installer must remain per-user"
    assert "Target amd64-unicode" in lines, "Installer must match the supported x64 Windows runtime"
    assert [line for line in lines if line.startswith("SetRegView ")] == ["SetRegView 64"] * 4, "Keep the same 64-bit product registry view for initialization, install and uninstall"
    assert "SetShellVarContext current" in lines, "Shortcuts must remain current-user"
    assert "SetCompressor /FINAL zlib" in lines, "Unexpected compression module"
    assert '!insertmacro TTZL_INSTALL_RUNTIME' in lines and '!insertmacro TTZL_UNINSTALL_RUNTIME' in lines, "Runtime manifests must be applied"
    all_lines = lines + install + uninstall
    assert not any(re.match(r"RMDir\s+/r\b", line, re.I) for line in all_lines), "Recursive removal is forbidden"
    payload = [line for line in lines if re.match(r"File\s", line)]
    assert len(payload) == 4, "Expected launcher, readme, notices and runtime inventory"
    assert all(token in "\n".join(payload) for token in ("${APP_EXE}", "${APP_README}", "${APP_NOTICES}", "${RUNTIME_MANIFEST}")), "Unexpected base payload input"
    runtime_payload = [line for line in install if re.match(r"File\s", line)]
    assert len(runtime_payload) == len(manifest["files"]), "Every runtime file must be embedded exactly once"
    assert all(not re.search(r"\s/r(?:\s|$)", line, re.I) and ".apk" not in line.lower() for line in payload + runtime_payload), "Recursive/APK payload forbidden"
    paths = [item["path"] for item in manifest["files"]]
    assert len(paths) == len(set(paths)), "Duplicate runtime inventory entries"
    for path in paths + manifest["directories"]:
        relative = pathlib.PurePosixPath(path)
        assert not relative.is_absolute() and ".." not in relative.parts, "Unsafe runtime manifest path"
        check_name(relative)
    expected_create_dirs = {f'CreateDirectory "{destination(path)}"' for path in manifest["directories"]} | {f'CreateDirectory "{destination()}"'}
    assert {line for line in install if re.match(r"CreateDirectory\s", line)} == expected_create_dirs, "Unexpected runtime installation directory"
    file_parents = {str(pathlib.PurePosixPath(path).parent) for path in paths}
    expected_out_paths = {f'SetOutPath "{destination("" if path == "." else path)}"' for path in file_parents} | {'SetOutPath "$INSTDIR"'}
    assert {line for line in install if re.match(r"SetOutPath\s", line)} == expected_out_paths, "Runtime extraction must stay within its owned directory"
    expected_runtime_deletes = {f'Delete "{destination(path)}"' for path in paths}
    runtime_deletes = [line for line in uninstall if re.match(r"Delete\s", line)]
    assert set(runtime_deletes) == expected_runtime_deletes and len(runtime_deletes) == len(paths), "Runtime uninstall differs from its owned file inventory"
    expected_dirs = {f'RMDir "{destination(path)}"' for path in manifest["directories"]} | {f'RMDir "{destination()}"'}
    assert {line for line in uninstall if re.match(r"RMDir\s", line)} == expected_dirs, "Unexpected runtime directory removal"
    allowed_deletes = {
        'Delete "$GameCopyTemp"',
        'Delete "$INSTDIR\\TTZL-Desktop.exe"', 'Delete "$INSTDIR\\使用说明.txt"',
        'Delete "$INSTDIR\\第三方许可.txt"', 'Delete "$INSTDIR\\runtime-files.json"',
        'Delete "$INSTDIR\\Uninstall.exe"', 'Delete "$DESKTOP\\TTZL Desktop.lnk"',
        'Delete "$SMPROGRAMS\\TTZL Desktop\\TTZL Desktop.lnk"',
        'Delete "$SMPROGRAMS\\TTZL Desktop\\使用说明.lnk"',
        'Delete "$SMPROGRAMS\\TTZL Desktop\\卸载 TTZL Desktop.lnk"',
    }
    deletes = [line for line in lines if re.match(r"Delete\s", line)]
    assert set(deletes) == allowed_deletes, "Base deletion scope changed"
    directories = [line for line in lines if re.match(r"RMDir\s", line)]
    assert set(directories) == {'RMDir "$SMPROGRAMS\\TTZL Desktop"', 'RMDir "$INSTDIR"'}, "Unexpected directory removal"
    assert {line for line in lines if re.match(r"DeleteRegKey\s", line)} == {'DeleteRegKey HKCU "${UNINSTALL_KEY}"', 'DeleteRegKey HKCU "${INSTALLER_KEY}"'}, "Unexpected registry deletion"
    for line in deletes + directories + runtime_deletes + list(expected_dirs):
        assert not any(value in line for value in ("$APPDATA", "$GameDirectory", "$SidecarDirectory", "*", "?")), "User data or wildcard removal forbidden"
    joined = "\n".join(lines)
    assert [line for line in lines if line.startswith("StrCpy $GameDirectory ")] == ['StrCpy $GameDirectory "$INSTDIR\\游戏包"'], "Shortcuts must use the installed APK directory, never an old extraction path"
    assert 'StrCpy $LaunchArguments \'--game-dir "$GameDirectory"\'' in lines, "Installed game directory must reach launcher arguments"
    assert {line for line in lines if line.startswith("StrCpy $GameCopyKind ")} == {'StrCpy $GameCopyKind "ttzl"', 'StrCpy $GameCopyKind "crownless"'}, "Only the two game APK directories may be copied"
    assert [line for line in lines if line.startswith('FindFirst ')] == ['FindFirst $GameCopyHandle $GameCopyName "$SidecarDirectory\\$GameCopyKind\\$GameCopyMask"'], "Only direct game sidecars may be enumerated"
    assert [line for line in lines if line.startswith('StrCpy $GameCopyMask ')] == ['StrCpy $GameCopyMask "*.apk"', 'StrCpy $GameCopyMask "*.apks"'], "Only APK and APKS sidecars may be copied"
    assert 'Function CopyGamePackageDirectory\nStrCpy $GameCopyMask "*.apk"\nCall CopyGamePackageFiles\nStrCpy $GameCopyMask "*.apks"\nCall CopyGamePackageFiles\nFunctionEnd' in joined, "Each game directory must enumerate both package types"
    for kind in ('ttzl', 'crownless'):
        for suffix in ('apk', 'apks'):
            detect = f'IfFileExists "$EXEDIR\\游戏包\\{kind}\\*.{suffix}" sidecar_found'
            assert any(line == detect or line == detect + ' sidecar_done' for line in lines), "APK/APKS-only sidecars must enable installation"
    assert 'StrCmp $GameCopyMask "*.apk" game_directory_apk_suffix game_directory_apks_suffix' in lines, "Extension check must follow the current enumeration mask"
    assert 'game_directory_apk_suffix:\nStrCpy $0 $GameCopyName 4 -4\nStrCmp $0 ".apk" game_directory_file game_directory_advance' in joined, "APK aliases must not bypass the true extension check"
    assert 'game_directory_apks_suffix:\nStrCpy $0 $GameCopyName 5 -5\nStrCmp $0 ".apks" game_directory_file game_directory_advance' in joined, "APKS aliases must not bypass the true extension check"
    assert 'IntOp $0 $0 & 0x10\nIntCmp $0 0 game_directory_copy game_directory_advance game_directory_advance' in joined, "Package-named directories must not be copied"
    assert 'StrCpy $GameCopyDirectory "$GameDirectory\\$GameCopyKind"' in lines, "APK copy destination escaped installed game directory"
    assert 'GetTempFileName $GameCopyTemp "$GameCopyDirectory"' in lines, "APK staging must use an owned temp beside the target"
    assert "System::Call 'kernel32::CopyFileW(w \"$GameCopySource\", w \"$GameCopyTemp\", i 0) i .r0'" in lines, "Large APK copy must use the wide native streaming API"
    assert "System::Call 'kernel32::MoveFileExW(w \"$GameCopyTemp\", w \"$GameCopyTarget\", i 8) i .r0'" in lines, "Only completed APK staging may install a new target without replacing an existing game"
    assert 'StrCmp $0 0 game_apk_copy_error game_apk_commit_retry' in lines and 'StrCmp $0 0 game_apk_commit_error game_apk_copied' in lines, "Copy/commit failures must not report success"
    assert "IDRETRY game_apk_copy_retry" in joined and "IDRETRY game_apk_commit_retry" in joined and "game_apk_cancel:\n${If} $GameCopyTemp != \"\"\nDelete \"$GameCopyTemp\"" in joined, "APK copy requires retry/cancel cleanup"
    assert 'IfFileExists "$GameCopyTarget" game_apk_kept' in lines, "Launcher updates must preserve existing game APKs"
    assert 'game_apk_kept:\nDetailPrint "保留已有游戏：$GameCopyName"\nIntOp $CopiedGameAPKs $CopiedGameAPKs + 1' in joined, "Keeping a game must count as success"
    uninstall_section = joined.split('Section "Uninstall"', 1)[1]
    assert not any(value in uninstall_section for value in ("$GameCopyTemp", "$GameDirectory", "$SidecarDirectory", "\\游戏包")), "Uninstall must preserve installed and original game APK directories"
    report = {"staticScope": "passed", "embeddedRuntimeFiles": len(paths), "basePayloadFiles": len(payload), "sidecarCopyAtInstallTime": True, "supportedSidecarExtensions": [".apk", ".apks"], "installedAPKsPreservedOnUninstall": True, "recursiveDeletion": False, "windowsExecutionTested": False}
    if installer is not None:
        data = installer.read_bytes()
        assert data[:2] == b"MZ", "Missing PE DOS header"
        pe = struct.unpack_from("<I", data, 0x3C)[0]
        assert data[pe:pe + 4] == b"PE\0\0", "Missing PE signature"
        optional = pe + 24
        magic = struct.unpack_from("<H", data, optional)[0]
        assert magic == 0x20B and struct.unpack_from("<H", data, pe + 4)[0] == 0x8664, "Installer must be a native x64 PE32+ executable"
        directory = optional + (96 if magic == 0x10B else 112)
        cert_offset, cert_size = struct.unpack_from("<II", data, directory + 4 * 8)
        assert cert_offset == cert_size == 0, "Signature status changed; inspect explicitly"
        assert b'level="asInvoker"' in data, "Expected asInvoker manifest is absent"
        assert len(data) < 600 * 1024 * 1024, "Unexpectedly large installer; APK must remain a sidecar"
        report.update({"peFormat": "PE32" if magic == 0x10B else "PE32+", "bytes": len(data), "codeSigned": False, "asInvoker": True})
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("script", type=pathlib.Path)
    parser.add_argument("installer", nargs="?", type=pathlib.Path)
    parser.add_argument("--runtime-plan", required=True, type=pathlib.Path)
    args = parser.parse_args()
    print(json.dumps(verify(args.script, args.runtime_plan, args.installer), ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
