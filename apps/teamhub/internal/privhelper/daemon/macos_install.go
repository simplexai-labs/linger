package daemon

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
)

const (
	// MacOSLaunchDaemonLabel is the reverse-DNS label of the optional root LaunchDaemon.
	MacOSLaunchDaemonLabel = "com.simplexai.linger.remote-helper"
	// MacOSLaunchDaemonPlistPath is the installed system LaunchDaemon plist path.
	MacOSLaunchDaemonPlistPath = "/Library/LaunchDaemons/com.simplexai.linger.remote-helper.plist"
	// MacOSLegacyAgentPlistPath is cleaned on uninstall so no orphaned LaunchAgent remains.
	MacOSLegacyAgentPlistPath = "/Library/LaunchAgents/com.simplexai.linger.remote-helper-agent.plist"
	// MacOSInstalledBinaryPath is the root-owned helper binary location.
	MacOSInstalledBinaryPath = "/Library/PrivilegedHelperTools/com.simplexai.linger.remote-helper"
	// MacOSTrustStoreDir is the root:wheel 0700 trust store directory.
	MacOSTrustStoreDir = "/Library/Application Support/LingerHelper"
	// MacOSSocketDir is the root:wheel 0755 directory holding helper.sock.
	MacOSSocketDir = "/var/run/linger-helper"
	// MacOSAuditLogDir is the root:wheel 0750 directory holding audit.jsonl.
	MacOSAuditLogDir = "/var/log/linger-helper"
	// DefaultMacOSTeamHubBundleID is the signed TeamHub executable identifier allowed to dial the helper.
	DefaultMacOSTeamHubBundleID = "com.simplexai.linger.desktop.teamhub"
)

// MacOSInstallOptions configures macOS Phase B-2A LaunchDaemon installation.
type MacOSInstallOptions struct {
	SourceBinaryPath string
	ComputerID       string
	AuthorizedUID    int
	TeamID           string
	AllowedBundleID  string
	AccountHint      string
	// Optional initial phone authorized inside the same admin ceremony.
	InitialPhoneID   string
	InitialPhoneName string
	InitialPhonePub  []byte
}

