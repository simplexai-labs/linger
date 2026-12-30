import AppKit
import ApplicationServices
import Carbon.HIToolbox
import CoreGraphics
import Darwin
import Foundation

// Standalone macOS CoreGraphics / AppKit / Foundation JSON-line query helper.
// Invoked with `--query-daemon` when compiled into the user cache directory on
// developer hosts without a sibling LingerWindowShare.app bundle.

// BEGIN LINGER_MAC_CG_QUERY
private let macCGQueryReadyProtocol = "linger-cg-query-v1"

private func emitMacCGQueryJSON(_ payload: [String: Any]) {
    guard let data = try? JSONSerialization.data(withJSONObject: payload),
          var line = String(data: data, encoding: .utf8) else {
        return
    }
    line.append("\n")
    try? FileHandle.standardOutput.write(contentsOf: Data(line.utf8))
}

private func sanitizeFiniteDouble(_ value: Double, fallback: Double = 0.0) -> Double {
    value.isFinite ? value : fallback
}

@_silgen_name("_AXUIElementGetWindow")
private func lingerCGQueryAXGetWindow(_ element: AXUIElement, _ windowID: UnsafeMutablePointer<CGWindowID>) -> AXError

@_silgen_name("CGEventSourceSecondsSinceLastEventType")
private func lingerCGEventSourceSecondsSinceLastEventType(_ stateID: Int32, _ eventType: UInt32) -> Double

@_silgen_name("IsSecureEventInputEnabled")
private func lingerIsSecureEventInputEnabled() -> UInt8

private struct MacAXWindowMeta {
    let title: String
    let subrole: String
}

