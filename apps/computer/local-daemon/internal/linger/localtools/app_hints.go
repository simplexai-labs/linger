package localtools

import (
	"context"
	"encoding/json"
	"path"
	"strings"
)

const maxAppHintBytes = 450

type appHintEntry struct {
	canonicalKey string
	hint         string
}

var darwinAppHints = map[string]appHintEntry{
	"com.apple.finder": {
		canonicalKey: "com.apple.finder",
		hint:         "Finder (com.apple.finder): batch folder creation in one script (v.hotkey(['cmd','shift','n']), v.type(name), v.press('return'), then v.openItem(name)); Return starts/commits inline rename (use v.openItem to open folders/files) and v.moveItem(nameOrIdx, destPath) for moves; Cmd+I opens Get Info in NEW_OWNED_WINDOW.",
	},
	"com.apple.preview": {
		canonicalKey: "com.apple.preview",
		hint:         "Preview (com.apple.preview): floating panels such as Adjust Color appear in NEW_FLOATING_PANEL or list_windows; observe via ui.window(pid, panelWid).observe(), read each AXSlider [range=min..max], and set a numeric string in range via panelView.setValue(idx, value) or click action 'increment'/'decrement', then save on the document window.",
	},
	"com.apple.calculator": {
		canonicalKey: "com.apple.calculator",
		hint:         "Calculator (com.apple.calculator): batch multi-key clicks in one call via await v.clickMany([['AXButton', '1'], ...]) instead of a per-click loop; read the final display value from the trailing observation.",
	},
	"com.apple.textedit": {
		canonicalKey: "com.apple.textedit",
		hint:         "TextEdit (com.apple.textedit): batch new-doc/edit/save in one script using v.press('cmd+n'), v.press('cmd+shift+t'), v.paste(text) (fast multi-line paste), and 1-call await app.saveSheet(path, {openShortcut:['cmd','s']}); use v.press('cmd+option+f') to open Find & Replace directly, and ui.window(pid, wid).observe() to target a specific open window.",
	},
	"com.microsoft.vscode": {
		canonicalKey: "code-editor-mac",
		hint:         "Code Editor: open files or commands via hotkey(['cmd', 'p']) or ['cmd', 'shift', 'p']; for native Save As sheets prefer 1-call await app.saveSheet(path, {openShortcut: ['cmd', 'shift', 's']}).",
	},
	"com.cursor.cursor": {
		canonicalKey: "code-editor-mac",
		hint:         "Code Editor: open files or commands via hotkey(['cmd', 'p']) or ['cmd', 'shift', 'p']; for native Save As sheets prefer 1-call await app.saveSheet(path, {openShortcut: ['cmd', 'shift', 's']}).",
	},
	"com.apple.iwork.numbers": {
		canonicalKey: "spreadsheet-mac",
		hint:         "Spreadsheet: click or focus the target cell before typing or pasting, commit cell edits with Return or Tab, and use await app.saveSheet(path) for Save/Export sheets.",
	},
	"com.microsoft.excel": {
		canonicalKey: "spreadsheet-mac",
		hint:         "Spreadsheet: click or focus the target cell before typing or pasting, commit cell edits with Return or Tab, and use await app.saveSheet(path) for Save/Export sheets.",
	},
	"com.bytedance.lark": {
		canonicalKey: "collab-electron-mac",
		hint:         "Collaboration App: jump to chats or docs via hotkey(['cmd', 'k']) or v.search(query); observe newly opened child windows via ui.computer.list_windows({}).",
	},
	"com.tinyspeck.slackmacgap": {
		canonicalKey: "collab-electron-mac",
		hint:         "Collaboration App: jump to chats or docs via hotkey(['cmd', 'k']) or v.search(query); observe newly opened child windows via ui.computer.list_windows({}).",
	},
}

