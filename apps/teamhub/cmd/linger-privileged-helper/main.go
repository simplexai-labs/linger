package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = runServe(os.Args[2:])
	case "authorize-phone":
		err = runAuthorizePhone(os.Args[2:])
	case "install":
		err = runInstall(os.Args[2:])
	case "uninstall":
		err = runUninstall()
	case "status":
		err = runStatus(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "linger-privileged-helper: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: linger-privileged-helper <serve|authorize-phone|install|uninstall|status> [flags]")
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	stateDir := fs.String("state-dir", daemon.MacOSTrustStoreDir, "Root-owned trust store directory")
	auditLog := fs.String("audit-log", filepath.Join(daemon.MacOSAuditLogDir, "audit.jsonl"), "Hash-chained audit log path")
	sockPath := fs.String("socket", ipc.DefaultMacOSSocketPath, "Unix domain socket path")
	verifierMode := fs.String("verifier", "developer_id", "Peer verifier mode: developer_id or nonroot_test_uid")
	teamID := fs.String("team-id", "", "Required Apple Developer Team ID")
	bundleID := fs.String("bundle-id", daemon.DefaultMacOSTeamHubBundleID, "Allowed TeamHub bundle identifier")
	authorizedUID := fs.Int("authorized-uid", -1, "Authorized console UID")
	rfbAddr := fs.String("rfb-addr", "127.0.0.1:5900", "Loopback RFB Screen Sharing address")
	requireRFBAuth := fs.Bool("require-rfb-auth", true, "Require ephemeral RFB account credentials over Noise_IK")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := daemon.ValidateLoopbackRFBAddr(*rfbAddr); err != nil {
		return err
	}
	store, err := daemon.OpenTrustStore(*stateDir)
	if err != nil {
		return err
	}
	defer store.Close()

	audit, err := daemon.OpenAuditLog(*auditLog, time.Now)
	if err != nil {
		return err
	}

	verifier, err := buildVerifier(*verifierMode, *teamID, *bundleID, *authorizedUID)
	if err != nil {
		return err
	}

	backend := buildPlatformBackend(*rfbAddr, store.Config().AccountHint, *requireRFBAuth)
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	srv, err := daemon.NewServer(daemon.ServerOptions{
		Store:    store,
		Audit:    audit,
		Verifier: verifier,
		Backend:  backend,
		Logger:   logger,
	})
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(*sockPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(*sockPath)
	ln, err := net.Listen("unix", *sockPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", *sockPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(*sockPath)
	}()
	// Rely on kernel LOCAL_PEERTOKEN + SecCode verification; allow same-machine
	// console user TeamHub process to connect to the root-owned socket.
	if err := os.Chmod(*sockPath, 0o666); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger.Info("privileged_helper.started", "socket", *sockPath, "mode", backend.Mode(), "verifier", verifier.Mode())
	return srv.Serve(ctx, ln)
}

func runAuthorizePhone(args []string) error {
	fs := flag.NewFlagSet("authorize-phone", flag.ContinueOnError)
	stateDir := fs.String("state-dir", daemon.MacOSTrustStoreDir, "Trust store directory")
	auditLog := fs.String("audit-log", filepath.Join(daemon.MacOSAuditLogDir, "audit.jsonl"), "Audit log path")
	phoneID := fs.String("phone-id", "", "Paired phone ID")
	phoneName := fs.String("phone-name", "Phone", "Paired phone display name")
	pubB64 := fs.String("pubkey", "", "Phone static X25519 public key (base64)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pub, err := proto.ParsePublicKeyBase64(*pubB64)
	if err != nil {
		return fmt.Errorf("invalid --pubkey: %w", err)
	}
	store, err := daemon.OpenTrustStore(*stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	stored, err := store.AuthorizePhone(*phoneID, *phoneName, pub, time.Now().UTC())
	if err != nil {
		return err
	}
	audit, err := daemon.OpenAuditLog(*auditLog, time.Now)
	if err == nil {
		_ = audit.Record(ipc.AuditEntry{
			Event:     "phone_authorized",
			PhoneID:   stored.PhoneID,
			PhoneName: stored.PhoneName,
			Reason:    "admin_ceremony",
		})
	}
	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(stored)
}

func runInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	computerID := fs.String("computer-id", "", "Local Computer ID")
	authorizedUID := fs.Int("authorized-uid", 501, "Authorized console user UID")
	teamID := fs.String("team-id", "", "Apple Developer Team ID")
	bundleID := fs.String("bundle-id", daemon.DefaultMacOSTeamHubBundleID, "Allowed TeamHub bundle identifier")
	accountHint := fs.String("account-hint", "", "macOS login account hint")
	phoneID := fs.String("phone-id", "", "Optional initial phone ID to authorize")
	phoneName := fs.String("phone-name", "", "Optional initial phone display name")
	phonePub := fs.String("phone-pubkey", "", "Optional initial phone X25519 public key (base64)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var pubBytes []byte
	if *phonePub != "" {
		pubBytes, err = proto.ParsePublicKeyBase64(*phonePub)
		if err != nil {
			return fmt.Errorf("invalid --phone-pubkey: %w", err)
		}
	}
	return daemon.InstallMacOSHelper(daemon.MacOSInstallOptions{
		SourceBinaryPath: exe,
		ComputerID:       *computerID,
		AuthorizedUID:    *authorizedUID,
		TeamID:           *teamID,
		AllowedBundleID:  *bundleID,
		AccountHint:      *accountHint,
		InitialPhoneID:   *phoneID,
		InitialPhoneName: *phoneName,
		InitialPhonePub:  pubBytes,
	})
}

func runUninstall() error {
	return daemon.UninstallMacOSHelper()
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	sockPath := fs.String("socket", ipc.DefaultEndpoint(), "Helper IPC endpoint")
	computerID := fs.String("computer-id", "", "Computer ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	client := ipc.NewClient(*sockPath)
	st, err := client.Status(context.Background(), *computerID, "")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(st)
}

func buildVerifier(mode, teamID, bundleID string, authorizedUID int) (daemon.PeerVerifier, error) {
	switch mode {
	case "developer_id":
		if runtime.GOOS != "darwin" {
			return nil, errors.New("developer_id verifier is only supported on darwin")
		}
		if teamID == "" {
			return nil, errors.New("--team-id is required for developer_id verifier")
		}
		return newDarwinDeveloperIDVerifier(teamID, bundleID, authorizedUID), nil
	case "nonroot_test_uid":
		if os.Geteuid() == 0 {
			return nil, errors.New("nonroot_test_uid verifier is forbidden when running as root")
		}
		uid := authorizedUID
		if uid < 0 {
			uid = os.Geteuid()
		}
		return newNonRootSameUIDVerifier(uid), nil
	default:
		return nil, fmt.Errorf("unsupported --verifier mode %q", mode)
	}
}
