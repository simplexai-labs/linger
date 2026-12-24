"""Offline checks for the bundled Windows thin launcher."""
import importlib.util
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

PACKAGE = Path(__file__).with_name("win") / "package.py"


class WindowsLauncherPackagingTest(unittest.TestCase):
    def setUp(self):
        spec = importlib.util.spec_from_file_location("win_package", PACKAGE)
        self.win = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.win)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.archive = Path(directory.name) / "Linger.zip"

    def write_archive(self, launcher=b"MZ"):
        with zipfile.ZipFile(self.archive, "w") as archive:
            if launcher is not None:
                archive.writestr(self.win.WIN_ARCHIVE_LAUNCHER, launcher)

    def test_accepts_non_empty_thin_launcher(self):
        self.write_archive(b"MZ-launcher")
        self.win.verify_win_launcher_archive(self.archive)

    def test_rejects_missing_or_empty_thin_launcher(self):
        for payload in (None, b""):
            with self.subTest(payload=payload):
                self.write_archive(payload)
                with self.assertRaisesRegex(SystemExit, r"missing non-empty .*resources/launcher/Linger\.exe"):
                    self.win.verify_win_launcher_archive(self.archive)

    def test_rejects_missing_win_launcher_binary_before_staging(self):
        desktop = self.archive.parent
        (desktop / "package.json").write_text(
            '{"version":"0.2.9","devDependencies":{"electron":"^41.0.0"}}',
            encoding="utf-8",
        )
        daemon = desktop / "daemon.exe"
        daemon.write_bytes(b"daemon")
        missing_launcher = desktop / "linger-win-launcher.exe"
        out = desktop / "out"
        with (
            patch.object(self.win, "DESKTOP", str(desktop)),
            patch.object(self.win, "DAEMON", str(daemon)),
            patch.object(self.win, "WIN_LAUNCHER", str(missing_launcher)),
            patch.object(sys, "argv", ["package.py", "--out", str(out)]),
            patch.object(self.win, "stage_app", side_effect=RuntimeError("unexpected staging")) as stage,
        ):
            with self.assertRaisesRegex(SystemExit, r"linger-win-launcher\.exe"):
                self.win.main()
            stage.assert_not_called()
            self.assertFalse(out.exists())