var windowsAppHints = map[string]appHintEntry{
	"explorer.exe": {
		canonicalKey: "explorer.exe",
		hint:         "File Explorer (explorer.exe): drive controls inside the main HWND via UIA roles/indices; for Save As or Open (#32770) dialogs prefer await app.saveSheet(targetPath) or locate separate top-level HWNDs with ui.computer.list_windows({}).",
	},
	"calculatorapp.exe": {
		canonicalKey: "calculatorapp.exe",
		hint:         "Calculator (calculatorapp.exe): batch multi-key clicks in one call via await v.clickMany([['Button', '1'], ...]) rather than looping one click per call; read the final display from the returned view.",
	},
	"calc.exe": {
		canonicalKey: "calculatorapp.exe",
		hint:         "Calculator (calculatorapp.exe): batch multi-key clicks in one call via await v.clickMany([['Button', '1'], ...]) rather than looping one click per call; read the final display from the returned view.",
	},
	"microsoft.windowscalculator_8wekyb3d8bbwe!app": {
		canonicalKey: "calculatorapp.exe",
		hint:         "Calculator (calculatorapp.exe): batch multi-key clicks in one call via await v.clickMany([['Button', '1'], ...]) rather than looping one click per call; read the final display from the returned view.",
	},
	"notepad.exe": {
		canonicalKey: "notepad.exe",
		hint:         "Notepad (notepad.exe): address the Document/Edit control by index or paste multi-line text via v.paste(text); for Save As dialogs prefer 1-call await app.saveSheet(targetPath).",
	},
	"microsoft.windowsnotepad_8wekyb3d8bbwe!app": {
		canonicalKey: "notepad.exe",
		hint:         "Notepad (notepad.exe): address the Document/Edit control by index or paste multi-line text via v.paste(text); for Save As dialogs prefer 1-call await app.saveSheet(targetPath).",
	},
	"code.exe": {
		canonicalKey: "code.exe",
		hint:         "Code Editor (code.exe): open files or commands via hotkey(['ctrl', 'p']) or ['ctrl', 'shift', 'p']; for native Save As (#32770) dialogs prefer await app.saveSheet(targetPath).",
	},
	"excel.exe": {
		canonicalKey: "excel.exe",
		hint:         "Excel (excel.exe): focus the target cell or Name Box before typing, commit cell edits with Enter or Tab, and use await app.saveSheet(targetPath) for Save As dialogs.",
	},
	"mspaint.exe": {
		canonicalKey: "mspaint.exe",
		hint:         "Paint (mspaint.exe): inspect canvas bounds via observe({screenshot: true}) or v.screenshot({som: true}) for 1:1 logical drawing coordinates, and save via await app.saveSheet(targetPath).",
	},
}

