//go:build darwin && cgo

package daemon

/*
#cgo LDFLAGS: -framework CoreGraphics -framework CoreFoundation -framework ApplicationServices

#include <CoreGraphics/CoreGraphics.h>
#include <CoreFoundation/CoreFoundation.h>
#include <string.h>

static int linger_macos_is_screen_locked(void) {
    CFDictionaryRef dict = CGSessionCopyCurrentDictionary();
    if (!dict) {
        return 0;
    }
    int locked = 0;
    CFBooleanRef val = (CFBooleanRef)CFDictionaryGetValue(dict, CFSTR("CGSSessionScreenIsLocked"));
    if (val && CFGetTypeID(val) == CFBooleanGetTypeID() && CFBooleanGetValue(val)) {
        locked = 1;
    }
    CFRelease(dict);
    return locked;
}

static int linger_macos_has_protected_prompt(void) {
    CFArrayRef list = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly, kCGNullWindowID);
    if (!list) {
        return 0;
    }
    CFIndex count = CFArrayGetCount(list);
    int found = 0;
    const char *protectedOwners[] = {
        "SecurityAgent",
        "CoreAuthUI",
        "LocalAuthenticationRemoteService",
        "UserNotificationCenter",
        "AuthHost",
    };
    size_t nOwners = sizeof(protectedOwners) / sizeof(protectedOwners[0]);

    for (CFIndex i = 0; i < count && !found; i++) {
        CFDictionaryRef win = (CFDictionaryRef)CFArrayGetValueAtIndex(list, i);
        if (!win) continue;
        CFStringRef owner = (CFStringRef)CFDictionaryGetValue(win, kCGWindowOwnerName);
        if (!owner || CFGetTypeID(owner) != CFStringGetTypeID()) continue;
        char buf[128];
        if (!CFStringGetCString(owner, buf, sizeof(buf), kCFStringEncodingUTF8)) continue;
        for (size_t j = 0; j < nOwners; j++) {
            if (strcmp(buf, protectedOwners[j]) == 0) {
                found = 1;
                break;
            }
        }
    }
    CFRelease(list);
    return found;
}

static double linger_macos_hid_idle_seconds(void) {
    return (double)CGEventSourceSecondsSinceLastEventType(
        kCGEventSourceStateHIDSystemState,
        kCGAnyInputEventType);
}
*/
import "C"

import (
	"net"
	"time"
)

// LiveMacOSHostProbe queries macOS WindowServer / CoreGraphics state and checks
// local Screen Sharing reachability on 127.0.0.1:5900.
type LiveMacOSHostProbe struct{}

// IsScreenSharingReachable performs a bounded loopback-only TCP probe to addr.
func (LiveMacOSHostProbe) IsScreenSharingReachable(addr string) bool {
	if ValidateLoopbackRFBAddr(addr) != nil {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// IsScreenLocked reports whether the current macOS Aqua session is locked.
func (LiveMacOSHostProbe) IsScreenLocked() bool {
	return C.linger_macos_is_screen_locked() != 0
}

// HasProtectedSystemPrompt reports whether SecurityAgent or an equivalent
// protected macOS authorization window is currently visible on screen.
func (LiveMacOSHostProbe) HasProtectedSystemPrompt() bool {
	return C.linger_macos_has_protected_prompt() != 0
}

// LocalHIDIdleSeconds returns seconds since the last physical keyboard/mouse event.
func (LiveMacOSHostProbe) LocalHIDIdleSeconds() float64 {
	return float64(C.linger_macos_hid_idle_seconds())
}
