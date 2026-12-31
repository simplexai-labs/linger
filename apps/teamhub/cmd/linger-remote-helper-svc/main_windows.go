//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows/svc"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/winhelper"
)

type helperService struct {
	stateDir  string
	workerExe string
	pipeName  string
}

func (h *helperService) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange
	s <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- runHelperServer(ctx, h.stateDir, h.workerExe, h.pipeName)
	}()

	s <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-errCh:
			if err != nil {
				s <- svc.Status{State: svc.Stopped}
				return false, 1
			}
			s <- svc.Status{State: svc.Stopped}
			return false, 0
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				s <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending}
				cancel()
				<-errCh
				s <- svc.Status{State: svc.Stopped}
				return false, 0
			case svc.SessionChange:
				// Console session changes are resolved dynamically on next worker spawn.
			}
		}
	}
}

func runHelperServer(ctx context.Context, stateDir, workerExe, pipeName string) error {
	manifest, err := winhelper.LoadPinnedCallerManifest(stateDir)
	if err != nil {
		return fmt.Errorf("load pinned caller manifest: %w", err)
	}
	sddl, err := winhelper.BuildUserPipeSDDL(manifest.AuthorizedUserSID)
	if err != nil {
		return err
	}
	if pipeName == "" {
		pipeName = ipc.DefaultEndpoint()
	}
	if pipeName == "" {
		return fmt.Errorf("unable to derive machine Named Pipe endpoint")
	}

	store, err := daemon.OpenTrustStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()

	audit, err := daemon.OpenAuditLog(filepath.Join(stateDir, "audit.jsonl"), time.Now)
	if err != nil {
		return err
	}

	verifier := &winhelper.WindowsPipeVerifier{Manifest: manifest}
	backend := &winhelper.WindowsSystemBackend{
		WorkerExePath: workerExe,
		SASEngine:     winhelper.NewWindowsSASEngine(),
	}
	srv, err := daemon.NewServer(daemon.ServerOptions{
		Store:    store,
		Audit:    audit,
		Verifier: verifier,
		Backend:  backend,
		Logger:   slog.New(slog.NewJSONHandler(os.Stderr, nil)),
	})
	if err != nil {
		return err
	}

	ln, err := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    512 * 1024,
		OutputBufferSize:   512 * 1024,
	})
	if err != nil {
		return fmt.Errorf("listen named pipe %s: %w", pipeName, err)
	}
	defer ln.Close()
	return srv.Serve(ctx, ln)
}

func main() {
	stateDir := flag.String("state-dir", winhelper.DefaultWindowsStateDir(), "Protected state directory")
	workerExe := flag.String("worker-exe", filepath.Join(winhelper.DefaultWindowsInstallDir(), "LingerDesktopWorker.exe"), "Path to Session-N desktop worker")
	pipeName := flag.String("pipe", "", "Optional Named Pipe override")
	foreground := flag.Bool("foreground", false, "Run in foreground instead of Windows SCM")
	flag.Parse()

	isSvc, err := svc.IsWindowsService()
	if err == nil && isSvc && !*foreground {
		if err := svc.Run(winhelper.WindowsServiceName, &helperService{
			stateDir:  *stateDir,
			workerExe: *workerExe,
			pipeName:  *pipeName,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "service run failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := runHelperServer(context.Background(), *stateDir, *workerExe, *pipeName); err != nil {
		fmt.Fprintf(os.Stderr, "linger-remote-helper-svc: %v\n", err)
		os.Exit(1)
	}
}
