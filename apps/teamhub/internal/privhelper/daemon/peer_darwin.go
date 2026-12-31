//go:build darwin && cgo

package daemon

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation -framework SystemConfiguration -lbsm

#include <sys/socket.h>
#include <sys/un.h>
#include <bsm/libbsm.h>
#include <libproc.h>
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>

#ifndef LOCAL_PEERTOKEN
#define LOCAL_PEERTOKEN 0x005
#endif

// Code signature flags from <Security/CSCommon.h>
#ifndef kSecCodeSignatureRuntime
#define kSecCodeSignatureRuntime 0x00010000
#endif
#ifndef kSecCodeSignatureHard
#define kSecCodeSignatureHard 0x00000100
#endif
#ifndef kSecCodeSignatureKill
#define kSecCodeSignatureKill 0x00000200
#endif

typedef struct {
    int pid;
    unsigned int uid;
    int status;
    uint32_t cs_flags;
    char path[PROC_PIDPATHINFO_MAXSIZE];
    char identifier[256];
    char team_id[64];
} darwin_peer_info_t;

static int linger_verify_darwin_peer(int fd, const char *req_str, darwin_peer_info_t *out) {
    memset(out, 0, sizeof(*out));
    audit_token_t token;
    socklen_t token_len = sizeof(token);
    if (getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, &token, &token_len) != 0 || token_len != sizeof(token)) {
        return -1;
    }
    out->pid = (int)audit_token_to_pid(token);
    out->uid = (unsigned int)audit_token_to_euid(token);
    proc_pidpath(out->pid, out->path, sizeof(out->path));

    CFDataRef tokenData = CFDataCreate(kCFAllocatorDefault, (const UInt8 *)&token, sizeof(token));
    if (!tokenData) {
        return -2;
    }
    CFMutableDictionaryRef attrs = CFDictionaryCreateMutable(
        kCFAllocatorDefault, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CFDictionarySetValue(attrs, kSecGuestAttributeAudit, tokenData);

    SecCodeRef guest = NULL;
    OSStatus st = SecCodeCopyGuestWithAttributes(NULL, attrs, kSecCSDefaultFlags, &guest);
    CFRelease(attrs);
    CFRelease(tokenData);
    if (st != errSecSuccess || !guest) {
        out->status = (int)st;
        return -3;
    }

    CFDictionaryRef info = NULL;
    st = SecCodeCopySigningInformation(guest, kSecCSSigningInformation | kSecCSDynamicInformation, &info);
    if (st == errSecSuccess && info) {
        CFNumberRef flagsNum = (CFNumberRef)CFDictionaryGetValue(info, kSecCodeInfoFlags);
        if (flagsNum && CFGetTypeID(flagsNum) == CFNumberGetTypeID()) {
            uint32_t flags = 0;
            CFNumberGetValue(flagsNum, kCFNumberSInt32Type, &flags);
            out->cs_flags = flags;
        }
        CFStringRef ident = (CFStringRef)CFDictionaryGetValue(info, kSecCodeInfoIdentifier);
        if (ident && CFGetTypeID(ident) == CFStringGetTypeID()) {
            CFStringGetCString(ident, out->identifier, sizeof(out->identifier), kCFStringEncodingUTF8);
        }
        CFStringRef team = (CFStringRef)CFDictionaryGetValue(info, kSecCodeInfoTeamIdentifier);
        if (team && CFGetTypeID(team) == CFStringGetTypeID()) {
            CFStringGetCString(team, out->team_id, sizeof(out->team_id), kCFStringEncodingUTF8);
        }
        CFRelease(info);
    }

    if (req_str && req_str[0] != '\0') {
        CFStringRef reqCF = CFStringCreateWithCString(kCFAllocatorDefault, req_str, kCFStringEncodingUTF8);
        SecRequirementRef reqRef = NULL;
        st = SecRequirementCreateWithString(reqCF, kSecCSDefaultFlags, &reqRef);
        CFRelease(reqCF);
        if (st != errSecSuccess || !reqRef) {
            CFRelease(guest);
            out->status = (int)st;
            return -4;
        }
        st = SecCodeCheckValidity(guest, kSecCSDefaultFlags, reqRef);
        CFRelease(reqRef);
        CFRelease(guest);
        out->status = (int)st;
        if (st != errSecSuccess) {
            return -5;
        }
        return 0;
    }

    CFRelease(guest);
    out->status = 0;
    return 0;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"unsafe"
)

const (
	// csDebuggedFlag mirrors CS_DEBUGGED in <kern/cs_blobs.h>.
	csDebuggedFlag uint32 = 0x10000000
	// csRuntimeFlag mirrors kSecCodeSignatureRuntime.
	csRuntimeFlag uint32 = 0x00010000
)