var linuxAppHints = map[string]appHintEntry{
	"gedit": {
		canonicalKey: "gtk-editor",
		hint:         "GTK Editor (gedit): in Open/Save dialogs batch [{tool:'set_value', element:pathEl, value:fullPath}, {tool:'click_element', element:confirmEl}] in one run_actions call; never re-enter the path with type_text/ctrl+a after a completed set_value.",
	},
	"org.gnome.texteditor": {
		canonicalKey: "gtk-editor",
		hint:         "GTK Editor (org.gnome.texteditor): in Open/Save dialogs batch [{tool:'set_value', element:pathEl, value:fullPath}, {tool:'click_element', element:confirmEl}] in one run_actions call; never re-enter the path with type_text/ctrl+a after a completed set_value.",
	},
	"mousepad": {
		canonicalKey: "gtk-editor",
		hint:         "GTK Editor (mousepad): in Open/Save dialogs batch [{tool:'set_value', element:pathEl, value:fullPath}, {tool:'click_element', element:confirmEl}] in one run_actions call; never re-enter the path with type_text/ctrl+a after a completed set_value.",
	},
	"xed": {
		canonicalKey: "gtk-editor",
		hint:         "GTK Editor (xed): in Open/Save dialogs batch [{tool:'set_value', element:pathEl, value:fullPath}, {tool:'click_element', element:confirmEl}] in one run_actions call; never re-enter the path with type_text/ctrl+a after a completed set_value.",
	},
	"pluma": {
		canonicalKey: "gtk-editor",
		hint:         "GTK Editor (pluma): in Open/Save dialogs batch [{tool:'set_value', element:pathEl, value:fullPath}, {tool:'click_element', element:confirmEl}] in one run_actions call; never re-enter the path with type_text/ctrl+a after a completed set_value.",
	},
	"gnome-calculator": {
		canonicalKey: "linux-calculator",
		hint:         "Calculator (gnome-calculator): batch key presses in one ui.computer.run_actions({actions:[{tool:'click_element', element:n}, ...]}) call and read the display = \"value\" from the trailing window state.",
	},
	"galculator": {
		canonicalKey: "linux-calculator",
		hint:         "Calculator (galculator): batch key presses in one ui.computer.run_actions({actions:[{tool:'click_element', element:n}, ...]}) call and read the display = \"value\" from the trailing window state.",
	},
	"kcalc": {
		canonicalKey: "linux-calculator",
		hint:         "Calculator (kcalc): batch key presses in one ui.computer.run_actions({actions:[{tool:'click_element', element:n}, ...]}) call and read the display = \"value\" from the trailing window state.",
	},
	"nautilus": {
		canonicalKey: "linux-file-manager",
		hint:         "File Manager: navigate paths via Ctrl+L location entry + Return or numbered folder controls; verify file operations via updated get_window_state({}).",
	},
	"org.gnome.nautilus": {
		canonicalKey: "linux-file-manager",
		hint:         "File Manager: navigate paths via Ctrl+L location entry + Return or numbered folder controls; verify file operations via updated get_window_state({}).",
	},
	"thunar": {
		canonicalKey: "linux-file-manager",
		hint:         "File Manager: navigate paths via Ctrl+L location entry + Return or numbered folder controls; verify file operations via updated get_window_state({}).",
	},
	"soffice.bin": {
		canonicalKey: "libreoffice",
		hint:         "LibreOffice: commit cell/text edits before opening Save dialogs, and batch path set_value + confirm click in GTK/X11 file choosers.",
	},
}

