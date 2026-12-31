"""Wayland-branch unit tests for local_linux.py.

No real desktop is required: kdotool, ydotool, spectacle, wl-copy and
wl-paste are replaced by fake executables in a temporary PATH directory that
record their argv and replay fixture answers, so the Wayland code paths can
be checked on any machine, including X11-only or headless ones.
"""
import importlib.util
import json
import os
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

UUID_A = "{11111111-1111-4111-8111-111111111111}"
UUID_B = "{22222222-2222-4222-8222-222222222222}"


def _load_local_linux():
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "local_linux.py")
    spec = importlib.util.spec_from_file_location("local_linux_wayland_under_test", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    # The unit tests fake kdotool/ydotool in PATH; the EIS channel is a live
    # D-Bus socket that fakes cannot intercept, so tests pin the ydotool
    # fallback here and exercise the EIS branch through injected doubles.
    module._eis_failed_at = float("inf")
    return module


class BackendSelectionTests(unittest.TestCase):
    def test_wayland_display_wins(self):
        mod = _load_local_linux()
        backend, reason = mod.detect_display_backend({"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"})
        self.assertEqual(backend, "wayland")
        self.assertIn("WAYLAND_DISPLAY=wayland-0", reason)

    def test_xdg_session_type_corroborates_wayland(self):
        mod = _load_local_linux()
        backend, _ = mod.detect_display_backend({"XDG_SESSION_TYPE": "wayland"})
        self.assertEqual(backend, "wayland")

    def test_x11_session_stays_x11(self):
        mod = _load_local_linux()
        backend, reason = mod.detect_display_backend({"XDG_SESSION_TYPE": "x11", "DISPLAY": ":0"})
        self.assertEqual(backend, "x11")
        self.assertIn("XDG_SESSION_TYPE=x11", reason)

    def test_display_only_falls_back_to_x11_with_reason(self):
        mod = _load_local_linux()
        backend, reason = mod.detect_display_backend({"DISPLAY": ":0"})
        self.assertEqual(backend, "x11")
        self.assertIn("DISPLAY is set and no Wayland session variable", reason)

    def test_no_session_variable_falls_back_explicitly(self):
        mod = _load_local_linux()
        backend, reason = mod.detect_display_backend({})
        self.assertEqual(backend, "x11")
        self.assertIn("no WAYLAND_DISPLAY", reason)


class WindowIdMappingTests(unittest.TestCase):
    def setUp(self):
        self.mod = _load_local_linux()

    def test_public_id_is_stable_positive_and_json_safe(self):
        public = self.mod._wayland_public_id(UUID_A)
        self.assertEqual(public, self.mod._wayland_public_id(UUID_A))
        self.assertTrue(public.isdigit() and int(public) > 0)
        self.assertLess(int(public), 2 ** 53)

    def test_public_id_ignores_braces_and_case(self):
        self.assertEqual(self.mod._wayland_public_id(UUID_A), self.mod._wayland_public_id(UUID_A[1:-1]))

    def test_distinct_uuids_get_distinct_public_ids(self):
        self.assertNotEqual(self.mod._wayland_public_id(UUID_A), self.mod._wayland_public_id(UUID_B))

    def test_empty_uuid_has_no_public_id(self):
        self.assertEqual(self.mod._wayland_public_id(""), "")


KDOTOOT_FAKE = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
log = os.environ.get("FAKE_DESKTOP_LOG")
if log:
    with open(log, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(["kdotool", *args]) + "\n")
fixture = json.loads(os.environ.get("FAKE_DESKTOP_FIXTURE", "{}"))
cmd = args[0] if args else ""
if cmd == "get_desktop":
    print(fixture.get("desktop", "1"))
elif cmd == "getactivewindow":
    active = fixture.get("active", "")
    state = os.environ.get("FAKE_ACTIVE_FILE", "")
    if state and os.path.exists(state):
        active = open(state, encoding="utf-8").read().strip()
    if not active:
        sys.exit(1)
    print(active)
elif cmd == "getmouselocation":
    state = os.environ.get("FAKE_MOUSE_FILE", "")
    if state and os.path.exists(state):
        mouse = json.load(open(state, encoding="utf-8"))
    else:
        mouse = fixture.get("mouse")
    if mouse is None:
        sys.exit(1)
    print("X=%s\nY=%s" % (mouse[0], mouse[1]))
elif cmd == "kwinscript":
    script = args[-1]
    if "virtualScreenGeometry" in script:
        print(json.dumps(fixture.get("screen", {"x": 0, "y": 0, "width": 3840, "height": 1080})))
    else:
        print(json.dumps(fixture.get("windows", [])))
elif cmd == "getwindowname":
    name = fixture.get("names", {}).get(args[-1])
    if name is None:
        sys.exit(1)
    print(name)
elif cmd == "getwindowgeometry":
    geometry = fixture.get("geometries", {}).get(args[-1])
    if geometry is None:
        sys.exit(1)
    print("Window id: %s\nPosition: %s, %s\nGeometry: %sx%s" % (args[-1], geometry[0], geometry[1], geometry[2], geometry[3]))
elif cmd == "getwindowpid":
    pid = fixture.get("pids", {}).get(args[-1])
    if pid is None:
        sys.exit(1)
    print(pid)
elif cmd == "windowactivate":
    if args[-1] not in fixture.get("activatable", [args[-1]]):
        sys.exit(1)
    if not fixture.get("active_locked"):
        state = os.environ.get("FAKE_ACTIVE_FILE", "")
        if state:
            open(state, "w", encoding="utf-8").write(args[-1])
else:
    sys.exit(2)
'''

YDTOOL_FAKE = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
log = os.environ.get("FAKE_DESKTOP_LOG")
if log:
    with open(log, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(["ydotool", *args]) + "\n")
if args[:1] == ["mousemove"] and "-w" not in args:
    dx, dy = int(args[-2]), int(args[-1])
    state = os.environ.get("FAKE_MOUSE_FILE", "")
    if state:
        x, y = json.load(open(state, encoding="utf-8"))
        json.dump([x + dx, y + dy], open(state, "w", encoding="utf-8"))
'''

SPECTACLE_FAKE = r'''#!/usr/bin/env python3
import json, os, sys
log = os.environ.get("FAKE_DESKTOP_LOG")
if log:
    with open(log, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(["spectacle", *sys.argv[1:]]) + "\n")
out = sys.argv[sys.argv.index("-o") + 1] if "-o" in sys.argv else ""
if not out:
    sys.exit(2)
png = (b"\x89PNG\r\n\x1a\n" + b"fake-desktop-capture" * 12)[:4096]
with open(out, "wb") as handle:
    handle.write(png)
'''

WLCOPY_FAKE = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
log = os.environ.get("FAKE_DESKTOP_LOG")
if log:
    with open(log, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(["wl-copy", *args]) + "\n")
store = os.environ["FAKE_WL_PRIMARY" if "-p" in args else "FAKE_WL_CLIPBOARD"]
with open(store, "wb") as handle:
    handle.write(sys.stdin.buffer.read())
'''

WLPASTE_FAKE = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
log = os.environ.get("FAKE_DESKTOP_LOG")
if log:
    with open(log, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(["wl-paste", *args]) + "\n")
if "-p" in args:
    path = os.environ.get("FAKE_WL_PRIMARY", "")
else:
    path = os.environ.get("FAKE_WL_CLIPBOARD", "")
if not path or not os.path.exists(path):
    sys.exit(1)
sys.stdout.buffer.write(open(path, "rb").read())
'''


def _make_exec(directory, name, body):
    path = directory / name
    path.write_text(body, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


def _fixture_window(internal_id, caption, pid, cls="org.kde.konsole", x=100, y=50, w=800, h=600, min=False, act=False, shell=False):
    return {"id": internal_id, "cap": caption, "pid": pid, "cls": cls, "app": "", "x": x, "y": y, "w": w, "h": h, "min": min, "act": act, "shell": shell}


class WaylandDriverTests(unittest.TestCase):
    def setUp(self):
        self.mod = _load_local_linux()
        self.tmpdir = tempfile.TemporaryDirectory()
        self.root = Path(self.tmpdir.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.log = self.root / "calls.jsonl"
        self._windows = [
            _fixture_window(UUID_A, "Alpha", 1234, act=True),
            _fixture_window(UUID_B, "Beta", 4321, cls="firefox_firefox", x=900, y=100, w=900, h=700),
            _fixture_window("{33333333-3333-4333-8333-333333333333}", "", 2222, cls="plasmashell", shell=True),
        ]
        self._fixture = {
            "active": UUID_A,
            "mouse": [0, 0],
            "windows": self._windows,
            "desktop": "1",
        }
        self.socket = self.root / "ydotool_socket"
        self.socket.write_text("")
        self.env = {
            "PATH": str(self.bin) + os.pathsep + os.environ.get("PATH", ""),
            "WAYLAND_DISPLAY": "wayland-fake",
            "XDG_SESSION_TYPE": "wayland",
            "YDOTOOL_SOCKET": str(self.socket),
            "LINGER_XKB_LAYOUT": "fr",
            "FAKE_DESKTOP_LOG": str(self.log),
            "FAKE_WL_CLIPBOARD": str(self.root / "clip"),
            "FAKE_WL_PRIMARY": str(self.root / "primary"),
            "FAKE_ACTIVE_FILE": str(self.root / "active"),
            "FAKE_MOUSE_FILE": str(self.root / "mouse"),
        }
        json.dump(self._fixture["mouse"], open(self.root / "mouse", "w", encoding="utf-8"))

    def tearDown(self):
        for owner in list(getattr(self.mod, "clipboards", [])):
            try:
                owner.kill()
            except Exception:
                pass
        self.mod.clipboards = []
        self.tmpdir.cleanup()

    def _install_fakes(self, skip=()):
        for name, body in (
            ("kdotool", KDOTOOT_FAKE),
            ("ydotool", YDTOOL_FAKE),
            ("spectacle", SPECTACLE_FAKE),
            ("wl-copy", WLCOPY_FAKE),
            ("wl-paste", WLPASTE_FAKE),
        ):
            if name not in skip:
                _make_exec(self.bin, name, body)

    def _patched(self, **overrides):
        fixture = dict(self._fixture)
        fixture.update(overrides)
        return mock.patch.multiple(
            self.mod,
            _BACKEND="wayland",
            _BACKEND_REASON="WAYLAND_DISPLAY=wayland-fake",
            _wl_windows=[],
            _wl_windows_at=0.0,
            _wl_public_to_internal={},
            _wl_active_hint="",
            _wl_screen=None,
            _keyboard_layout="azerty",
        ), fixture

    def _call_env(self, fixture):
        return mock.patch.dict(os.environ, dict(self.env, FAKE_DESKTOP_FIXTURE=json.dumps(fixture)))

    def _calls(self):
        if not self.log.exists():
            return []
        return [json.loads(line) for line in self.log.read_text(encoding="utf-8").splitlines() if line.strip()]

    def test_probe_accepts_full_wayland_tool_chain(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "missing", None), mock.patch.object(self.mod, "screen_locked", return_value=False):
            self.assertEqual(self.mod.native_action("probe", []), b"ready")

    def test_probe_refuses_missing_tool_naming_backend_and_dependency(self):
        self._install_fakes()
        guard, fixture = self._patched()
        real_which = self.mod.shutil.which

        def which(name, *args, **kwargs):
            return None if name == "ydotool" else real_which(name, *args, **kwargs)

        with guard, self._call_env(fixture), mock.patch.object(self.mod, "missing", None), \
             mock.patch.object(self.mod.shutil, "which", side_effect=which):
            with self.assertRaisesRegex(ValueError, r"display backend: wayland.*missing Wayland desktop dependency: ydotool"):
                self.mod.native_action("probe", [])

    def test_probe_refuses_missing_ydotool_socket(self):
        self._install_fakes()
        guard, fixture = self._patched()
        self.env["YDOTOOL_SOCKET"] = str(self.root / "no-socket")
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "missing", None):
            with self.assertRaisesRegex(ValueError, "ydotool daemon socket is missing"):
                self.mod.native_action("probe", [])

    def test_screenshot_uses_spectacle_and_returns_png(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture):
            png = self.mod.native_action("screenshot", [])
        self.assertTrue(png.startswith(b"\x89PNG"))
        self.assertIn("spectacle", [call[0] for call in self._calls()])

    def test_list_windows_maps_kwin_uuids_to_stable_public_ids(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture):
            windows = json.loads(self.mod.native_action("list-windows", []))
        public_a = int(self.mod._wayland_public_id(UUID_A))
        public_b = int(self.mod._wayland_public_id(UUID_B))
        self.assertEqual({w["window_id"] for w in windows}, {public_a, public_b})
        alpha = next(w for w in windows if w["window_id"] == public_a)
        self.assertEqual(alpha["pid"], 1234)
        self.assertEqual(alpha["title"], "Alpha")
        self.assertTrue(alpha["active"])
        self.assertEqual(alpha["bounds"], {"x": 100, "y": 50, "width": 800, "height": 600})

    def test_active_window_and_window_title_round_trip_public_id(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture):
            window = self.mod.native_action("active-window", []).decode()
            self.assertEqual(window, self.mod._wayland_public_id(UUID_A))
            title = self.mod.native_action("window-title", [window]).decode()
            self.assertEqual(title, "Alpha")
            pid = self.mod.native_action("window-pid", [window]).decode()
            self.assertEqual(pid, "1234")

    def test_focus_window_activates_internal_uuid_not_public_id(self):
        self._install_fakes()
        guard, fixture = self._patched(active="")
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            public_b = self.mod._wayland_public_id(UUID_B)
            focused = self.mod.native_action("focus-window", [public_b, "4321"])
            self.assertEqual(focused.decode(), public_b)
        activations = [call for call in self._calls() if call[0] == "kdotool" and call[1] == "windowactivate"]
        self.assertEqual(activations, [["kdotool", "windowactivate", UUID_B]])

    def test_focus_window_blocked_by_modal_reports_failed_not_unknown(self):
        self._install_fakes()
        guard, fixture = self._patched(active_locked=True)
        self.mod.outcome = "unknown"
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            public_b = self.mod._wayland_public_id(UUID_B)
            with self.assertRaisesRegex(RuntimeError, "could not be focused"):
                self.mod.native_action("focus-window", [public_b, "4321"])
        self.assertEqual(self.mod.outcome, "failed")

    def test_focus_window_wrong_pid_is_refused_before_any_input(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            with self.assertRaisesRegex(ValueError, "belongs to pid 4321, not 1234"):
                self.mod.native_action("focus-window", [self.mod._wayland_public_id(UUID_B), "1234"])
        self.assertEqual([call for call in self._calls() if call[1:2] == ["windowactivate"]], [])

    def test_key_chord_sends_evdev_pairs_for_azerty_letter(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "_window_role", return_value=""), mock.patch.object(self.mod, "pyatspi", mock.MagicMock()):
            self.mod.native_action("key", ["ctrl+a"])
        keys = [call for call in self._calls() if call[0] == "ydotool" and call[1] == "key"]
        # AZERTY: logical 'a' is the physical key at evdev code 16.
        self.assertEqual(keys, [["ydotool", "key", "29:1", "16:1", "16:0", "29:0"]])

    def test_key_rejects_unknown_key_without_sending_input(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            with self.assertRaisesRegex(ValueError, "unknown key for this display backend"):
                self.mod.native_action("key", ["ctrl+not-a-key"])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])

    def test_click_moves_then_clicks_left_button(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            self.mod.native_action("click", [400, 300])
        calls = self._calls()
        moves = [call for call in calls if call[0] == "ydotool" and call[1] == "mousemove" and call[2] == "--"]
        self.assertTrue(moves)
        self.assertIn(["ydotool", "click", "0x00"], calls)
        # A full ydotool click already presses and releases, so release_input
        # must not add a stray button release afterwards.
        self.assertNotIn(["ydotool", "click", "0x80"], calls)
        # The closed-loop move converges exactly on the requested point.
        self.assertEqual(json.load(open(self.env["FAKE_MOUSE_FILE"], encoding="utf-8")), [400, 300])

    def test_click_outside_screenshot_raises_before_input(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            with self.assertRaisesRegex(ValueError, "coordinates are outside the screenshot"):
                self.mod.native_action("click", [3840, 0])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])

    def test_scroll_down_and_up_use_wheel_axis_with_signs(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "active_window", return_value=""):
            self.mod.native_action("scroll", ["down", 3])
            self.mod.native_action("scroll", ["up", 2])
        wheels = [call for call in self._calls() if call[0] == "ydotool" and "-w" in call]
        self.assertEqual(wheels, [["ydotool", "mousemove", "-w", "--", "0", "3"], ["ydotool", "mousemove", "-w", "--", "0", "-2"]])

    def test_paste_text_owns_both_wayland_selections_and_reads_back(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture):
            self.mod.paste_text("héllo wörld", send_keys=False)
            self.assertEqual(self.mod.read_clipboard_bytes(), "héllo wörld".encode())
        copy_calls = [call for call in self._calls() if call[0] == "wl-copy"]
        self.assertEqual(copy_calls, [["wl-copy", "-f"]])
        self.assertEqual(open(self.env["FAKE_WL_CLIPBOARD"], "rb").read(), "héllo wörld".encode())
        self.mod.clear_clipboards()
        self.assertEqual(self.mod.clipboards, [])

    def test_terminal_paste_targets_primary_and_clipboard(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), \
             mock.patch.object(self.mod, "window_is_terminal", return_value=True), \
             mock.patch.object(self.mod, "desktop_key"):
            self.mod.paste_text("ls\n")
        copy_calls = [call for call in self._calls() if call[0] == "wl-copy"]
        self.assertEqual(sorted(map(str, copy_calls)), sorted([str(["wl-copy", "-f"]), str(["wl-copy", "-f", "-p"])]))

    def test_drag_holds_button_then_releases_it(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=False):
            self.mod.native_action("drag", [100, 100, 300, 200])
        calls = [call for call in self._calls() if call[0] == "ydotool" and call[1] == "click"]
        self.assertEqual(calls, [["ydotool", "click", "0x40"], ["ydotool", "click", "0x80"]])
        self.assertEqual(json.load(open(self.env["FAKE_MOUSE_FILE"], encoding="utf-8")), [300, 200])

    def _eis_double(self):
        """Make _eis_run succeed against a recording fake client and return
        the list of (call, *args) tuples the driver issued."""
        record = []

        class FakeClient:
            def key_pairs(self, pairs):
                record.append(("keys", tuple(pairs)))

            def motion_abs(self, x, y):
                record.append(("motion", x, y))

            def press_button(self, code, state):
                record.append(("button", code, state))

            def wheel(self, notches):
                record.append(("wheel", notches))

        client = FakeClient()
        return record, mock.patch.object(self.mod, "_eis_run", lambda action: (action(client) or True))

    def test_eis_keys_are_preferred_over_ydotool(self):
        self._install_fakes()
        guard, fixture = self._patched()
        record, eis = self._eis_double()
        with guard, self._call_env(fixture), eis, \
             mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "_window_role", return_value=""), \
             mock.patch.object(self.mod, "pyatspi", mock.MagicMock()):
            self.mod.native_action("key", ["ctrl+a"])
        self.assertEqual(record, [("keys", ("29:1", "16:1", "16:0", "29:0"))])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])

    def test_eis_click_warps_absolutely_then_presses_left(self):
        self._install_fakes()
        guard, fixture = self._patched()
        record, eis = self._eis_double()
        with guard, self._call_env(fixture), eis, \
             mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "_wayland_pointer", return_value=(400, 300)):
            self.mod.native_action("click", [400, 300])
        self.assertEqual(record, [("motion", 400, 300), ("button", 272, 1), ("button", 272, 0)])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])

    def test_eis_drag_presses_holds_and_releases_left_button(self):
        self._install_fakes()
        guard, fixture = self._patched()
        record, eis = self._eis_double()
        pointer = {"pos": [100, 100]}

        def follow_pointer():
            return tuple(pointer["pos"])

        def run(action):
            class Follow:
                def key_pairs(self, pairs):
                    pass

                def motion_abs(self, x, y):
                    pointer["pos"] = [x, y]
                    record.append(("motion", x, y))

                def press_button(self, code, state):
                    record.append(("button", code, state))

                def wheel(self, notches):
                    record.append(("wheel", notches))

            action(Follow())
            return True

        with guard, self._call_env(fixture), mock.patch.object(self.mod, "_eis_run", run), \
             mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "_wayland_pointer", follow_pointer):
            self.mod.native_action("drag", [100, 100, 300, 200])
        buttons = [entry for entry in record if entry[0] == "button"]
        self.assertEqual(buttons, [("button", 272, 1), ("button", 272, 0)])
        self.assertEqual(record[-2], ("motion", 300, 200))
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool" and call[1] == "click"], [])

    def test_eis_scroll_uses_signed_wheel_notches(self):
        self._install_fakes()
        guard, fixture = self._patched()
        record, eis = self._eis_double()
        with guard, self._call_env(fixture), eis, \
             mock.patch.object(self.mod, "screen_locked", return_value=False), \
             mock.patch.object(self.mod, "active_window", return_value=""):
            self.mod.native_action("scroll", ["down", 3])
            self.mod.native_action("scroll", ["up", 2])
        self.assertEqual([entry for entry in record if entry[0] == "wheel"], [("wheel", 3), ("wheel", -2)])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])

    def test_chord_pairs_cover_azerty_digits_and_release(self):
        self.mod._keyboard_layout = "azerty"
        self.assertEqual(self.mod._wayland_chord_pairs("Control_L+1"), ["29:1", "42:1", "2:1", "2:0", "42:0", "29:0"])
        self.assertEqual(self.mod._wayland_release_pairs("Control_L+Escape"), ["1:0", "29:0"])
        with self.assertRaises(ValueError):
            self.mod._wayland_evdev_for("bracketleft")

    def test_normalize_key_maps_x11_names_on_wayland(self):
        self.mod._keyboard_layout = "azerty"
        with mock.patch.object(self.mod, "_BACKEND", "wayland"):
            self.assertEqual(self.mod.normalize_key("cmd+s"), "Control_L+s")
            self.assertEqual(self.mod.normalize_key("Page_Up"), "Prior")
            self.assertEqual(self.mod.normalize_key(" "), "space")
            with self.assertRaises(ValueError):
                self.mod.normalize_key("ctrl+bracketleft")

    def test_screen_locked_blocks_input_before_any_tool_call(self):
        self._install_fakes()
        guard, fixture = self._patched()
        with guard, self._call_env(fixture), mock.patch.object(self.mod, "screen_locked", return_value=True):
            with self.assertRaisesRegex(RuntimeError, "SCREEN_LOCKED"):
                self.mod.native_action("key", ["ctrl+a"])
        self.assertEqual([call for call in self._calls() if call[0] == "ydotool"], [])