// RenderMacOSLaunchDaemonPlist renders the deterministic LaunchDaemon property list.
// Production LaunchDaemons always run with --verifier=developer_id (fail-closed).
func RenderMacOSLaunchDaemonPlist(opts MacOSInstallOptions) (string, error) {
	if strings.TrimSpace(opts.TeamID) == "" {
		return "", errors.New("Apple Team ID is required for LaunchDaemon Developer ID verification")
	}
	bundleID := strings.TrimSpace(opts.AllowedBundleID)
	if bundleID == "" {
		bundleID = DefaultMacOSTeamHubBundleID
	}
	args := []string{
		MacOSInstalledBinaryPath,
		"serve",
		"--state-dir", MacOSTrustStoreDir,
		"--audit-log", filepath.Join(MacOSAuditLogDir, "audit.jsonl"),
		"--socket", filepath.Join(MacOSSocketDir, "helper.sock"),
		"--verifier", "developer_id",
		"--team-id", opts.TeamID,
		"--bundle-id", bundleID,
		"--authorized-uid", strconv.Itoa(opts.AuthorizedUID),
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("\t<key>Label</key>\n\t<string>")
	_ = xml.EscapeText(&b, []byte(MacOSLaunchDaemonLabel))
	b.WriteString("</string>\n")
	b.WriteString("\t<key>AssociatedBundleIdentifiers</key>\n\t<string>com.simplexai.linger.desktop.preview</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range args {
		b.WriteString("\t\t<string>")
		_ = xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>\n")
	}
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n")
	b.WriteString("\t<key>ProcessType</key>\n\t<string>Interactive</string>\n")
	b.WriteString("\t<key>StandardErrorPath</key>\n\t<string>/var/log/linger-helper/stderr.log</string>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String(), nil
}

// InstallMacOSHelper performs an atomic root installation of the optional
// macOS Phase B-2A LaunchDaemon, trust store, and optional initial phone authorization.
func InstallMacOSHelper(opts MacOSInstallOptions) error {
	if runtime.GOOS != "darwin" {
		return errors.New("macOS helper installation is only supported on darwin")
	}
	if os.Geteuid() != 0 {
		return errors.New("macOS helper installation requires root privileges")
	}
	plistXML, err := RenderMacOSLaunchDaemonPlist(opts)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(MacOSInstalledBinaryPath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(MacOSTrustStoreDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(MacOSSocketDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(MacOSAuditLogDir, 0o750); err != nil {
		return err
	}

	// Copy helper binary into root-owned /Library/PrivilegedHelperTools.
	if opts.SourceBinaryPath != "" && opts.SourceBinaryPath != MacOSInstalledBinaryPath {
		if err := copyFileAtomic(opts.SourceBinaryPath, MacOSInstalledBinaryPath, 0o755); err != nil {
			return fmt.Errorf("install helper binary: %w", err)
		}
	}

	// Initialize trust store and optionally authorize the initial phone atomically.
	store, err := OpenTrustStore(MacOSTrustStoreDir)
	if err != nil {
		return err
	}
	defer store.Close()
	cfg := store.Config()
	if opts.ComputerID != "" {
		cfg.ComputerID = opts.ComputerID
	}
	if opts.AccountHint != "" {
		cfg.AccountHint = opts.AccountHint
	}
	cfg.EnabledByUser = true
	if err := store.UpdateConfig(cfg); err != nil {
		return err
	}
	audit, err := OpenAuditLog(filepath.Join(MacOSAuditLogDir, "audit.jsonl"), nil)
	if err == nil {
		_ = audit.Record(ipc.AuditEntry{Event: "helper_installed", Reason: "macos_screensharing_bridge"})
	}
	if opts.InitialPhoneID != "" && len(opts.InitialPhonePub) == 32 {
		stored, err := store.AuthorizePhone(opts.InitialPhoneID, opts.InitialPhoneName, opts.InitialPhonePub, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("authorize initial phone: %w", err)
		}
		if audit != nil {
			_ = audit.Record(ipc.AuditEntry{
				Event:     "phone_authorized",
				PhoneID:   stored.PhoneID,
				PhoneName: stored.PhoneName,
				Reason:    "install_ceremony",
			})
		}
	}

	// Unload any prior instance before updating plist and bootstrapping.
	_ = exec.Command("/bin/launchctl", "bootout", "system/"+MacOSLaunchDaemonLabel).Run()
	if err := writeAtomicBytes(MacOSLaunchDaemonPlistPath, []byte(plistXML), 0o644); err != nil {
		return fmt.Errorf("write LaunchDaemon plist: %w", err)
	}
	if out, err := exec.Command("/bin/launchctl", "bootstrap", "system", MacOSLaunchDaemonPlistPath).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UninstallMacOSHelper performs a complete zero-orphan removal of the macOS
// LaunchDaemon, binary, trust store, socket directory, and audit logs.
// macOS's own Screen Sharing system setting is intentionally left untouched.
func UninstallMacOSHelper() error {
	if runtime.GOOS != "darwin" {
		return errors.New("macOS helper uninstall is only supported on darwin")
	}
	if os.Geteuid() != 0 {
		return errors.New("macOS helper uninstall requires root privileges")
	}
	_ = exec.Command("/bin/launchctl", "bootout", "system/"+MacOSLaunchDaemonLabel).Run()
	paths := []string{
		MacOSLaunchDaemonPlistPath,
		MacOSLegacyAgentPlistPath,
		MacOSInstalledBinaryPath,
		MacOSTrustStoreDir,
		MacOSSocketDir,
		MacOSAuditLogDir,
	}
	var errs []string
	for _, p := range paths {
		if err := os.RemoveAll(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Sprintf("%s: %v", p, err))
		}
	}
	if len(errs) > 0 {
		return errors.New("uninstall cleanup errors: " + strings.Join(errs, "; "))
	}
	return nil
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return writeAtomicBytes(dst, data, perm)
}
