//go:build windows

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/winhelper"
)

func main() {
	installFlag := flag.Bool("install", false, "Install and start the LingerRemoteHelper LocalSystem service")
	uninstallFlag := flag.Bool("uninstall", false, "Stop, remove service, restore SoftwareSASGeneration, and wipe directories")
	authPhoneFlag := flag.Bool("authorize-phone", false, "Authorize one paired phone inside the SYSTEM-protected trust store")

	userSID := flag.String("user-sid", "", "Authorized Windows console user SID (S-1-5-21-...)")
	computerID := flag.String("computer-id", "", "Local Computer ID")
	svcExe := flag.String("svc-exe", "", "Path to LingerRemoteHelperSvc.exe")
	workerExe := flag.String("worker-exe", "", "Path to LingerDesktopWorker.exe")
	teamhubExe := flag.String("teamhub-exe", "", "Path to TeamHub executable (pinned via SHA-256 in Canary mode)")
	certThumbprint := flag.String("cert-thumbprint", "", "Optional Azure Trusted Signing / EV signer cert SHA-256 (switches to winverifytrust_cert)")
	phoneID := flag.String("phone-id", "", "Paired phone ID")
	phoneName := flag.String("phone-name", "Phone", "Paired phone display name")
	phonePub := flag.String("phone-pubkey", "", "Paired phone X25519 static public key (base64)")
	flag.Parse()

	var err error
	switch {
	case *installFlag:
		var pubBytes []byte
		if *phonePub != "" {
			pubBytes, err = proto.ParsePublicKeyBase64(*phonePub)
			if err != nil {
				fatalf("invalid --phone-pubkey: %v", err)
			}
		}
		err = winhelper.InstallWindowsHelper(winhelper.WindowsInstallOptions{
			SourceSvcExe:        *svcExe,
			SourceWorkerExe:     *workerExe,
			TeamHubExePath:      *teamhubExe,
			AuthorizedUserSID:   *userSID,
			ComputerID:          *computerID,
			SignerCertSHA256Hex: *certThumbprint,
			InitialPhoneID:      *phoneID,
			InitialPhoneName:    *phoneName,
			InitialPhonePub:     pubBytes,
		})
	case *uninstallFlag:
		err = winhelper.UninstallWindowsHelper()
	case *authPhoneFlag:
		pubBytes, pErr := proto.ParsePublicKeyBase64(*phonePub)
		if pErr != nil {
			fatalf("invalid --phone-pubkey: %v", pErr)
		}
		stateDir := winhelper.DefaultWindowsStateDir()
		store, sErr := daemon.OpenTrustStore(stateDir)
		if sErr != nil {
			fatalf("open trust store: %v", sErr)
		}
		defer store.Close()
		stored, aErr := store.AuthorizePhone(*phoneID, *phoneName, pubBytes, time.Now().UTC())
		if aErr != nil {
			fatalf("authorize phone: %v", aErr)
		}
		audit, _ := daemon.OpenAuditLog(filepath.Join(stateDir, "audit.jsonl"), time.Now)
		if audit != nil {
			_ = audit.Record(ipc.AuditEntry{
				Event:     "phone_authorized",
				PhoneID:   stored.PhoneID,
				PhoneName: stored.PhoneName,
				Reason:    "uac_ceremony",
			})
		}
		_ = json.NewEncoder(os.Stdout).Encode(stored)
	default:
		fmt.Fprintln(os.Stderr, "usage: linger-helper-setup.exe --install | --uninstall | --authorize-phone [flags]")
		os.Exit(2)
	}
	if err != nil {
		fatalf("%v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "linger-helper-setup: "+format+"\n", args...)
	os.Exit(1)
}