class AtspiFallbackTests(unittest.TestCase):
    def test_gi_fallback_installs_pyatspi_namespace(self):
        mod = _load_local_linux()
        try:
            import gi
            gi.require_version("Atspi", "2.0")
        except Exception:
            self.skipTest("gi Atspi typelib unavailable")
        self.assertIsNone(mod.missing)
        self.assertTrue(hasattr(mod.pyatspi, "STATE_FOCUSED"))
        self.assertTrue(hasattr(mod.pyatspi, "STATE_SENSITIVE"))
        self.assertTrue(hasattr(mod.pyatspi.Registry, "getDesktop"))
        desktop = mod.pyatspi.Registry.getDesktop(0)
        self.assertGreaterEqual(int(desktop.childCount), 0)
        self.assertEqual(list(mod._iter_children(pymock_node())), [])

    def test_fallback_reports_both_import_errors(self):
        mod = _load_local_linux()
        with mock.patch.dict("sys.modules", {"gi": None}):
            message = mod._install_atspi_gi_fallback("No module named 'pyatspi'")
        self.assertIsNotNone(message)
        self.assertIn("No module named 'pyatspi'", message)
        self.assertIn("gi Atspi fallback unavailable", message)


def pymock_node():
    node = mock.Mock()
    node.childCount = 0
    node.getChildAtIndex = lambda index: None
    return node


if __name__ == "__main__":
    unittest.main()