// DarwinDeveloperIDVerifier enforces macOS kernel audit_token_t + Security.framework
// designated requirement verification on every accepted Unix domain socket connection.
type DarwinDeveloperIDVerifier struct {
	TeamID            string
	AllowedBundleID   string
	AuthorizedUID     int // <0 allows any non-root/console UID; >=0 pins exact UID
	RequireHardenedRT bool
}

// Mode returns the frozen verifier_mode value.
func (v *DarwinDeveloperIDVerifier) Mode() string {
	return "developer_id"
}

// Verify checks LOCAL_PEERTOKEN + SecCodeCopyGuestWithAttributes + SecCodeCheckValidity.
func (v *DarwinDeveloperIDVerifier) Verify(conn net.Conn) (PeerIdentity, error) {
	rawConn, ok := conn.(syscall.Conn)
	if !ok {
		return PeerIdentity{}, errors.New("connection does not expose raw socket descriptor")
	}
	sc, err := rawConn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, fmt.Errorf("inspect socket conn: %w", err)
	}

	reqStr := buildDarwinRequirement(v.TeamID, v.AllowedBundleID)
	cReq := C.CString(reqStr)
	defer C.free(unsafe.Pointer(cReq))

	var info C.darwin_peer_info_t
	var rc C.int
	if ctrlErr := sc.Control(func(fd uintptr) {
		rc = C.linger_verify_darwin_peer(C.int(fd), cReq, &info)
	}); ctrlErr != nil {
		return PeerIdentity{}, fmt.Errorf("socket control failed: %w", ctrlErr)
	}

	peer := PeerIdentity{
		PID:      int(info.pid),
		UID:      int(info.uid),
		Path:     C.GoString(&info.path[0]),
		BundleID: C.GoString(&info.identifier[0]),
		TeamID:   C.GoString(&info.team_id[0]),
	}
	if rc != 0 {
		return peer, fmt.Errorf("macOS peer code-signature check failed (rc=%d, osstatus=%d)", int(rc), int(info.status))
	}
	if v.AuthorizedUID >= 0 && peer.UID != v.AuthorizedUID {
		return peer, fmt.Errorf("peer uid %d does not match authorized console uid %d", peer.UID, v.AuthorizedUID)
	}
	flags := uint32(info.cs_flags)
	if flags&csDebuggedFlag != 0 {
		return peer, errors.New("peer process is running with CS_DEBUGGED")
	}
	if v.RequireHardenedRT && flags&csRuntimeFlag == 0 {
		return peer, errors.New("peer process lacks Hardened Runtime (CS_RUNTIME)")
	}
	return peer, nil
}

func buildDarwinRequirement(teamID, bundleID string) string {
	if teamID == "" && bundleID == "" {
		return ""
	}
	req := "anchor apple generic"
	if teamID != "" {
		req += fmt.Sprintf(` and certificate leaf[subject.OU] = "%s"`, teamID)
	}
	if bundleID != "" {
		req += fmt.Sprintf(` and identifier "%s"`, bundleID)
	}
	return req
}

// NonRootSameUIDVerifier permits same-UID Unix socket peers ONLY when the
// helper itself is running as a non-root local test process (os.Geteuid() != 0).
// Calling it as root always fails closed.
type NonRootSameUIDVerifier struct {
	ExpectedUID int
}

// Mode returns developer_id in test harness reporting.
func (v *NonRootSameUIDVerifier) Mode() string { return "developer_id" }

// Verify checks LOCAL_PEERTOKEN UID equality and refuses root execution.
func (v *NonRootSameUIDVerifier) Verify(conn net.Conn) (PeerIdentity, error) {
	if os.Geteuid() == 0 {
		return PeerIdentity{}, errors.New("refusing non-root test verifier while running as root")
	}
	rawConn, ok := conn.(syscall.Conn)
	if !ok {
		return PeerIdentity{}, errors.New("connection does not expose raw socket descriptor")
	}
	sc, err := rawConn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, err
	}
	var info C.darwin_peer_info_t
	var rc C.int
	if ctrlErr := sc.Control(func(fd uintptr) {
		rc = C.linger_verify_darwin_peer(C.int(fd), nil, &info)
	}); ctrlErr != nil {
		return PeerIdentity{}, ctrlErr
	}
	peer := PeerIdentity{
		PID:      int(info.pid),
		UID:      int(info.uid),
		Path:     C.GoString(&info.path[0]),
		BundleID: C.GoString(&info.identifier[0]),
		TeamID:   C.GoString(&info.team_id[0]),
	}
	if rc != 0 {
		return peer, fmt.Errorf("LOCAL_PEERTOKEN lookup failed (rc=%d)", int(rc))
	}
	if peer.UID != v.ExpectedUID {
		return peer, fmt.Errorf("peer uid %d != expected %d", peer.UID, v.ExpectedUID)
	}
	return peer, nil
}