func normalizeCanonicalAppID(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return ""
	}
	if strings.ContainsAny(trimmed, `/\`) {
		slashNorm := strings.ReplaceAll(trimmed, `\`, "/")
		trimmed = path.Base(slashNorm)
	}
	return trimmed
}

func appHintTable(targetOS string) map[string]appHintEntry {
	switch targetOS {
	case "windows":
		return windowsAppHints
	case "linux":
		return linuxAppHints
	default:
		return darwinAppHints
	}
}

// lookupAppHint resolves a language-agnostic canonical app identifier
// (bundle_id on macOS, AppUserModelID or exe basename on Windows, WM_CLASS or
// binary basename on Linux) to its concise lazy hint. It never matches window
// titles or free-form prose.
func lookupAppHint(targetOS, canonicalID string) (canonicalKey string, hint string, ok bool) {
	norm := normalizeCanonicalAppID(canonicalID)
	if norm == "" {
		return "", "", false
	}
	entry, found := appHintTable(targetOS)[norm]
	if !found {
		return "", "", false
	}
	return entry.canonicalKey, entry.hint, true
}

func lookupAppHintByKey(targetOS, canonicalKey string) (string, bool) {
	if canonicalKey == "" {
		return "", false
	}
	for _, entry := range appHintTable(targetOS) {
		if entry.canonicalKey == canonicalKey {
			return entry.hint, true
		}
	}
	return "", false
}

func nonHostAppID(values ...string) string {
	for _, v := range values {
		s := strings.TrimSpace(v)
		if s == "" || isApplicationFrameHostName(s) {
			continue
		}
		return s
	}
	return ""
}

// extractCanonicalAppIDWithMethod extracts a structured, language-agnostic
// application identifier from computer tool arguments, structured response
// metadata, or (on macOS) PID identity lookup. Window titles are never inspected.
func extractCanonicalAppIDWithMethod(
	ctx context.Context,
	targetOS string,
	method string,
	callArgs json.RawMessage,
	result json.RawMessage,
	pidResolver func(context.Context, int) (string, string, bool),
) string {
	var args struct {
		BundleID    string  `json:"bundle_id"`
		AppID       string  `json:"app_id"`
		AUMID       string  `json:"aumid"`
		WMClass     string  `json:"wm_class"`
		Exe         string  `json:"exe"`
		Executable  string  `json:"executable"`
		App         string  `json:"app"`
		Application string  `json:"application"`
		Name        string  `json:"name"`
		Path        string  `json:"path"`
		PID         float64 `json:"pid"`
		WindowID    float64 `json:"window_id"`
	}
	_ = json.Unmarshal(callArgs, &args)
	if id := nonHostAppID(args.BundleID, args.AppID, args.AUMID, args.WMClass, args.Exe, args.Executable); id != "" {
		return id
	}

	var resp struct {
		Structured struct {
			BundleID   string  `json:"bundle_id"`
			AppID      string  `json:"app_id"`
			AUMID      string  `json:"aumid"`
			WMClass    string  `json:"wm_class"`
			Exe        string  `json:"exe"`
			Executable string  `json:"executable"`
			PID        float64 `json:"pid"`
			Windows    []struct {
				WindowID float64 `json:"window_id"`
				PID      float64 `json:"pid"`
				AppName  string  `json:"app_name"`
				Exe      string  `json:"exe"`
				BundleID string  `json:"bundle_id"`
			} `json:"windows"`
		} `json:"structuredContent"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(result, &resp)
	if id := nonHostAppID(
		resp.Structured.BundleID,
		resp.Structured.AppID,
		resp.Structured.AUMID,
		resp.Structured.WMClass,
		resp.Structured.Exe,
		resp.Structured.Executable,
	); id != "" {
		return id
	}

	pid := int(args.PID)
	if pid <= 0 {
		pid = int(resp.Structured.PID)
	}
	wid := int64(args.WindowID)
	hasAppTargetArg := method == "launch_app" ||
		method == "open_application" ||
		strings.TrimSpace(args.App) != "" ||
		strings.TrimSpace(args.Application) != "" ||
		strings.TrimSpace(args.BundleID) != ""
	if pid > 0 || wid > 0 || hasAppTargetArg {
		for _, win := range resp.Structured.Windows {
			if pid > 0 && win.PID > 0 && int(win.PID) != pid && !isApplicationFrameHostName(win.AppName) && !isApplicationFrameHostName(win.Exe) {
				continue
			}
			if wid > 0 && win.WindowID > 0 && int64(win.WindowID) != wid {
				continue
			}
			if id := nonHostAppID(win.BundleID, win.Exe); id != "" {
				return id
			}
			if rawWinApp := strings.TrimSpace(win.AppName); rawWinApp != "" && !isApplicationFrameHostName(rawWinApp) {
				if _, _, ok := lookupAppHint(targetOS, rawWinApp); ok {
					return rawWinApp
				}
				if _, ok := canonicalAppHintTarget(rawWinApp); ok {
					return rawWinApp
				}
			}
		}
	}

	candidates := []string{args.App, args.Application}
	if method == "launch_app" {
		candidates = append(candidates, args.Name)
		if trimmedPath := strings.TrimSpace(args.Path); trimmedPath != "" {
			base := trimmedPath
			if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
				base = base[idx+1:]
			}
			candidates = append(candidates, base)
		}
	}
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" || isApplicationFrameHostName(candidate) {
			continue
		}
		if _, _, ok := lookupAppHint(targetOS, candidate); ok {
			return candidate
		}
		if targetOS == "windows" {
			if spec := resolveCanonicalWindowsAppSpec(candidate); spec != nil && len(spec.exeNames) > 0 {
				return spec.exeNames[0]
			}
		}
		if _, ok := canonicalAppHintTarget(candidate); ok {
			return candidate
		}
	}

	if pid <= 0 {
		for _, part := range resp.Content {
			trimmed := strings.TrimSpace(part.Text)
			if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
				var meta struct {
					PID float64 `json:"pid"`
				}
				if json.Unmarshal([]byte(trimmed), &meta) == nil && meta.PID > 0 {
					pid = int(meta.PID)
					break
				}
			}
		}
	}
	if targetOS == "darwin" && pid > 0 && pidResolver != nil {
		if bundleID, _, ok := pidResolver(ctx, pid); ok && strings.TrimSpace(bundleID) != "" {
			return bundleID
		}
	}
	return ""
}
