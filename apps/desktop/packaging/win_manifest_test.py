"""Checks for Windows Desktop PE RT_MANIFEST longPathAware verification.

    python3 -m unittest discover -s apps/desktop/packaging -p '*_test.py'
"""
import importlib.util
import os
import shutil
import struct
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def load_module(name, relative_path):
    spec = importlib.util.spec_from_file_location(name, os.path.join(HERE, *relative_path))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def build_minimal_pe(manifest_bytes, resource_id=1):
    """Builds a minimal PE32+ image with an optional RT_MANIFEST (24/<resource_id>/1033)."""
    dos = bytearray(0x80)
    dos[0:2] = b"MZ"
    struct.pack_into("<I", dos, 0x3C, 0x80)

    rsrc_rva = 0x1000
    rsrc_raw_ptr = 0x200
    if manifest_bytes is not None:
        manifest_offset = 88
        rsrc = bytearray(manifest_offset + len(manifest_bytes))
        struct.pack_into("<H", rsrc, 14, 1)
        struct.pack_into("<II", rsrc, 16, 24, 0x80000000 | 24)
        struct.pack_into("<H", rsrc, 24 + 14, 1)
        struct.pack_into("<II", rsrc, 24 + 16, resource_id, 0x80000000 | 48)
        struct.pack_into("<H", rsrc, 48 + 14, 1)
        struct.pack_into("<II", rsrc, 48 + 16, 1033, 72)
        struct.pack_into("<IIII", rsrc, 72, rsrc_rva + manifest_offset, len(manifest_bytes), 0, 0)
        rsrc[manifest_offset:] = manifest_bytes
    else:
        rsrc = bytearray()

    pe = bytearray(b"PE\x00\x00")
    opt_size = 240
    num_sections = 1 if rsrc else 0
    pe += struct.pack("<HHIIIHH", 0x8664, num_sections, 0, 0, 0, opt_size, 0x22)

    opt = bytearray(opt_size)
    struct.pack_into("<H", opt, 0, 0x20B)  # PE32+
    struct.pack_into("<I", opt, 108, 16)   # NumberOfRvaAndSizes
    if rsrc:
        struct.pack_into("<II", opt, 112 + 16, rsrc_rva, len(rsrc))
    pe += opt

    if rsrc:
        sec = bytearray(40)
        sec[0:5] = b".rsrc"
        struct.pack_into("<IIII", sec, 8, len(rsrc), rsrc_rva, len(rsrc), rsrc_raw_ptr)
        struct.pack_into("<I", sec, 36, 0x40000040)
        pe += sec

    image = bytearray(dos) + pe
    if rsrc:
        image += bytearray(rsrc_raw_ptr - len(image))
        image += rsrc
    return bytes(image)


class WindowsManifestPackagingTest(unittest.TestCase):
    def setUp(self):
        self.win = load_module("win_package", ("win", "package.py"))
        self.root = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.root)

    def test_verify_long_path_manifest_accepts_enabled_manifest(self):
        exe = os.path.join(self.root, "Linger.exe")
        xml = (
            b'<?xml version="1.0" encoding="UTF-8"?>'
            b'<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">'
            b'<asmv3:application xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">'
            b'<asmv3:windowsSettings>'
            b'<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>'
            b'</asmv3:windowsSettings>'
            b'</asmv3:application>'
            b'</assembly>'
        )
        with open(exe, "wb") as out:
            out.write(build_minimal_pe(xml))
        self.win.verify_long_path_manifest(exe)

    def test_verify_long_path_manifest_rejects_missing_or_disabled_manifest(self):
        no_manifest = os.path.join(self.root, "no-manifest.exe")
        with open(no_manifest, "wb") as out:
            out.write(build_minimal_pe(None))
        with self.assertRaises(SystemExit) as stopped:
            self.win.verify_long_path_manifest(no_manifest)
        self.assertIn("no embedded RT_MANIFEST", str(stopped.exception))

        without_flag = os.path.join(self.root, "no-flag.exe")
        xml = (
            b'<?xml version="1.0" encoding="UTF-8"?>'
            b'<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">'
            b'<trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"/>'
            b'</assembly>'
        )
        with open(without_flag, "wb") as out:
            out.write(build_minimal_pe(xml))
        with self.assertRaises(SystemExit) as stopped:
            self.win.verify_long_path_manifest(without_flag)
        self.assertIn("longPathAware", str(stopped.exception))

        disabled_flag = os.path.join(self.root, "disabled.exe")
        xml_false = (
            b'<?xml version="1.0" encoding="UTF-8"?>'
            b'<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">'
            b'<application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings>'
            b'<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">false</longPathAware>'
            b'</windowsSettings></application>'
            b'</assembly>'
        )
        with open(disabled_flag, "wb") as out:
            out.write(build_minimal_pe(xml_false))
        with self.assertRaises(SystemExit) as stopped:
            self.win.verify_long_path_manifest(disabled_flag)
        self.assertIn("longPathAware", str(stopped.exception))

    def test_verify_long_path_manifest_rejects_non_id_1_manifest_resource(self):
        dll_manifest_only = os.path.join(self.root, "dll-manifest-id-2.exe")
        xml = (
            b'<?xml version="1.0" encoding="UTF-8"?>'
            b'<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">'
            b'<application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings>'
            b'<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>'
            b'</windowsSettings></application>'
            b'</assembly>'
        )
        with open(dll_manifest_only, "wb") as out:
            out.write(build_minimal_pe(xml, resource_id=2))
        with self.assertRaises(SystemExit) as stopped:
            self.win.verify_long_path_manifest(dll_manifest_only)
        self.assertIn("no embedded RT_MANIFEST", str(stopped.exception))


if __name__ == "__main__":
    unittest.main()
