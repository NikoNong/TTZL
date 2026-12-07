#!/usr/bin/env python3
"""Small synthetic-runtime packaging tests; never launches a Windows game."""
import importlib.util
import json
import os
import pathlib
import shutil
import struct
import subprocess
import tempfile
import unittest

from runtime_manifest import REQUIRED_DLLS, REQUIRED_SYSLIBS, digest, inventory, render_plan

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("verify_installer", HERE / "verify-installer.py")
verifier = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verifier)


def tiny_pe():
    # Deliberately synthetic: sufficient PE/x64 identity for package checks,
    # not a functioning program or evidence of game/runtime compatibility.
    data = bytearray(256)
    data[:2] = b"MZ"
    struct.pack_into("<I", data, 0x3C, 64)
    data[64:68] = b"PE\0\0"
    struct.pack_into("<H", data, 68, 0x8664)
    return bytes(data)


def fixture(root):
    root.mkdir()
    for directory in ("runtime", "syslib-arm64", "licenses/nested notes"):
        (root / directory).mkdir(parents=True, exist_ok=True)
    for name in ("lunaria.exe", *REQUIRED_DLLS):
        (root / name).write_bytes(tiny_pe())
    for name in REQUIRED_SYSLIBS:
        (root / "syslib-arm64" / name).write_bytes(b"\x7fELF synthetic guest library")
    (root / "licenses" / "LICENSE.txt").write_text("synthetic licensing fixture\n", encoding="utf-8")
    (root / "licenses/nested notes" / "license $sample.txt").write_text("literal dollar filename\n", encoding="utf-8")


