import AppKit
import ApplicationServices
import Carbon.HIToolbox
import CoreGraphics
import Darwin
import Foundation

// macOS desktop window takeover queries and CGEvent input injection routines.
// Compiled exclusively alongside linger-window-share.swift in packaged
// LingerWindowShare.app (the embedded mac_cg_query_darwin.swift developer
// fallback omits desktop takeover capabilities and fails closed).

@_silgen_name("CGEventSourceSecondsSinceLastEventType")
private func lingerCGEventSourceSecondsSinceLastEventType(_ stateID: Int32, _ eventType: UInt32) -> Double

@_silgen_name("IsSecureEventInputEnabled")
private func lingerIsSecureEventInputEnabled() -> UInt8

let macCGQueryDesktopTakeoverCapability = "desktop_takeover_v1"

func queryMacHIDIdleSeconds() -> Double {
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
    if meta.bundleIDLower.hasPrefix("com.apple.wallpaper") {
        return true
    }
    switch meta.bundleIDLower {
    case "com.apple.dock",
         "com.apple.controlcenter",
         "com.apple.systemuiserver",
         "com.apple.windowmanager",
         "com.apple.screencapturekit":
        return true
    default:
        break
    }
    switch meta.execLower {
    case "windowserver", "dock", "controlcenter", "systemuiserver", "windowmanager", "wallpaperagent", "wallpapervideoextension", "screencapturekit":
        return true
    default:
        break
    }
    switch meta.ownerLower {
    case "window server", "windowserver", "dock", "wallpaper", "control center", "screencapturekit":
        return true
    default:
        return false
    }
}

private func isMacIgnoredOverlayForPoint(meta: MacProcessMeta, layer: Int) -> Bool {
    if meta.bundleIDLower.hasPrefix("com.apple.wallpaper") {
        return true
    }
    switch meta.bundleIDLower {
    case "com.apple.windowmanager", "com.apple.screencapturekit":
        return true
    default:
        break
    }
    switch meta.execLower {
    case "windowserver", "wallpaperagent", "wallpapervideoextension", "windowmanager", "screencapturekit":
        return true
    default:
        break
    }
    switch meta.ownerLower {
    case "window server", "windowserver", "wallpaper", "screencapturekit":
        return true
    default:
        break
    }
    _ = layer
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

struct MacWindowProbeState {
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

func probeMacWindowForInput(pid: Int, windowID: Int64, checkPoints: [CGPoint]) -> MacWindowProbeState {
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
            state.topmostLayer0WID = itemWID
            state.topmostLayer0PID = itemPID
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
    let wantWID = CGWindowID(windowID)
    let app = AXUIElementCreateApplication(pid_t(pid))
    AXUIElementSetMessagingTimeout(app, 0.25)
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
        _ = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
        break
    }
}

func bringMacWindowToFront(pid: Int, windowID: Int64) -> [String: Any] {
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
    raiseMacWindowByID(pid: pid, windowID: windowID)
    _ = activateProcessPID(pid)
    var latest = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
    if !latest.frontAllowed {
        for attempt in 0..<8 {
            usleep(25_000)
            if attempt == 2 {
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

private func macPostKeyResult(pid: Int, windowID: Int64) -> [String: Any] {
    let post = probeMacWindowForInput(pid: pid, windowID: windowID, checkPoints: [])
    return [
        "ok": true,
        "front_allowed": post.frontAllowed,
        "secure_input": post.secureInput,
        "system_prompt_active": post.systemPromptActive,
        "focus_editable": post.focusEditable,
        "focus_id": post.focusID,
    ]
}

private func injectMacTap(source src: CGEventSource, startPt: CGPoint) -> [String: Any] {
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
}

private func injectMacDrag(source src: CGEventSource, startPt: CGPoint, endPt: CGPoint) -> [String: Any] {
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
}

private func injectMacScroll(
    source src: CGEventSource,
    startPt: CGPoint,
    nx: Double,
    ny: Double,
    toNX: Double,
    toNY: Double,
    pre: MacWindowProbeState
) -> [String: Any] {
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
}

private func injectMacText(source src: CGEventSource, pid: Int, windowID: Int64, text: String) -> [String: Any] {
    let utf16: [UniChar] = Array(text.utf16)
    var idx = 0
    while idx < utf16.count {
        let ch = utf16[idx]
        if ch == 10 || ch == 13 {
            _ = postMacKeyPress(source: src, keyCode: 36)
            if ch == 13 && idx + 1 < utf16.count && utf16[idx + 1] == 10 {
                idx += 2
            } else {
                idx += 1
            }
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
    return macPostKeyResult(pid: pid, windowID: windowID)
}

private func injectMacKey(source src: CGEventSource, pid: Int, windowID: Int64, keyCode: CGKeyCode, reportFocus: Bool) -> [String: Any] {
    guard postMacKeyPress(source: src, keyCode: keyCode) else {
        return ["ok": false, "code": "WINDOW_NOT_FRONT"]
    }
    if reportFocus {
        return macPostKeyResult(pid: pid, windowID: windowID)
    }
    return ["ok": true]
}

func injectMacWindowInput(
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
    } else if isKey && pre.secureInput {
        return ["ok": false, "code": "SECURE_INPUT_BLOCKED"]
    }

    // Isolate synthetic events from physical keyboard modifier state.
    guard let src = CGEventSource(stateID: .privateState) else {
        return ["ok": false, "code": "WINDOW_NOT_FRONT"]
    }

    switch action {
    case "tap":
        return injectMacTap(source: src, startPt: startPt)
    case "drag":
        return injectMacDrag(source: src, startPt: startPt, endPt: endPt)
    case "scroll":
        return injectMacScroll(source: src, startPt: startPt, nx: nx, ny: ny, toNX: toNX, toNY: toNY, pre: pre)
    case "text":
        return injectMacText(source: src, pid: pid, windowID: windowID, text: text)
    case "enter":
        return injectMacKey(source: src, pid: pid, windowID: windowID, keyCode: 36, reportFocus: true)
    case "backspace":
        return injectMacKey(source: src, pid: pid, windowID: windowID, keyCode: 51, reportFocus: true)
    case "escape":
        return injectMacKey(source: src, pid: pid, windowID: windowID, keyCode: 53, reportFocus: false)
    default:
        return ["ok": false, "code": "FRAME_STALE"]
    }
}

func handleMacDesktopTakeoverQueryOp(op: String, object: [String: Any]) -> Any? {
    switch op {
    case "hid_idle_seconds":
        return queryMacHIDIdleSeconds()
    case "window_input_probe":
        let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
        let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
        var pts: [CGPoint] = []
        if (object["has_point"] as? Bool) == true {
            let px = sanitizeFiniteDouble((object["point_x"] as? NSNumber)?.doubleValue ?? 0.0)
            let py = sanitizeFiniteDouble((object["point_y"] as? NSNumber)?.doubleValue ?? 0.0)
            pts.append(CGPoint(x: px, y: py))
        }
        return probeMacWindowForInput(pid: pid, windowID: wid, checkPoints: pts).toDict()
    case "window_bring_to_front":
        let pid = (object["pid"] as? NSNumber)?.intValue ?? 0
        let wid = (object["window_id"] as? NSNumber)?.int64Value ?? 0
        return bringMacWindowToFront(pid: pid, windowID: wid)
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
        return injectMacWindowInput(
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
        )
    default:
        return nil
    }
}
