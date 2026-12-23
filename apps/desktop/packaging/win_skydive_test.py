import importlib.util
import os
import struct
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))


def _load_win_package():
    spec = importlib.util.spec_from_file_location(
        "linger_win_package", os.path.join(HERE, "win", "package.py")
    )
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


win_package = _load_win_package()


def make_fake_pe64_x64() -> bytes:
    header = bytearray(128)
    header[0:2] = b"MZ"
    struct.pack_into("<I", header, 60, 64)
    header[64:70] = b"PE\x00\x00\x64\x86"
    return bytes(header)


class WindowsSkydivePackagingTests(unittest.TestCase):
    def test_verify_skydive_archive_accepts_valid_pe64_x64(self):
        with tempfile.TemporaryDirectory() as tmp:
            stage = os.path.join(tmp, "Linger")
            helper_dir = os.path.join(stage, "resources", "skydive")
            os.makedirs(helper_dir)
            helper_path = os.path.join(helper_dir, win_package.HELPER_NAME)
            payload = make_fake_pe64_x64()
            with open(helper_path, "wb") as out:
                out.write(payload)
            archive = os.path.join(tmp, "Linger-x64.zip")
            with zipfile.ZipFile(archive, "w") as zf:
                zf.writestr("Linger/resources/skydive/skydive-helper.exe", payload)
            win_package.verify_skydive_archive(archive, stage)

    def test_verify_skydive_archive_rejects_non_pe64_binary(self):
        with tempfile.TemporaryDirectory() as tmp:
            stage = os.path.join(tmp, "Linger")
            helper_dir = os.path.join(stage, "resources", "skydive")
            os.makedirs(helper_dir)
            helper_path = os.path.join(helper_dir, win_package.HELPER_NAME)
            payload = b"\xcf\xfa\xed\xfe" + b"\x00" * 124
            with open(helper_path, "wb") as out:
                out.write(payload)
            archive = os.path.join(tmp, "Linger-x64.zip")
            with zipfile.ZipFile(archive, "w") as zf:
                zf.writestr("Linger/resources/skydive/skydive-helper.exe", payload)
            with self.assertRaises(SystemExit):
                win_package.verify_skydive_archive(archive, stage)


if __name__ == "__main__":
    unittest.main()