class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ttzl-installer-test-")
        self.base = pathlib.Path(self.temp.name)
        self.runtime = self.base / "runtime with spaces $literal"
        fixture(self.runtime)

    def tearDown(self):
        self.temp.cleanup()

    def prepare_plan(self):
        plan = self.base / "plan"
        plan.mkdir()
        manifest = inventory(self.runtime)
        (plan / "runtime-files.json").write_text(json.dumps(manifest), encoding="utf-8")
        install, uninstall = render_plan(self.runtime, manifest)
        (plan / "runtime-install.nsh").write_text(install, encoding="utf-8")
        (plan / "runtime-uninstall.nsh").write_text(uninstall, encoding="utf-8")
        return plan, manifest

    def test_full_inventory_and_exact_uninstall(self):
        plan, manifest = self.prepare_plan()
        report = verifier.verify(HERE / "setup.nsi", plan)
        self.assertEqual(report["embeddedRuntimeFiles"], 20)
        self.assertEqual(len(manifest["files"]), 20)
        install = (plan / "runtime-install.nsh").read_text(encoding="utf-8")
        uninstall = (plan / "runtime-uninstall.nsh").read_text(encoding="utf-8")
        self.assertIn('CreateDirectory "$INSTDIR\\runtime\\runtime"', install)
        self.assertIn("license $$sample.txt", install)
        self.assertIn('Delete "$INSTDIR\\runtime\\licenses\\nested notes\\license $$sample.txt"', uninstall)
        self.assertNotIn("RMDir /r", uninstall)
        self.assertNotIn("$APPDATA", uninstall)

    def test_missing_dependency_is_rejected(self):
        (self.runtime / "libEGL.dll").unlink()
        with self.assertRaisesRegex(ValueError, "libEGL.dll"):
            inventory(self.runtime)

    def test_apk_data_and_links_are_rejected(self):
        for name in ("original.apk", "private.key", "save.pfx"):
            with self.subTest(name=name):
                path = self.runtime / name
                path.write_bytes(b"must not embed")
                with self.assertRaises(ValueError):
                    inventory(self.runtime)
                path.unlink()
        (self.runtime / "profiles").mkdir()
        with self.assertRaisesRegex(ValueError, "User data"):
            inventory(self.runtime)
        (self.runtime / "profiles").rmdir()
        link = self.runtime / "outside-link"
        link.symlink_to(self.base)
        with self.assertRaisesRegex(ValueError, "symlinks"):
            inventory(self.runtime)

    def test_windows_collisions_and_platform_mismatch_are_rejected(self):
        (self.runtime / "LUNARIA.EXE").write_bytes(tiny_pe())
        with self.assertRaisesRegex(ValueError, "collision"):
            inventory(self.runtime)
        (self.runtime / "LUNARIA.EXE").unlink()
        (self.runtime / "lunaria.exe").write_bytes(b"\x7fELF Linux executable")
        with self.assertRaisesRegex(ValueError, "PE"):
            inventory(self.runtime)

    def test_modified_uninstall_scope_is_rejected(self):
        plan, _ = self.prepare_plan()
        with (plan / "runtime-uninstall.nsh").open("a", encoding="utf-8") as stream:
            stream.write('Delete "$APPDATA\\TTZLDesktop\\profile.json"\n')
        with self.assertRaises(AssertionError):
            verifier.verify(HERE / "setup.nsi", plan)

    def test_modified_install_destination_is_rejected(self):
        plan, _ = self.prepare_plan()
        with (plan / "runtime-install.nsh").open("a", encoding="utf-8") as stream:
            stream.write('SetOutPath "$APPDATA\\TTZLDesktop"\n')
        with self.assertRaises(AssertionError):
            verifier.verify(HERE / "setup.nsi", plan)

    def test_output_cannot_overwrite_runtime(self):
        launcher = self.base / "launcher.exe"
        launcher.write_bytes(tiny_pe())
        output = self.runtime / "lunaria.exe"
        before = digest(output)
        result = subprocess.run(["bash", str(HERE / "build.sh"), "--runtime-dir", str(self.runtime), str(launcher), str(output)], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("outside runtime-dir", result.stderr)
        self.assertEqual(digest(output), before)

    def test_changed_frozen_input_is_rejected(self):
        plan, _ = self.prepare_plan()
        (self.runtime / "licenses" / "LICENSE.txt").write_text("changed during compile", encoding="utf-8")
        result = subprocess.run(["python3", str(HERE / "runtime_manifest.py"), str(self.runtime), str(plan), "--check"], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("changed during compilation", result.stderr)

    def test_explicit_runtime_argument_is_required(self):
        result = subprocess.run(["bash", str(HERE / "build.sh")], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--runtime-dir", result.stderr)

    def test_sidecar_copy_contract_and_uninstall_preservation(self):
        plan, _ = self.prepare_plan()
        report = verifier.verify(HERE / "setup.nsi", plan)
        self.assertTrue(report["sidecarCopyAtInstallTime"])
        self.assertTrue(report["installedAPKsPreservedOnUninstall"])
        source = (HERE / "setup.nsi").read_text(encoding="utf-8")
        changed = self.base / "bad-setup.nsi"
        for before, after in (
            ('Target amd64-unicode', 'Target x86-unicode'),
            ('SetRegView 64', 'SetRegView 32'),
            ('StrCpy $GameDirectory "$INSTDIR\\游戏包"', 'StrCpy $GameDirectory "$SidecarDirectory"'),
            ('StrCpy $GameCopyMask "*.apk"', 'StrCpy $GameCopyMask "*.*"'),
            ('StrCmp $0 0 game_apk_copy_error game_apk_commit_retry', 'Goto game_apk_copied'),
        ):
            with self.subTest(change=before):
                changed.write_text(source.replace(before, after), encoding="utf-8")
                with self.assertRaises(AssertionError):
                    verifier.verify(changed, plan)
        changed.write_text(source.replace('Section "Uninstall"', 'Section "Uninstall"\n Delete "$INSTDIR\\游戏包\\ttzl\\*.apk"'), encoding="utf-8")
        with self.assertRaises(AssertionError):
            verifier.verify(changed, plan)

    def test_apks_route_requires_both_games_exact_extensions_and_directory_guard(self):
        plan, _ = self.prepare_plan()
        report = verifier.verify(HERE / "setup.nsi", plan)
        self.assertEqual(report["supportedSidecarExtensions"], [".apk", ".apks"])
        source = (HERE / "setup.nsi").read_text(encoding="utf-8")
        changed = self.base / "bad-apks-setup.nsi"
        changes = [
            ('StrCpy $GameCopyMask "*.apks"', 'StrCpy $GameCopyMask "*.zip"'),
            ('StrCmp $0 ".apks" game_directory_file game_directory_advance', 'Goto game_directory_file'),
            ('StrCmp $0 ".apk" game_directory_file game_directory_advance', 'Goto game_directory_file'),
            ('IntOp $0 $0 & 0x10', 'StrCpy $0 0'),
            ('IfFileExists "$GameCopyTarget" game_apk_kept', 'Goto game_apk_copy_retry'),
        ]
        for kind in ("ttzl", "crownless"):
            changes.append((f'IfFileExists "$EXEDIR\\游戏包\\{kind}\\*.apks"', f'IfFileExists "$EXEDIR\\游戏包\\{kind}\\*.other"'))
        for before, after in changes:
            with self.subTest(change=before):
                self.assertIn(before, source)
                changed.write_text(source.replace(before, after), encoding="utf-8")
                with self.assertRaises(AssertionError):
                    verifier.verify(changed, plan)

    def test_compile_small_installer_keeps_apks_out_of_embedded_payload(self):
        compiler = os.environ.get("MAKENSIS") or shutil.which("makensis") or "/dev/shm/ttzl-pc/nsis/usr/bin/makensis"
        if not pathlib.Path(compiler).is_file():
            self.skipTest("No existing NSIS compiler; test will not download one")
        launcher = self.base / "launcher $literal.exe"
        launcher.write_bytes(tiny_pe())
        output = self.base / "package with spaces" / "Synthetic-Setup.exe"
        sidecars = [output.parent / "游戏包" / kind / ("game." + suffix)
                    for kind in ("ttzl", "crownless") for suffix in ("apk", "apks")]
        for sidecar in sidecars:
            sidecar.parent.mkdir(parents=True, exist_ok=True)
            sidecar.write_bytes(b"UNCHANGED GAME SIDECAR FIXTURE " + str(sidecar).encode())
        before = {str(path): (digest(path), path.stat().st_mtime_ns) for path in sidecars}
        result = subprocess.run(["bash", str(HERE / "build.sh"), "--runtime-dir", str(self.runtime), str(launcher), str(output), str(HERE / "installer-readme.txt"), "0.2.1"], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stdout + "\n" + result.stderr)
        self.assertLess(output.stat().st_size, 1024 * 1024)
        receipt = json.loads(pathlib.Path(str(output) + ".build.json").read_text(encoding="utf-8"))
        self.assertEqual(len(receipt["runtime"]["files"]), 20)
        self.assertFalse(receipt["windowsExecutionTested"])
        self.assertIn("copied at install time", receipt["scope"])
        self.assertEqual(before, {str(path): (digest(path), path.stat().st_mtime_ns) for path in sidecars})
        self.assertEqual(set(output.parent.rglob("*.apk")) | set(output.parent.rglob("*.apks")), set(sidecars))
        self.assertNotIn("warning 6000", result.stdout.lower(), "NSIS dollar escaping failed")


if __name__ == "__main__":
    unittest.main(verbosity=2)