private func queryAXWindowMetaByID(pid: Int, targetWIDs: Set<CGWindowID>) -> [CGWindowID: MacAXWindowMeta] {
    guard pid > 0, pid <= Int(Int32.max), !targetWIDs.isEmpty, AXIsProcessTrusted() else {
        return [:]
    }
    let totalBudgetNs: UInt64 = 250_000_000
    let deadlineNs = DispatchTime.now().uptimeNanoseconds &+ totalBudgetNs
    func remainingTimeoutSeconds() -> Float? {
        let now = DispatchTime.now().uptimeNanoseconds
        if now >= deadlineNs {
            return nil
        }
        let remSec = Float(Double(deadlineNs - now) / 1_000_000_000.0)
        return remSec > 0 ? min(0.25, remSec) : nil
    }
    guard let appTimeout = remainingTimeoutSeconds() else {
        return [:]
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, appTimeout)
    var rawWindows: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &rawWindows) == .success,
          let axWindows = rawWindows as? [AXUIElement] else {
        return [:]
    }
    var out: [CGWindowID: MacAXWindowMeta] = [:]
    for axWin in axWindows {
        guard let widTimeout = remainingTimeoutSeconds() else {
            break
        }
        AXUIElementSetMessagingTimeout(axWin, widTimeout)
        var wid: CGWindowID = 0
        guard lingerCGQueryAXGetWindow(axWin, &wid) == .success, wid > 0, targetWIDs.contains(wid) else {
            continue
        }
        guard let titleTimeout = remainingTimeoutSeconds() else {
            break
        }
        AXUIElementSetMessagingTimeout(axWin, titleTimeout)
        var rawTitle: CFTypeRef?
        _ = AXUIElementCopyAttributeValue(axWin, kAXTitleAttribute as CFString, &rawTitle)
        let axTitle = ((rawTitle as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        var resolvedTitle = axTitle
        var subrole = ""
        if resolvedTitle.isEmpty {
            guard let descTimeout = remainingTimeoutSeconds() else {
                break
            }
            AXUIElementSetMessagingTimeout(axWin, descTimeout)
            var rawDesc: CFTypeRef?
            _ = AXUIElementCopyAttributeValue(axWin, kAXDescriptionAttribute as CFString, &rawDesc)
            resolvedTitle = ((rawDesc as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        }
        if resolvedTitle.isEmpty {
            guard let subroleTimeout = remainingTimeoutSeconds() else {
                break
            }
            AXUIElementSetMessagingTimeout(axWin, subroleTimeout)
            var rawSubrole: CFTypeRef?
            _ = AXUIElementCopyAttributeValue(axWin, kAXSubroleAttribute as CFString, &rawSubrole)
            subrole = ((rawSubrole as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        }
        out[wid] = MacAXWindowMeta(title: resolvedTitle, subrole: subrole)
        if out.count >= targetWIDs.count {
            break
        }
    }
    return out
}

private func fallbackAXPanelTitle(_ meta: MacAXWindowMeta?) -> String {
    guard let meta else {
        return ""
    }
    if !meta.title.isEmpty {
        return meta.title
    }
    switch meta.subrole {
    case "AXFloatingWindow", "AXSystemFloatingWindow", "AXDialog", "AXSystemDialog":
        return meta.subrole
    default:
        return ""
    }
}

private func queryWindowDisplayInfo(pid: Int, windowID: Int64) -> [String: Any] {
    guard pid > 0, windowID > 0, windowID <= Int64(UInt32.max) else {
        return ["found": false]
    }
    let list = CGWindowListCopyWindowInfo([.optionIncludingWindow], CGWindowID(windowID)) as? [[String: Any]] ?? []
    guard let w = list.first else {
        return ["found": false]
    }
    guard let ownerPID = (w[kCGWindowOwnerPID as String] as? NSNumber)?.intValue,
          ownerPID == pid else {
        return ["found": false]
    }
    let bounds = w[kCGWindowBounds as String] as? [String: Any]
    let alpha = sanitizeFiniteDouble((w[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0, fallback: 1.0)
    let width = sanitizeFiniteDouble((bounds?["Width"] as? NSNumber)?.doubleValue ?? 0.0)
    let height = sanitizeFiniteDouble((bounds?["Height"] as? NSNumber)?.doubleValue ?? 0.0)
    // Treat omitted kCGWindowIsOnscreen as off-screen to match windowDisplayScript.
    let onScreen = (w[kCGWindowIsOnscreen as String] as? Bool) == true
    let layer = (w[kCGWindowLayer as String] as? NSNumber)?.intValue ?? 0
    return [
        "found": true,
        "on_screen": onScreen,
        "layer": layer,
        "alpha": alpha,
        "width": width,
        "height": height,
    ]
}

private func queryModalPanels(pid: Int, layers: [Int], allowAXFallback: Bool = false) -> [[String: Any]] {
    guard pid > 0, !layers.isEmpty else {
        return []
    }
    let layerSet = Set(layers)
    let list = CGWindowListCopyWindowInfo([.optionOnScreenOnly], kCGNullWindowID) as? [[String: Any]] ?? []
    var pendingIndices: [(index: Int, wid: CGWindowID)] = []
    var out: [[String: Any]] = []
    for w in list {
        guard let ownerPID = (w[kCGWindowOwnerPID as String] as? NSNumber)?.intValue,
              ownerPID == pid,
              let layer = (w[kCGWindowLayer as String] as? NSNumber)?.intValue,
              layerSet.contains(layer) else {
            continue
        }
        if (w[kCGWindowIsOnscreen as String] as? Bool) == false {
            continue
        }
        let alpha = sanitizeFiniteDouble((w[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0, fallback: 1.0)
        if alpha <= 0.01 {
            continue
        }
        let bounds = w[kCGWindowBounds as String] as? [String: Any]
        let width = sanitizeFiniteDouble((bounds?["Width"] as? NSNumber)?.doubleValue ?? 0.0)
        let height = sanitizeFiniteDouble((bounds?["Height"] as? NSNumber)?.doubleValue ?? 0.0)
        if width <= 40.0 || height <= 40.0 {
            continue
        }
        guard let windowNumber = w[kCGWindowNumber as String] as? NSNumber else {
            continue
        }
        let title = (w[kCGWindowName as String] as? String) ?? ""
        let idx = out.count
        if allowAXFallback && title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            pendingIndices.append((index: idx, wid: windowNumber.uint32Value))
        }
        out.append([
            "window_id": windowNumber,
            "title": title,
            "layer": layer,
            "width": width,
            "height": height,
            "alpha": alpha,
        ])
    }
    if allowAXFallback && !pendingIndices.isEmpty {
        let targetWIDs = Set(pendingIndices.map(\.wid))
        let axByWID = queryAXWindowMetaByID(pid: pid, targetWIDs: targetWIDs)
        for pending in pendingIndices {
            let resolved = fallbackAXPanelTitle(axByWID[pending.wid])
            if !resolved.isEmpty {
                out[pending.index]["title"] = resolved
            }
        }
    }
    return out
}

private func queryAllFloatingPanels(layer: Int) -> [[String: Any]] {
    let selfPID = Int(ProcessInfo.processInfo.processIdentifier)
    let list = CGWindowListCopyWindowInfo([.optionOnScreenOnly], kCGNullWindowID) as? [[String: Any]] ?? []
    var out: [[String: Any]] = []
    for w in list {
        guard let winLayer = (w[kCGWindowLayer as String] as? NSNumber)?.intValue,
              winLayer == layer else {
            continue
        }
        if (w[kCGWindowIsOnscreen as String] as? Bool) == false {
            continue
        }
        let pid = (w[kCGWindowOwnerPID as String] as? NSNumber)?.intValue ?? 0
        if pid <= 0 || pid == selfPID {
            continue
        }
        let title = (w[kCGWindowName as String] as? String) ?? ""
        if title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            continue
        }
        let alpha = sanitizeFiniteDouble((w[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0, fallback: 1.0)
        if alpha <= 0.01 {
            continue
        }
        let bounds = w[kCGWindowBounds as String] as? [String: Any]
        let width = sanitizeFiniteDouble((bounds?["Width"] as? NSNumber)?.doubleValue ?? 0.0)
        let height = sanitizeFiniteDouble((bounds?["Height"] as? NSNumber)?.doubleValue ?? 0.0)
        if width <= 40.0 || height <= 40.0 {
            continue
        }
        guard let windowNumber = w[kCGWindowNumber as String] as? NSNumber else {
            continue
        }
        let appName = (w[kCGWindowOwnerName as String] as? String) ?? ""
        let lowerApp = appName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        switch lowerApp {
        case "cua-driver", "linger-window-share", "lingerwindowshare", "linger window share", "window server", "windowserver", "screencapturekit":
            continue
        default:
            break
        }
        if let running = NSRunningApplication(processIdentifier: pid_t(pid)),
           let bid = running.bundleIdentifier?.lowercased(),
           bid.hasPrefix("com.heylinger.window-share") {
            continue
        }
        out.append([
            "window_id": windowNumber,
            "pid": pid,
            "app_name": appName,
            "title": title,
            "layer": winLayer,
            "width": width,
            "height": height,
            "alpha": alpha,
        ])
    }
    return out
}

private func dictStringForPlatformKey(_ dict: [String: Any], key: String) -> String? {
    if let value = dict[key + "-macos"] as? String {
        return value
    }
    return dict[key] as? String
}

private func nsDictStringForPlatformKey(_ dict: NSDictionary, key: String) -> String? {
    if let value = dict[key + "-macos"] as? String {
        return value
    }
    return dict[key] as? String
}

private func bundleInfoString(
    _ bundle: Bundle,
    fullPath: String,
    key: String,
    preferredLanguages: [String]
) -> String? {
    let localizations = bundle.localizations
    if !localizations.isEmpty {
        let preferred = Bundle.preferredLocalizations(from: localizations, forPreferences: preferredLanguages)
        let loctable = bundle.url(forResource: "InfoPlist", withExtension: "loctable")
            .flatMap { NSDictionary(contentsOf: $0) }
        for loc in preferred {
            if let table = loctable?[loc] as? [String: Any],
               let value = dictStringForPlatformKey(table, key: key) {
                return value
            }
            if let stringsURL = bundle.url(
                forResource: "InfoPlist",
                withExtension: "strings",
                subdirectory: nil,
                localization: loc
            ),
               let dict = NSDictionary(contentsOf: stringsURL),
               let value = nsDictStringForPlatformKey(dict, key: key) {
                return value
            }
        }
    }
    if let dict = bundle.localizedInfoDictionary,
       let value = dictStringForPlatformKey(dict, key: key) {
        return value
    }
    if let dict = bundle.infoDictionary,
       let value = dictStringForPlatformKey(dict, key: key) {
        return value
    }
    let plistPath = (fullPath as NSString).appendingPathComponent("Contents/Info.plist")
    if let raw = NSDictionary(contentsOfFile: plistPath),
       let value = nsDictStringForPlatformKey(raw, key: key) {
        return value
    }
    return nil
}

private func queryAppPathByName(_ rawName: String, customDirs: [String]? = nil) -> String {
    let want = rawName.lowercased()
    guard !want.isEmpty else {
        return ""
    }
    let fm = FileManager.default
    let home = NSHomeDirectory()
    let preferredLanguages = Locale.preferredLanguages
    let dirs = customDirs ?? [
        "/Applications",
        home + "/Applications",
        "/System/Applications",
        "/Applications/Utilities",
        "/System/Applications/Utilities",
    ]
    for dir in dirs {
        let items = (try? fm.contentsOfDirectory(atPath: dir)) ?? []
        for item in items where item.hasSuffix(".app") {
            let fullPath = dir + "/" + item
            guard let bundle = Bundle(path: fullPath) else {
                continue
            }
            for key in ["CFBundleDisplayName", "CFBundleName"] {
                if let value = bundleInfoString(
                    bundle,
                    fullPath: fullPath,
                    key: key,
                    preferredLanguages: preferredLanguages
                ),
                   value.lowercased() == want {
                    return fullPath
                }
            }
        }
    }
    return ""
}

private func activateProcessPID(_ pid: Int) -> String {
    guard pid > 0, pid <= Int(Int32.max),
          let app = NSRunningApplication(processIdentifier: pid_t(pid)) else {
        return ""
    }
    if app.isHidden {
        _ = app.unhide()
    }
    let ignoreOtherApps = NSApplication.ActivationOptions(rawValue: 1 << 1)
    let activated = app.activate(options: ignoreOtherApps)
    if AXIsProcessTrusted() && (!activated || !app.isActive) {
        let axApp = AXUIElementCreateApplication(pid_t(pid))
        AXUIElementSetMessagingTimeout(axApp, 0.25)
        _ = AXUIElementSetAttributeValue(axApp, kAXFrontmostAttribute as CFString, kCFBooleanTrue)
    }
    return "ok"
}

private func isAXTrustedForWindows(probePID: Int) -> Bool {
    guard AXIsProcessTrusted() else {
        return false
    }
    guard probePID > 0, probePID <= Int(Int32.max) else {
        return true
    }
    let app = AXUIElementCreateApplication(pid_t(probePID))
    AXUIElementSetMessagingTimeout(app, 0.25)
    var rawWindows: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &rawWindows) == .success,
          let axWindows = rawWindows as? [AXUIElement] else {
        return false
    }
    for axWin in axWindows {
        AXUIElementSetMessagingTimeout(axWin, 0.25)
        var wid: CGWindowID = 0
        if lingerCGQueryAXGetWindow(axWin, &wid) == .success, wid > 0 {
            return true
        }
    }
    return false
}

private func enableElectronAccessibility(pid: Int) -> [String: Any] {
    guard pid > 0, pid <= Int(Int32.max), AXIsProcessTrusted() else {
        return ["applied": false, "reason": "not_trusted_or_invalid_pid"]
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.25)
    let manualErr = AXUIElementSetAttributeValue(
        app,
        "AXManualAccessibility" as CFString,
        kCFBooleanTrue
    )
    let enhancedErr = AXUIElementSetAttributeValue(
        app,
        "AXEnhancedUserInterface" as CFString,
        kCFBooleanTrue
    )
    return [
        "applied": manualErr == .success || enhancedErr == .success,
        "manual_err": Int(manualErr.rawValue),
        "enhanced_err": Int(enhancedErr.rawValue),
    ]
}

private func axCopyStringAttr(_ element: AXUIElement, _ attr: CFString) -> (value: String, error: AXError) {
    var raw: CFTypeRef?
    let err = AXUIElementCopyAttributeValue(element, attr, &raw)
    if err != .success {
        return ("", err)
    }
    if let str = raw as? String {
        return (str, .success)
    }
    return ("", .failure)
}

private func axStringAttr(_ element: AXUIElement, _ attr: CFString) -> String {
    axCopyStringAttr(element, attr).value
}

private func backgroundAXTypeText(pid: Int, windowID: Int64, text: String, replaceAll: Bool) -> [String: Any] {
    guard pid > 0, pid <= Int(Int32.max), AXIsProcessTrusted() else {
        return ["status": "ineligible", "reason": "not_trusted_or_invalid_pid"]
    }
    if windowID > Int64(UInt32.max) {
        return ["status": "ineligible", "reason": "invalid_window_id"]
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.25)
    var rawFocused: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXFocusedUIElementAttribute as CFString, &rawFocused) == .success,
          let rawRef = rawFocused,
          CFGetTypeID(rawRef) == AXUIElementGetTypeID() else {
        return ["status": "ineligible", "reason": "no_focused_element"]
    }
    let focused = unsafeBitCast(rawRef, to: AXUIElement.self)
    AXUIElementSetMessagingTimeout(focused, 0.25)

    // Lock 1: Never target password/secure fields or any web-content area (fail-closed on any unreadable role/subrole/ancestor).
    let (role, roleErr) = axCopyStringAttr(focused, kAXRoleAttribute as CFString)
    guard roleErr == .success, !role.isEmpty else {
        return ["status": "ineligible", "reason": "role_unreadable"]
    }
    let (subrole, subroleErr) = axCopyStringAttr(focused, kAXSubroleAttribute as CFString)
    guard subroleErr == .success || subroleErr == .attributeUnsupported || subroleErr == .noValue else {
        return ["status": "ineligible", "reason": "subrole_unreadable", "role": role]
    }
    if role == "AXSecureTextField" || subrole == "AXSecureTextField" || subrole == "AXPasswordField" || role == "AXWebArea" {
        return ["status": "ineligible", "reason": "secure_or_web_area", "role": role]
    }
    var ancestor = focused
    var reachedNativeRoot = false
    var matchedRequestedWindow = windowID <= 0
    for _ in 0..<64 {
        var rawParent: CFTypeRef?
        let parentErr = AXUIElementCopyAttributeValue(ancestor, kAXParentAttribute as CFString, &rawParent)
        if parentErr == .noValue || parentErr == .attributeUnsupported {
            break
        }
        guard parentErr == .success,
              let parentRef = rawParent,
              CFGetTypeID(parentRef) == AXUIElementGetTypeID() else {
            return ["status": "ineligible", "reason": "ancestor_unreadable", "role": role]
        }
        let parent = unsafeBitCast(parentRef, to: AXUIElement.self)
        AXUIElementSetMessagingTimeout(parent, 0.15)
        let (parentRole, parentRoleErr) = axCopyStringAttr(parent, kAXRoleAttribute as CFString)
        guard parentRoleErr == .success, !parentRole.isEmpty else {
            return ["status": "ineligible", "reason": "ancestor_role_unreadable", "role": role]
        }
        let (parentSubrole, parentSubroleErr) = axCopyStringAttr(parent, kAXSubroleAttribute as CFString)
        guard parentSubroleErr == .success || parentSubroleErr == .attributeUnsupported || parentSubroleErr == .noValue else {
            return ["status": "ineligible", "reason": "ancestor_subrole_unreadable", "role": role]
        }
        if parentRole == "AXWebArea" || parentRole == "AXSecureTextField" || parentSubrole == "AXSecureTextField" || parentSubrole == "AXPasswordField" {
            return ["status": "ineligible", "reason": "secure_or_web_area", "role": parentRole]
        }
        if parentRole == "AXWindow" {
            if windowID > 0 {
                var wid: CGWindowID = 0
                if lingerCGQueryAXGetWindow(parent, &wid) != .success || wid != CGWindowID(windowID) {
                    return ["status": "ineligible", "reason": "window_mismatch", "role": role]
                }
                matchedRequestedWindow = true
            }
            reachedNativeRoot = true
            break
        }
        if parentRole == "AXApplication" {
            reachedNativeRoot = true
            break
        }
        ancestor = parent
    }
    guard reachedNativeRoot else {
        return ["status": "ineligible", "reason": "ancestor_root_unreached", "role": role]
    }
    guard matchedRequestedWindow else {
        return ["status": "ineligible", "reason": "window_mismatch", "role": role]
    }

    // Lock 3: Whole-value write semantics on native editable text controls only (fail-closed if existing value cannot be confirmed empty).
    let allowedRoles: Set<String> = ["AXTextField", "AXTextArea", "AXComboBox", "AXSearchField"]
    guard allowedRoles.contains(role) else {
        return ["status": "ineligible", "reason": "unsupported_role", "role": role]
    }
    var settable = DarwinBoolean(false)
    guard AXUIElementIsAttributeSettable(focused, kAXValueAttribute as CFString, &settable) == .success,
          settable.boolValue else {
        return ["status": "ineligible", "reason": "value_not_settable", "role": role]
    }
    if !replaceAll {
        let (existing, existingErr) = axCopyStringAttr(focused, kAXValueAttribute as CFString)
        let confirmedEmpty = (existingErr == .success && existing.isEmpty) || existingErr == .noValue
        if !confirmedEmpty {
            return ["status": "ineligible", "reason": "non_empty_or_unreadable_field", "role": role]
        }
    }

    // Lock 4: Write AXValue once and verify readback; caller must never replay HID on mismatch or ambiguous error.
    let setErr = AXUIElementSetAttributeValue(focused, kAXValueAttribute as CFString, text as CFString)
    if setErr != .success {
        switch setErr {
        case .attributeUnsupported, .actionUnsupported, .illegalArgument, .invalidUIElement, .notImplemented, .apiDisabled, .parameterizedAttributeUnsupported:
            return ["status": "write_not_applied", "ax_error": Int(setErr.rawValue), "role": role]
        default:
            return ["status": "write_unknown", "ax_error": Int(setErr.rawValue), "role": role]
        }
    }
    let (readback, readbackErr) = axCopyStringAttr(focused, kAXValueAttribute as CFString)
    if readbackErr == .success && readback == text {
        return ["status": "verified", "role": role]
    }
    return ["status": "readback_mismatch", "written": true, "role": role]
}

private func axElementFrame(_ element: AXUIElement) -> CGRect? {
    var rawPos: CFTypeRef?
    var rawSize: CFTypeRef?
    guard AXUIElementCopyAttributeValue(element, kAXPositionAttribute as CFString, &rawPos) == .success,
          AXUIElementCopyAttributeValue(element, kAXSizeAttribute as CFString, &rawSize) == .success,
          let posRef = rawPos, let sizeRef = rawSize,
          CFGetTypeID(posRef) == AXValueGetTypeID(),
          CFGetTypeID(sizeRef) == AXValueGetTypeID() else {
        return nil
    }
    var pt = CGPoint.zero
    var sz = CGSize.zero
    guard AXValueGetValue(unsafeBitCast(posRef, to: AXValue.self), .cgPoint, &pt),
          AXValueGetValue(unsafeBitCast(sizeRef, to: AXValue.self), .cgSize, &sz),
          sz.width > 0, sz.height > 0 else {
        return nil
    }
    return CGRect(origin: pt, size: sz)
}

private func backgroundAXPress(
    pid: Int,
    windowID: Int64,
    role: String,
    identifier: String,
    label: String,
    hasPoint: Bool,
    screenX: Double,
    screenY: Double
) -> [String: Any] {
    guard pid > 0, pid <= Int(Int32.max),
          windowID > 0, windowID <= Int64(UInt32.max),
          !role.isEmpty,
          (!identifier.isEmpty || !label.isEmpty),
          AXIsProcessTrusted() else {
        return ["status": "ineligible", "reason": "invalid_or_untrusted"]
    }
    let totalBudgetNs: UInt64 = 250_000_000
    let deadlineNs = DispatchTime.now().uptimeNanoseconds &+ totalBudgetNs
    func remainingSec() -> Float? {
        let now = DispatchTime.now().uptimeNanoseconds
        if now >= deadlineNs { return nil }
        let rem = Float(Double(deadlineNs - now) / 1_000_000_000.0)
        return rem > 0 ? min(0.20, rem) : nil
    }
    guard let appT = remainingSec() else {
        return ["status": "ineligible", "reason": "budget_exceeded"]
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, appT)
    var rawWindows: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &rawWindows) == .success,
          let axWindows = rawWindows as? [AXUIElement] else {
        return ["status": "ineligible", "reason": "no_windows"]
    }
    var targetWindow: AXUIElement?
    let wantWID = CGWindowID(windowID)
    for axWin in axWindows {
        guard let t = remainingSec() else { break }
        AXUIElementSetMessagingTimeout(axWin, t)
        var wid: CGWindowID = 0
        if lingerCGQueryAXGetWindow(axWin, &wid) == .success, wid == wantWID {
            targetWindow = axWin
            break
        }
    }
    guard let rootWin = targetWindow else {
        return ["status": "ineligible", "reason": "window_not_found"]
    }

    // Walk native AX descendants of targetWindow, skipping AXWebArea, AXMenuBar,
    // and deep file-list containers (AXOutline/AXBrowser/AXTable/AXList) so
    // Save/Open sheet buttons (e.g. OKButton) are reached before maxNodes.
    var queue: [AXUIElement] = [rootWin]
    var head = 0
    var visited = 0
    let maxNodes = 512
    var truncated = false
    var matches: [AXUIElement] = []
    while head < queue.count && visited < maxNodes {
        guard let t = remainingSec() else {
            return ["status": "ineligible", "reason": "walk_timeout"]
        }
        let el = queue[head]
        head += 1
        visited += 1
        AXUIElementSetMessagingTimeout(el, t)
        let elRole = axStringAttr(el, kAXRoleAttribute as CFString)
        if elRole == "AXWebArea" || elRole == "AXMenuBar" || elRole == "AXOutline" || elRole == "AXBrowser" || elRole == "AXTable" || elRole == "AXList" {
            continue
        }
        if elRole == role {
            let subrole = axStringAttr(el, kAXSubroleAttribute as CFString)
            if subrole == "AXCloseButton" || subrole == "AXMinimizeButton" || subrole == "AXZoomButton" || subrole == "AXFullScreenButton" {
                continue
            }
            var matched = false
            if !identifier.isEmpty {
                let elID = axStringAttr(el, kAXIdentifierAttribute as CFString)
                matched = (elID == identifier)
            } else {
                let title = axStringAttr(el, kAXTitleAttribute as CFString)
                let desc = axStringAttr(el, kAXDescriptionAttribute as CFString)
                matched = (title == label || desc == label)
            }
            if matched {
                matches.append(el)
            }
        }
        var rawKids: CFTypeRef?
        if AXUIElementCopyAttributeValue(el, kAXChildrenAttribute as CFString, &rawKids) == .success,
           let kids = rawKids as? [AXUIElement] {
            for kid in kids {
                if queue.count < maxNodes {
                    queue.append(kid)
                } else {
                    truncated = true
                }
            }
        }
    }
    if head < queue.count {
        truncated = true
    }
    if matches.isEmpty {
        return ["status": "ineligible", "reason": truncated ? "tree_truncated" : "not_found"]
    }
    // Always verify label when both identifier and label are provided (including single-match)
    // so a stale or truncated snapshot never presses an unrelated button sharing an identifier.
    if !identifier.isEmpty && !label.isEmpty {
        matches = matches.filter { el in
            axStringAttr(el, kAXTitleAttribute as CFString) == label ||
                axStringAttr(el, kAXDescriptionAttribute as CFString) == label
        }
        if matches.isEmpty {
            return ["status": "ineligible", "reason": "label_mismatch"]
        }
    }
    // Always verify frame geometry whenever a snapshot screen point is present,
    // including single-match, so truncated or mutated trees cannot click the wrong control.
    var frameVerified = false
    if hasPoint {
        let pt = CGPoint(x: screenX, y: screenY)
        matches = matches.filter { el in
            guard let frame = axElementFrame(el) else { return false }
            return frame.insetBy(dx: -4, dy: -4).contains(pt)
        }
        if matches.isEmpty {
            return ["status": "ineligible", "reason": "point_mismatch"]
        }
        frameVerified = true
    }
    if truncated && !frameVerified {
        return ["status": "ineligible", "reason": "tree_truncated"]
    }
    guard matches.count == 1, let target = matches.first else {
        return ["status": "ineligible", "reason": "ambiguous_match", "count": matches.count]
    }
    var rawEnabled: CFTypeRef?
    if AXUIElementCopyAttributeValue(target, kAXEnabledAttribute as CFString, &rawEnabled) == .success,
       let enabled = rawEnabled as? Bool, !enabled {
        return ["status": "ineligible", "reason": "disabled"]
    }
    var rawActions: CFArray?
    guard AXUIElementCopyActionNames(target, &rawActions) == .success,
          let actions = rawActions as? [String],
          actions.contains(kAXPressAction as String) else {
        return ["status": "ineligible", "reason": "no_press_action"]
    }
    AXUIElementSetMessagingTimeout(target, 0.5)
    let pressErr = AXUIElementPerformAction(target, kAXPressAction as CFString)
    if pressErr == .success {
        return ["status": "pressed", "role": role]
    }
    switch pressErr {
    case .actionUnsupported, .attributeUnsupported, .illegalArgument, .invalidUIElement, .notImplemented, .apiDisabled, .parameterizedAttributeUnsupported:
        return ["status": "press_not_applied", "ax_error": Int(pressErr.rawValue), "role": role]
    default:
        return ["status": "press_unknown", "ax_error": Int(pressErr.rawValue), "role": role]
    }
}

private func pasteboardChangeCount() -> Int {
    NSPasteboard.general.changeCount
}

private func pasteboardSaveAndSet(_ text: String) -> [String: Any] {
    let pb = NSPasteboard.general
    var saved: [[String: Data]] = []
    if let items = pb.pasteboardItems {
        saved.reserveCapacity(items.count)
        for item in items {
            var kept: [String: Data] = [:]
            for type in item.types {
                if let data = item.data(forType: type) {
                    kept[type.rawValue] = data
                }
            }
            saved.append(kept)
        }
    }
    guard let archivedData = try? PropertyListSerialization.data(
        fromPropertyList: saved,
        format: .binary,
        options: 0
    ) else {
        return ["ok": false, "error": "archive_failed"]
    }
    let archiveBase64 = archivedData.base64EncodedString()
    // Stay well under Go's 4 MiB JSON-line scanner cap; leave clipboard
    // untouched so caller can safely fall back without losing user data.
    if archiveBase64.utf8.count > 2 * 1024 * 1024 {
        return ["ok": false, "error": "archive_too_large"]
    }
    pb.clearContents()
    pb.setString(text, forType: .string)
    pb.setString("", forType: NSPasteboard.PasteboardType("org.nspasteboard.TransientType"))
    pb.setString("", forType: NSPasteboard.PasteboardType("org.nspasteboard.ConcealedType"))
    return [
        "ok": true,
        "change_count": pb.changeCount,
        "archive": archiveBase64,
    ]
}

private func pasteboardRestore(expectedCount: Int, archiveBase64: String) -> [String: Any] {
    let pb = NSPasteboard.general
    if pb.changeCount != expectedCount {
        return ["status": "changed"]
    }
    guard let data = Data(base64Encoded: archiveBase64, options: .ignoreUnknownCharacters),
          let raw = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil),
          let saved = raw as? [[String: Data]] else {
        return ["status": "invalid_archive"]
    }
    var items: [NSPasteboardItem] = []
    items.reserveCapacity(saved.count)
    for kept in saved {
        let item = NSPasteboardItem()
        for (typeRaw, bytes) in kept {
            item.setData(bytes, forType: NSPasteboard.PasteboardType(typeRaw))
        }
        items.append(item)
    }
    pb.clearContents()
    if !items.isEmpty {
        pb.writeObjects(items)
    }
    return ["status": "restored"]
}

private func queryMacHIDIdleSeconds() -> Double {
    let raw = lingerCGEventSourceSecondsSinceLastEventType(
        CGEventSourceStateID.hidSystemState.rawValue,
        UInt32.max
    )
    return sanitizeFiniteDouble(raw, fallback: 9999.0)
}

private struct MacProcessMeta {
    let ownerLower: String
    let bundleIDLower: String
    let execLower: String
}

private func resolveMacProcessMeta(pid: Int, ownerName: String, cache: inout [Int: MacProcessMeta]) -> MacProcessMeta {
    let ownerLower = ownerName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    if pid > 0, let cached = cache[pid] {
        if cached.ownerLower == ownerLower || ownerLower.isEmpty {
            return cached
        }
        return MacProcessMeta(ownerLower: ownerLower, bundleIDLower: cached.bundleIDLower, execLower: cached.execLower)
    }
    var bundleIDLower = ""
    var execLower = ""
    if pid > 0, pid <= Int(Int32.max),
       let running = NSRunningApplication(processIdentifier: pid_t(pid)) {
        bundleIDLower = (running.bundleIdentifier ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        execLower = (running.executableURL?.lastPathComponent ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    }
    let meta = MacProcessMeta(ownerLower: ownerLower, bundleIDLower: bundleIDLower, execLower: execLower)
    if pid > 0 {
        cache[pid] = meta
    }
    return meta
}

private func drainMainRunLoopSources() {
    for _ in 0..<64 {
        if CFRunLoopRunInMode(CFRunLoopMode.defaultMode, 0.0, true) != .handledSource {
            break
        }
    }
}

private func queryLiveFrontmostApplication(targetPID: Int, cache: inout [Int: MacProcessMeta]) -> NSRunningApplication? {
    drainMainRunLoopSources()
    let wsFront = NSWorkspace.shared.frontmostApplication
    if let wsFront = wsFront, wsFront.isActive {
        let wsPID = Int(wsFront.processIdentifier)
        if wsPID > 0 {
            let wsMeta = resolveMacProcessMeta(pid: wsPID, ownerName: wsFront.localizedName ?? "", cache: &cache)
            if isMacSystemPromptProcess(meta: wsMeta) {
                return wsFront
            }
        }
    }
    if targetPID > 0, targetPID <= Int(Int32.max),
       let targetApp = NSRunningApplication(processIdentifier: pid_t(targetPID)),
       targetApp.isActive {
        return targetApp
    }
    if let wsFront = wsFront, wsFront.isActive {
        return wsFront
    }
    if let active = NSWorkspace.shared.runningApplications.first(where: { $0.isActive }) {
        return active
    }
    return wsFront
}

private func isMacLingerWindowShareProcess(meta: MacProcessMeta, pid: Int) -> Bool {
    if pid == Int(ProcessInfo.processInfo.processIdentifier) {
        return true
    }
    if meta.bundleIDLower.hasPrefix("com.heylinger.window-share") || meta.execLower == "linger-window-share" {
        return true
    }
    switch meta.ownerLower {
    case "linger-window-share", "lingerwindowshare", "linger window share":
        return true
    default:
        return false
    }
}

private func isMacSystemPromptProcess(meta: MacProcessMeta) -> Bool {
    switch meta.bundleIDLower {
    case "com.apple.securityagent",
         "com.apple.coreservices.uiagent",
         "com.apple.localauthenticationuiagent",
         "com.apple.coreauthui",
         "com.apple.usernotificationcenter",
         "com.apple.loginwindow",
         "com.apple.universalaccessauthwarn":
        return true
    default:
        break
    }
    switch meta.execLower {
    case "securityagent", "coreservicesuiagent", "localauthenticationuiagent", "coreauthui", "usernotificationcenter", "loginwindow", "universalaccessauthwarn":
        return true
    default:
        break
    }
    switch meta.ownerLower {
    case "securityagent", "coreservicesuiagent", "localauthenticationuiagent", "coreauthui", "usernotificationcenter", "loginwindow", "universalaccessauthwarn":
        return true
    default:
        return false
    }
}

private func isMacNonBlockingShellLayer0(meta: MacProcessMeta) -> Bool {
    if meta.bundleIDLower.hasPrefix("com.apple.wallpaper") ||
        meta.bundleIDLower.hasPrefix("com.heylinger.cursor") {
        return true
    }
    switch meta.bundleIDLower {
    case "com.apple.dock",
         "com.apple.controlcenter",
         "com.apple.systemuiserver",
         "com.apple.windowmanager",
         "com.apple.screencapturekit",
         "com.apple.screencaptureui",
         "com.apple.screensharing",
         "com.apple.screensharingagent",
         "com.apple.replayd":
        return true
    default:
        break
    }
    switch meta.execLower {
    case "windowserver", "dock", "controlcenter", "systemuiserver", "windowmanager", "wallpaperagent", "wallpapervideoextension", "screencapturekit", "screencaptureui", "screensharingagent", "replayd", "cua-driver":
        return true
    default:
        break
    }
    switch meta.ownerLower {
    case "window server", "windowserver", "dock", "wallpaper", "control center", "screencapturekit", "screencaptureui", "screensharingagent", "screen sharing", "replayd", "cua-driver":
        return true
    default:
        return false
    }
}

private func isMacIgnoredOverlayForPoint(meta: MacProcessMeta, layer: Int) -> Bool {
    if meta.bundleIDLower.hasPrefix("com.apple.wallpaper") ||
        meta.bundleIDLower.hasPrefix("com.heylinger.cursor") {
        return true
    }
    switch meta.bundleIDLower {
    case "com.apple.windowmanager",
         "com.apple.screencapturekit",
         "com.apple.screencaptureui",
         "com.apple.screensharing",
         "com.apple.screensharingagent",
         "com.apple.replayd":
        return true
    default:
        break
    }
    switch meta.execLower {
    case "windowserver", "wallpaperagent", "wallpapervideoextension", "windowmanager", "screencapturekit", "screencaptureui", "screensharingagent", "replayd", "cua-driver":
        return true
    default:
        break
    }
    switch meta.ownerLower {
    case "window server", "windowserver", "wallpaper", "screencapturekit", "screencaptureui", "screensharingagent", "screen sharing", "replayd", "cua-driver":
        return true
    default:
        break
    }
    _ = layer
    return false
}

private func isMacWindowSharingIndicatorAX(pid: Int, targetWID: CGWindowID) -> Bool {
    guard AXIsProcessTrusted(), pid > 0, pid <= Int(Int32.max), targetWID > 0 else {
        return false
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.10)
    var rawWindows: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &rawWindows) == .success,
          let axWindows = rawWindows as? [AXUIElement] else {
        return false
    }
    for axWin in axWindows {
        AXUIElementSetMessagingTimeout(axWin, 0.08)
        var wid: CGWindowID = 0
        guard lingerCGQueryAXGetWindow(axWin, &wid) == .success, wid == targetWID else {
            continue
        }
        var rawMain: CFTypeRef?
        if AXUIElementCopyAttributeValue(axWin, kAXMainAttribute as CFString, &rawMain) == .success,
           let isMain = rawMain as? Bool, isMain {
            return false
        }
        var rawChildren: CFTypeRef?
        if AXUIElementCopyAttributeValue(axWin, kAXChildrenAttribute as CFString, &rawChildren) == .success,
           let children = rawChildren as? [AXUIElement] {
            for child in children.prefix(8) {
                AXUIElementSetMessagingTimeout(child, 0.05)
                let ident = axStringAttr(child, kAXIdentifierAttribute as CFString)
                let desc = axStringAttr(child, kAXDescriptionAttribute as CFString)
                let title = axStringAttr(child, kAXTitleAttribute as CFString)
                if ident == "WindowSharingSessionButton" ||
                    desc == "WindowSharingSessionButton" ||
                    title == "WindowSharingSessionButton" {
                    return true
                }
            }
        }
        let subrole = axStringAttr(axWin, kAXSubroleAttribute as CFString)
        let title = axStringAttr(axWin, kAXTitleAttribute as CFString)
        if (subrole == "AXDialog" || subrole == "AXSystemDialog" || subrole == "AXUnknown") &&
            (title == "Window" || title.isEmpty) {
            return true
        }
        return false
    }
    return false
}

private func isMacSamePIDAuxiliaryLayer0(pid: Int, wid: Int64, width: Double, height: Double) -> Bool {
    // macOS 14+ window sharing injects a tiny layer-0 sharing indicator pill
    // (typically ~31x20 to ~66x20 pt, containing WindowSharingSessionButton)
    // directly into the captured app's own PID above the captured window.
    if width <= 240.0 && height <= 56.0 {
        return true
    }
    if width <= 360.0 && height <= 96.0 && wid > 0 && wid <= Int64(UInt32.max) {
        return isMacWindowSharingIndicatorAX(pid: pid, targetWID: CGWindowID(wid))
    }
    return false
}

private func axHitTestMatchesTarget(point: CGPoint, targetPID: Int, targetWID: CGWindowID) -> Bool {
    guard AXIsProcessTrusted(), targetPID > 0, targetPID <= Int(Int32.max) else {
        return false
    }
    let systemWide = AXUIElementCreateSystemWide()
    AXUIElementSetMessagingTimeout(systemWide, 0.15)
    var hitElement: AXUIElement?
    guard AXUIElementCopyElementAtPosition(systemWide, Float(point.x), Float(point.y), &hitElement) == .success,
          let element = hitElement else {
        return false
    }
    var hitPID: pid_t = 0
    guard AXUIElementGetPid(element, &hitPID) == .success, Int(hitPID) == targetPID else {
        return false
    }
    if targetWID == 0 {
        return true
    }
    var cur = element
    AXUIElementSetMessagingTimeout(cur, 0.10)
    for _ in 0..<32 {
        let role = axStringAttr(cur, kAXRoleAttribute as CFString)
        if role == "AXWindow" {
            var hitWID: CGWindowID = 0
            if lingerCGQueryAXGetWindow(cur, &hitWID) == .success {
                return hitWID == targetWID
            }
            return true
        }
        if role == "AXApplication" {
            break
        }
        var rawParent: CFTypeRef?
        guard AXUIElementCopyAttributeValue(cur, kAXParentAttribute as CFString, &rawParent) == .success,
              let parentRef = rawParent,
              CFGetTypeID(parentRef) == AXUIElementGetTypeID() else {
            break
        }
        cur = unsafeBitCast(parentRef, to: AXUIElement.self)
        AXUIElementSetMessagingTimeout(cur, 0.10)
    }
    return true
}

private func probeMacFocusedElement(pid: Int, targetWID: CGWindowID) -> (secure: Bool, editable: Bool, focusID: String) {
    let carbonSecure = lingerIsSecureEventInputEnabled() != 0
    guard AXIsProcessTrusted(), pid > 0, pid <= Int(Int32.max) else {
        return (carbonSecure, false, "")
    }
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.15)
    var rawFocused: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXFocusedUIElementAttribute as CFString, &rawFocused) == .success,
          let rawRef = rawFocused,
          CFGetTypeID(rawRef) == AXUIElementGetTypeID() else {
        return (carbonSecure, false, "")
    }
    let focused = unsafeBitCast(rawRef, to: AXUIElement.self)
    AXUIElementSetMessagingTimeout(focused, 0.15)
    let role = axStringAttr(focused, kAXRoleAttribute as CFString)
    let subrole = axStringAttr(focused, kAXSubroleAttribute as CFString)
    var isSecure = carbonSecure ||
        role == "AXSecureTextField" ||
        subrole == "AXSecureTextField" ||
        subrole == "AXPasswordField"

    var ancestor = focused
    var windowMatches = targetWID == 0
    for _ in 0..<32 {
        var rawParent: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(ancestor, kAXParentAttribute as CFString, &rawParent)
        if err != .success {
            break
        }
        guard let parentRef = rawParent, CFGetTypeID(parentRef) == AXUIElementGetTypeID() else {
            break
        }
        let parent = unsafeBitCast(parentRef, to: AXUIElement.self)
        AXUIElementSetMessagingTimeout(parent, 0.10)
        let pRole = axStringAttr(parent, kAXRoleAttribute as CFString)
        let pSubrole = axStringAttr(parent, kAXSubroleAttribute as CFString)
        if pRole == "AXSecureTextField" || pSubrole == "AXSecureTextField" || pSubrole == "AXPasswordField" {
            isSecure = true
        }
        if pRole == "AXWindow" {
            if targetWID > 0 {
                var wid: CGWindowID = 0
                if lingerCGQueryAXGetWindow(parent, &wid) == .success {
                    windowMatches = (wid == targetWID)
                }
            }
            break
        }
        if pRole == "AXApplication" {
            break
        }
        ancestor = parent
    }

    if isSecure {
        return (true, false, "")
    }
    if !windowMatches {
        return (false, false, "")
    }
    let editableRoles: Set<String> = ["AXTextField", "AXTextArea", "AXSearchField", "AXComboBox"]
    var editable = editableRoles.contains(role)
    if editable {
        var settable = DarwinBoolean(false)
        if AXUIElementIsAttributeSettable(focused, kAXValueAttribute as CFString, &settable) == .success && !settable.boolValue {
            var rawEditable: CFTypeRef?
            if AXUIElementCopyAttributeValue(focused, "AXEditable" as CFString, &rawEditable) == .success,
               let flag = rawEditable as? Bool, !flag {
                editable = false
            }
        }
    }
    if !editable {
        return (false, false, "")
    }
    var geom = "0:0:0:0"
    if let f = axElementFrame(focused) {
        geom = "\(Int(f.origin.x.rounded())):\(Int(f.origin.y.rounded())):\(Int(f.size.width.rounded())):\(Int(f.size.height.rounded()))"
    }
    let focusID = "\(pid):\(targetWID):\(role):\(subrole):\(geom)"
    return (false, true, focusID)
}

private struct MacWindowProbeState {
    var axTrusted: Bool
    var postEventAccess: Bool
    var found: Bool
    var onScreen: Bool
    var layer: Int
    var alpha: Double
    var x: Double
    var y: Double
    var width: Double
    var height: Double
    var frontmostPID: Int
    var topmostLayer0WID: Int64
    var topmostLayer0PID: Int
    var topmostLayer0Owner: String
    var frontAllowed: Bool
    var systemPromptActive: Bool
    var secureInput: Bool
    var focusEditable: Bool
    var focusID: String
    var pointOccluded: Bool
    var pointSystemPrompt: Bool

    func toDict() -> [String: Any] {
        return [
            "ax_trusted": axTrusted,
            "post_event_access": postEventAccess,
            "found": found,
            "on_screen": onScreen,
            "layer": layer,
            "alpha": alpha,
            "x": x,
            "y": y,
            "width": width,
            "height": height,
            "frontmost_pid": frontmostPID,
            "topmost_layer0_wid": topmostLayer0WID,
            "topmost_layer0_pid": topmostLayer0PID,
            "topmost_layer0_owner": topmostLayer0Owner,
            "front_allowed": frontAllowed,
            "system_prompt_active": systemPromptActive,
            "secure_input": secureInput,
            "focus_editable": focusEditable,
            "focus_id": focusID,
            "point_occluded": pointOccluded,
            "point_system_prompt": pointSystemPrompt,
        ]
    }
}

private func probeMacWindowForInput(pid: Int, windowID: Int64, checkPoints: [CGPoint]) -> MacWindowProbeState {
    let axTrusted = AXIsProcessTrusted()
    let postEventAccess = CGPreflightPostEventAccess()
    var state = MacWindowProbeState(
        axTrusted: axTrusted,
        postEventAccess: postEventAccess,
        found: false,
        onScreen: false,
        layer: 0,
        alpha: 0.0,
        x: 0.0,
        y: 0.0,
        width: 0.0,
        height: 0.0,
        frontmostPID: 0,
        topmostLayer0WID: 0,
        topmostLayer0PID: 0,
        topmostLayer0Owner: "",
        frontAllowed: false,
        systemPromptActive: false,
        secureInput: lingerIsSecureEventInputEnabled() != 0,
        focusEditable: false,
        focusID: "",
        pointOccluded: false,
        pointSystemPrompt: false
    )
    guard pid > 0, windowID > 0, windowID <= Int64(UInt32.max) else {
        return state
    }
    let targetWID = CGWindowID(windowID)
    let singleList = CGWindowListCopyWindowInfo([.optionIncludingWindow], targetWID) as? [[String: Any]] ?? []
    guard let w = singleList.first,
          let ownerPID = (w[kCGWindowOwnerPID as String] as? NSNumber)?.intValue,
          ownerPID == pid else {
        return state
    }
    let bounds = w[kCGWindowBounds as String] as? [String: Any]
    state.found = true
    state.onScreen = (w[kCGWindowIsOnscreen as String] as? Bool) == true
    state.layer = (w[kCGWindowLayer as String] as? NSNumber)?.intValue ?? 0
    state.alpha = sanitizeFiniteDouble((w[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0, fallback: 1.0)
    state.x = sanitizeFiniteDouble((bounds?["X"] as? NSNumber)?.doubleValue ?? 0.0)
    state.y = sanitizeFiniteDouble((bounds?["Y"] as? NSNumber)?.doubleValue ?? 0.0)
    state.width = sanitizeFiniteDouble((bounds?["Width"] as? NSNumber)?.doubleValue ?? 0.0)
    state.height = sanitizeFiniteDouble((bounds?["Height"] as? NSNumber)?.doubleValue ?? 0.0)

    let targetRect = CGRect(x: state.x, y: state.y, width: state.width, height: state.height)
    var metaCache: [Int: MacProcessMeta] = [:]
    let frontApp = queryLiveFrontmostApplication(targetPID: pid, cache: &metaCache)
    let frontPID = Int(frontApp?.processIdentifier ?? 0)
    state.frontmostPID = frontPID
    if frontPID > 0 {
        let frontMeta = resolveMacProcessMeta(pid: frontPID, ownerName: frontApp?.localizedName ?? "", cache: &metaCache)
        if isMacSystemPromptProcess(meta: frontMeta) {
            state.systemPromptActive = true
        }
    }

    let onScreenList = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] ?? []
    var seenTarget = false
    var pointHitMatchesTarget: [Int: Bool] = [:]
    for item in onScreenList {
        guard let widNum = item[kCGWindowNumber as String] as? NSNumber else {
            continue
        }
        let itemWID = widNum.int64Value
        let itemPID = (item[kCGWindowOwnerPID as String] as? NSNumber)?.intValue ?? 0
        let itemLayer = (item[kCGWindowLayer as String] as? NSNumber)?.intValue ?? 0
        let itemAlpha = sanitizeFiniteDouble((item[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0, fallback: 1.0)
        let itemBounds = item[kCGWindowBounds as String] as? [String: Any]
        let ix = sanitizeFiniteDouble((itemBounds?["X"] as? NSNumber)?.doubleValue ?? 0.0)
        let iy = sanitizeFiniteDouble((itemBounds?["Y"] as? NSNumber)?.doubleValue ?? 0.0)
        let iw = sanitizeFiniteDouble((itemBounds?["Width"] as? NSNumber)?.doubleValue ?? 0.0)
        let ih = sanitizeFiniteDouble((itemBounds?["Height"] as? NSNumber)?.doubleValue ?? 0.0)
        let itemOwner = (item[kCGWindowOwnerName as String] as? String) ?? ""

        if itemAlpha <= 0.01 || iw < 1.0 || ih < 1.0 {
            continue
        }
        let itemMeta = resolveMacProcessMeta(pid: itemPID, ownerName: itemOwner, cache: &metaCache)
        if isMacLingerWindowShareProcess(meta: itemMeta, pid: itemPID) {
            continue
        }
        if itemWID == windowID && itemPID == pid {
            if state.topmostLayer0WID == 0 && itemLayer == 0 {
                state.topmostLayer0WID = itemWID
                state.topmostLayer0PID = itemPID
                state.topmostLayer0Owner = itemOwner
            }
            seenTarget = true
            break
        }

        // Window is strictly above our target window in Z-order.
        let itemRect = CGRect(x: ix, y: iy, width: iw, height: ih)
        let itemIsPrompt = isMacSystemPromptProcess(meta: itemMeta) && iw > 40.0 && ih > 40.0
        if itemIsPrompt && (itemRect.intersects(targetRect) || itemPID == frontPID) {
            state.systemPromptActive = true
        }
        if itemLayer == 0 && state.topmostLayer0WID == 0 && !isMacNonBlockingShellLayer0(meta: itemMeta) {
            let blocksTarget: Bool
            if itemPID == pid {
                blocksTarget = !isMacSamePIDAuxiliaryLayer0(pid: pid, wid: itemWID, width: iw, height: ih)
            } else {
                // When the target app is already the frontmost application, an unrelated
                // non-intersecting layer-0 window (such as on another display with separate Spaces)
                // cannot steal keyboard focus or occlude pointer input on targetRect.
                blocksTarget = (frontPID != pid) || itemRect.intersects(targetRect)
            }
            if blocksTarget {
                state.topmostLayer0WID = itemWID
                state.topmostLayer0PID = itemPID
                state.topmostLayer0Owner = itemOwner
            }
        }
        if !checkPoints.isEmpty && itemPID != pid && (itemIsPrompt || !isMacIgnoredOverlayForPoint(meta: itemMeta, layer: itemLayer)) {
            for (idx, pt) in checkPoints.enumerated() {
                if itemRect.contains(pt) {
                    if itemIsPrompt {
                        state.pointOccluded = true
                        state.pointSystemPrompt = true
                    } else if itemLayer > 0 {
                        let passesThrough: Bool
                        if let cached = pointHitMatchesTarget[idx] {
                            passesThrough = cached
                        } else {
                            let matched = axHitTestMatchesTarget(point: pt, targetPID: pid, targetWID: targetWID)
                            pointHitMatchesTarget[idx] = matched
                            passesThrough = matched
                        }
                        if !passesThrough {
                            state.pointOccluded = true
                        }
                    } else {
                        state.pointOccluded = true
                    }
                }
            }
        }
    }

    if state.found && state.onScreen && state.width >= 1.0 && state.height >= 1.0 && !state.systemPromptActive && seenTarget && state.frontmostPID == pid {
        if state.layer == 0 {
            state.frontAllowed = (state.topmostLayer0WID == windowID)
        } else {
            state.frontAllowed = true
        }
    }

    if state.frontAllowed {
        let focus = probeMacFocusedElement(pid: pid, targetWID: targetWID)
        state.secureInput = state.secureInput || focus.secure
        state.focusEditable = focus.editable
        state.focusID = focus.focusID
    }
    return state
}

private func raiseMacWindowByID(pid: Int, windowID: Int64) {
    guard AXIsProcessTrusted(), pid > 0, pid <= Int(Int32.max), windowID > 0, windowID <= Int64(UInt32.max) else {
        return
    }
    if let running = NSRunningApplication(processIdentifier: pid_t(pid)), running.isHidden {
        _ = running.unhide()
    }
    let wantWID = CGWindowID(windowID)
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.25)
    _ = AXUIElementSetAttributeValue(app, kAXFrontmostAttribute as CFString, kCFBooleanTrue)
    var rawWindows: CFTypeRef?
    guard AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &rawWindows) == .success,
          let axWindows = rawWindows as? [AXUIElement] else {
        return
    }
    for axWin in axWindows {
        AXUIElementSetMessagingTimeout(axWin, 0.20)
        var wid: CGWindowID = 0
        guard lingerCGQueryAXGetWindow(axWin, &wid) == .success, wid == wantWID else {
            continue
        }
        var rawMin: CFTypeRef?
        if AXUIElementCopyAttributeValue(axWin, kAXMinimizedAttribute as CFString, &rawMin) == .success,
           let isMin = rawMin as? Bool, isMin {
            _ = AXUIElementSetAttributeValue(axWin, kAXMinimizedAttribute as CFString, kCFBooleanFalse)
        }
        _ = AXUIElementSetAttributeValue(axWin, kAXMainAttribute as CFString, kCFBooleanTrue)
        _ = AXUIElementSetAttributeValue(app, kAXFocusedWindowAttribute as CFString, axWin)
        _ = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
        break
    }
}

private func bringMacWindowToFront(pid: Int, windowID: Int64) -> [String: Any] {
    guard AXIsProcessTrusted() && CGPreflightPostEventAccess() else {
        return ["ok": false, "code": "ACCESSIBILITY_PERMISSION_REQUIRED"]
    }
    let initial = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
    if !initial.found {
        return ["ok": false, "code": "WINDOW_CLOSED"]
    }
    if initial.systemPromptActive {
        var out = initial.toDict()
        out["ok"] = false
        out["code"] = "SYSTEM_PROMPT_BLOCKED"
        return out
    }
    _ = activateProcessPID(pid)
    raiseMacWindowByID(pid: pid, windowID: windowID)
    var latest = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
    if !latest.frontAllowed {
        for attempt in 0..<8 {
            usleep(25_000)
            if attempt == 2 || attempt == 5 {
                _ = activateProcessPID(pid)
                raiseMacWindowByID(pid: pid, windowID: windowID)
            }
            latest = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
            if !latest.found {
                return ["ok": false, "code": "WINDOW_CLOSED"]
            }
            if latest.systemPromptActive || latest.frontAllowed {
                break
            }
        }
    }
    var out = latest.toDict()
    out["ok"] = true
    return out
}

private func clampUnit(_ value: Double) -> Double {
    if !value.isFinite {
        return 0.0
    }
    return min(1.0, max(0.0, value))
}

private func postMacKeyPress(source: CGEventSource, keyCode: CGKeyCode) -> Bool {
    guard let down = CGEvent(keyboardEventSource: source, virtualKey: keyCode, keyDown: true),
          let up = CGEvent(keyboardEventSource: source, virtualKey: keyCode, keyDown: false) else {
        return false
    }
    down.flags = []
    up.flags = []
    down.post(tap: .cghidEventTap)
    usleep(8_000)
    up.post(tap: .cghidEventTap)
    return true
}

private func injectMacWindowInput(
    pid: Int,
    windowID: Int64,
    action: String,
    hasExpectedBounds: Bool,
    expectedX: Double,
    expectedY: Double,
    expectedW: Double,
    expectedH: Double,
    nx: Double,
    ny: Double,
    toNX: Double,
    toNY: Double,
    text: String
) -> [String: Any] {
    guard AXIsProcessTrusted() && CGPreflightPostEventAccess() else {
        return ["ok": false, "code": "ACCESSIBILITY_PERMISSION_REQUIRED"]
    }
    let pre = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
    if !pre.found {
        return ["ok": false, "code": "WINDOW_CLOSED"]
    }
    if pre.systemPromptActive {
        return ["ok": false, "code": "SYSTEM_PROMPT_BLOCKED"]
    }
    if !pre.onScreen || pre.width < 1.0 || pre.height < 1.0 || !pre.frontAllowed {
        return ["ok": false, "code": "WINDOW_NOT_FRONT"]
    }

    let isPointer = (action == "tap" || action == "drag" || action == "scroll")
    let isKey = (action == "text" || action == "enter" || action == "backspace" || action == "escape")
    if !isPointer && !isKey {
        return ["ok": false, "code": "FRAME_STALE"]
    }

    var startPt = CGPoint.zero
    var endPt = CGPoint.zero
    if isPointer {
        if hasExpectedBounds {
            if abs(pre.x - expectedX) > 2.0 || abs(pre.y - expectedY) > 2.0 ||
                abs(pre.width - expectedW) > 2.0 || abs(pre.height - expectedH) > 2.0 {
                return ["ok": false, "code": "FRAME_STALE"]
            }
        }
        let maxW = max(0.0, pre.width - 1.0)
        let maxH = max(0.0, pre.height - 1.0)
        startPt = CGPoint(x: pre.x + clampUnit(nx) * maxW, y: pre.y + clampUnit(ny) * maxH)
        var points = [startPt]
        if action == "drag" {
            endPt = CGPoint(x: pre.x + clampUnit(toNX) * maxW, y: pre.y + clampUnit(toNY) * maxH)
            points.append(endPt)
        }
        let hitProbe = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: points)
        if !hitProbe.found {
            return ["ok": false, "code": "WINDOW_CLOSED"]
        }
        if hitProbe.systemPromptActive || hitProbe.pointSystemPrompt {
            return ["ok": false, "code": "SYSTEM_PROMPT_BLOCKED"]
        }
        if !hitProbe.frontAllowed || hitProbe.pointOccluded {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
    } else if isKey {
        if pre.secureInput {
            return ["ok": false, "code": "SECURE_INPUT_BLOCKED"]
        }
    }

    // Isolate synthetic events from physical keyboard modifier state.
    guard let src = CGEventSource(stateID: .privateState) else {
        return ["ok": false, "code": "WINDOW_NOT_FRONT"]
    }

    switch action {
    case "tap":
        if let move = CGEvent(mouseEventSource: src, mouseType: .mouseMoved, mouseCursorPosition: startPt, mouseButton: .left) {
            move.flags = []
            move.post(tap: .cghidEventTap)
        }
        guard let down = CGEvent(mouseEventSource: src, mouseType: .leftMouseDown, mouseCursorPosition: startPt, mouseButton: .left),
              let up = CGEvent(mouseEventSource: src, mouseType: .leftMouseUp, mouseCursorPosition: startPt, mouseButton: .left) else {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
        down.flags = []
        up.flags = []
        down.setIntegerValueField(.mouseEventClickState, value: 1)
        up.setIntegerValueField(.mouseEventClickState, value: 1)
        down.post(tap: .cghidEventTap)
        usleep(12_000)
        up.post(tap: .cghidEventTap)
        return ["ok": true]

    case "drag":
        if let move = CGEvent(mouseEventSource: src, mouseType: .mouseMoved, mouseCursorPosition: startPt, mouseButton: .left) {
            move.flags = []
            move.post(tap: .cghidEventTap)
        }
        guard let down = CGEvent(mouseEventSource: src, mouseType: .leftMouseDown, mouseCursorPosition: startPt, mouseButton: .left) else {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
        down.flags = []
        down.setIntegerValueField(.mouseEventClickState, value: 1)
        var mouseDownSent = false
        var lastPt = startPt
        defer {
            if mouseDownSent {
                if let up = CGEvent(mouseEventSource: src, mouseType: .leftMouseUp, mouseCursorPosition: lastPt, mouseButton: .left) {
                    up.flags = []
                    up.setIntegerValueField(.mouseEventClickState, value: 1)
                    up.post(tap: .cghidEventTap)
                }
            }
        }
        down.post(tap: .cghidEventTap)
        mouseDownSent = true
        let steps = 12
        let dragDeadline = DispatchTime.now().uptimeNanoseconds &+ 280_000_000
        for i in 1...steps {
            if DispatchTime.now().uptimeNanoseconds >= dragDeadline {
                break
            }
            let t = Double(i) / Double(steps)
            let pt = CGPoint(x: startPt.x + (endPt.x - startPt.x) * t, y: startPt.y + (endPt.y - startPt.y) * t)
            if let drag = CGEvent(mouseEventSource: src, mouseType: .leftMouseDragged, mouseCursorPosition: pt, mouseButton: .left) {
                drag.flags = []
                drag.post(tap: .cghidEventTap)
                lastPt = pt
            }
            usleep(16_000)
        }
        if let up = CGEvent(mouseEventSource: src, mouseType: .leftMouseUp, mouseCursorPosition: lastPt, mouseButton: .left) {
            up.flags = []
            up.setIntegerValueField(.mouseEventClickState, value: 1)
            up.post(tap: .cghidEventTap)
            mouseDownSent = false
        }
        return ["ok": true]

    case "scroll":
        if let move = CGEvent(mouseEventSource: src, mouseType: .mouseMoved, mouseCursorPosition: startPt, mouseButton: .left) {
            move.flags = []
            move.post(tap: .cghidEventTap)
            usleep(6_000)
        }
        let wheel1 = Int32((-((ny - toNY) * pre.height)).rounded())
        let wheel2 = Int32((-((nx - toNX) * pre.width)).rounded())
        if wheel1 != 0 || wheel2 != 0 {
            if let scroll = CGEvent(scrollWheelEvent2Source: src, units: .pixel, wheelCount: 2, wheel1: wheel1, wheel2: wheel2, wheel3: 0) {
                scroll.flags = []
                scroll.post(tap: .cghidEventTap)
            }
        }
        return ["ok": true]

    case "text":
        let utf16: [UniChar] = Array(text.utf16)
        var idx = 0
        while idx < utf16.count {
            let ch = utf16[idx]
            if ch == 10 || ch == 13 {
                _ = postMacKeyPress(source: src, keyCode: 36)
                idx += 1
                continue
            }
            var end = idx
            while end < utf16.count && (end - idx) < 20 && utf16[end] != 10 && utf16[end] != 13 {
                end += 1
            }
            // Do not split a UTF-16 surrogate pair across chunk boundaries.
            if end < utf16.count && end > idx && utf16[end - 1] >= 0xD800 && utf16[end - 1] <= 0xDBFF {
                end -= 1
                if end == idx {
                    end = min(utf16.count, idx + 2)
                }
            }
            let chunk: [UniChar] = Array(utf16[idx..<end])
            if let down = CGEvent(keyboardEventSource: src, virtualKey: 0, keyDown: true),
               let up = CGEvent(keyboardEventSource: src, virtualKey: 0, keyDown: false) {
                down.flags = []
                up.flags = []
                chunk.withUnsafeBufferPointer { buf in
                    if let base = buf.baseAddress {
                        down.keyboardSetUnicodeString(stringLength: buf.count, unicodeString: base)
                        up.keyboardSetUnicodeString(stringLength: buf.count, unicodeString: base)
                    }
                }
                down.post(tap: .cghidEventTap)
                usleep(6_000)
                up.post(tap: .cghidEventTap)
            }
            idx = end
        }
        let post = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
        return [
            "ok": true,
            "front_allowed": post.frontAllowed,
            "secure_input": post.secureInput,
            "system_prompt_active": post.systemPromptActive,
            "focus_editable": post.focusEditable,
            "focus_id": post.focusID,
        ]

    case "enter":
        guard postMacKeyPress(source: src, keyCode: 36) else {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
        let post = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
        return [
            "ok": true,
            "front_allowed": post.frontAllowed,
            "secure_input": post.secureInput,
            "system_prompt_active": post.systemPromptActive,
            "focus_editable": post.focusEditable,
            "focus_id": post.focusID,
        ]

    case "backspace":
        guard postMacKeyPress(source: src, keyCode: 51) else {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
        let post = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
        return [
            "ok": true,
            "front_allowed": post.frontAllowed,
            "secure_input": post.secureInput,
            "system_prompt_active": post.systemPromptActive,
            "focus_editable": post.focusEditable,
            "focus_id": post.focusID,
        ]

    case "escape":
        guard postMacKeyPress(source: src, keyCode: 53) else {
            return ["ok": false, "code": "WINDOW_NOT_FRONT"]
        }
        return ["ok": true]

    default:
        return ["ok": false, "code": "FRAME_STALE"]
    }
}

private func runMacCGQueryDaemon() {
    emitMacCGQueryJSON(["ready": macCGQueryReadyProtocol])
    while let line = readLine(strippingNewline: true) {
        autoreleasepool {
            guard let data = line.data(using: .utf8),
                  let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                  let reqID = object["id"] as? NSNumber else {
                return
            }
            let op = (object["op"] as? String) ?? ""
            switch op {
            case "window_display_info":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": queryWindowDisplayInfo(pid: pid, windowID: wid),
                ])
            case "modal_panels":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let layers = (object["layers"] as? [NSNumber])?.map(\.intValue) ?? [8, 3]
                let allowAX = (object["allow_ax_fallback"] as? Bool) == true
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": queryModalPanels(pid: pid, layers: layers, allowAXFallback: allowAX),
                ])
            case "all_floating_panels":
                let layer = (object["layer"] as? NSNumber)?.intValue ?? 3
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": queryAllFloatingPanels(layer: layer),
                ])
            case "app_path_by_name":
                let name = (object["name"] as? String) ?? ""
                let customDirs = object["dirs"] as? [String]
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": queryAppPathByName(name, customDirs: customDirs),
                ])
            case "activate_pid":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": activateProcessPID(pid),
                ])
            case "ax_trusted":
                let probePID = (object["pid"] as? NSNumber)?.intValue ?? 0
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": isAXTrustedForWindows(probePID: probePID),
                ])
            case "enable_electron_ax":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": enableElectronAccessibility(pid: pid),
                ])
            case "background_ax_type":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                let text = (object["text"] as? String) ?? ""
                let replaceAll = (object["replace_all"] as? Bool) == true
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": backgroundAXTypeText(pid: pid, windowID: wid, text: text, replaceAll: replaceAll),
                ])
            case "background_ax_press":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                let role = (object["role"] as? String) ?? ""
                let identifier = (object["identifier"] as? String) ?? ""
                let label = (object["label"] as? String) ?? ""
                let hasPoint = (object["has_point"] as? Bool) == true
                let screenX = sanitizeFiniteDouble((object["screen_x"] as? NSNumber)?.doubleValue ?? 0.0)
                let screenY = sanitizeFiniteDouble((object["screen_y"] as? NSNumber)?.doubleValue ?? 0.0)
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": backgroundAXPress(
                        pid: pid,
                        windowID: wid,
                        role: role,
                        identifier: identifier,
                        label: label,
                        hasPoint: hasPoint,
                        screenX: screenX,
                        screenY: screenY
                    ),
                ])
            case "pasteboard_change_count":
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": pasteboardChangeCount(),
                ])
            case "pasteboard_save_set":
                let text = (object["text"] as? String) ?? ""
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": pasteboardSaveAndSet(text),
                ])
            case "pasteboard_restore":
                let expectedCount = (object["expected_count"] as? NSNumber)?.intValue ?? -1
                let archive = (object["archive"] as? String) ?? ""
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": pasteboardRestore(expectedCount: expectedCount, archiveBase64: archive),
                ])
            case "hid_idle_seconds":
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": queryMacHIDIdleSeconds(),
                ])
            case "window_input_probe":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                var pts: [CGPoint] = []
                if (object["has_point"] as? Bool) == true {
                    let px = sanitizeFiniteDouble((object["point_x"] as? NSNumber)?.doubleValue ?? 0.0)
                    let py = sanitizeFiniteDouble((object["point_y"] as? NSNumber)?.doubleValue ?? 0.0)
                    pts.append(CGPoint(x: px, y: py))
                }
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": probeMacWindowForInput(pid: pid, windowID: wid, checkPoints: pts).toDict(),
                ])
            case "window_bring_to_front":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": bringMacWindowToFront(pid: pid, windowID: wid),
                ])
            case "window_inject_input":
                let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
                let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
                let action = (object["action"] as? String) ?? ""
                let hasExpected = (object["has_expected_bounds"] as? Bool) == true
                let ex = sanitizeFiniteDouble((object["expected_x"] as? NSNumber)?.doubleValue ?? 0.0)
                let ey = sanitizeFiniteDouble((object["expected_y"] as? NSNumber)?.doubleValue ?? 0.0)
                let ew = sanitizeFiniteDouble((object["expected_w"] as? NSNumber)?.doubleValue ?? 0.0)
                let eh = sanitizeFiniteDouble((object["expected_h"] as? NSNumber)?.doubleValue ?? 0.0)
                let nx = sanitizeFiniteDouble((object["nx"] as? NSNumber)?.doubleValue ?? 0.0)
                let ny = sanitizeFiniteDouble((object["ny"] as? NSNumber)?.doubleValue ?? 0.0)
                let toNX = sanitizeFiniteDouble((object["to_nx"] as? NSNumber)?.doubleValue ?? 0.0)
                let toNY = sanitizeFiniteDouble((object["to_ny"] as? NSNumber)?.doubleValue ?? 0.0)
                let text = (object["text"] as? String) ?? ""
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": true,
                    "result": injectMacWindowInput(
                        pid: pid,
                        windowID: wid,
                        action: action,
                        hasExpectedBounds: hasExpected,
                        expectedX: ex,
                        expectedY: ey,
                        expectedW: ew,
                        expectedH: eh,
                        nx: nx,
                        ny: ny,
                        toNX: toNX,
                        toNY: toNY,
                        text: text
                    ),
                ])
            default:
                emitMacCGQueryJSON([
                    "id": reqID,
                    "ok": false,
                    "error": "unsupported_op",
                ])
            }
        }
    }
}
// END LINGER_MAC_CG_QUERY

if CommandLine.arguments.dropFirst().contains("--query-daemon") || CommandLine.arguments.count == 1 {
    signal(SIGPIPE, SIG_IGN)
    _ = CGMainDisplayID()
    runMacCGQueryDaemon()
}
