package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/app"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
)

func main() {
	// TEAMHUB_COMPOSIO_BASE_URL points connected apps at a self-hosted
	// Composio-compatible origin; the flag overrides the environment when it
	// is set explicitly, and empty is the Composio API. The Connected Apps
	// browser verification also uses the flag to reach its disposable test
	// adapter.
	composioBaseURL := flag.String("composio-base-url", "", "Composio-compatible API origin (default TEAMHUB_COMPOSIO_BASE_URL; empty is the Composio API)")
	privilegedHelperEndpoint := flag.String("privileged-helper-endpoint", "", "Optional local IPC endpoint override for the privileged remote helper")
	flag.Parse()
	// Only a flag the caller actually set overrides the environment, and the
	// edit lands inside config.Load before validation, so an invalid value
	// fails startup exactly like an invalid environment variable.
	composioBaseURLOverride := ""
	composioBaseURLSet := false
	privilegedHelperOverride := ""
	privilegedHelperSet := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "composio-base-url":
			composioBaseURLOverride = *composioBaseURL
			composioBaseURLSet = true
		case "privileged-helper-endpoint":
			privilegedHelperOverride = *privilegedHelperEndpoint
			privilegedHelperSet = true
		}
	})
	signals, stop := shutdownSignals()
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	cfg, err := config.Load(func(c *config.Config) {
		if composioBaseURLSet {
			c.ExternalApps.ComposioBaseURL = composioBaseURLOverride
		}
		if privilegedHelperSet {
			c.Mobile.PrivilegedHelperEndpoint = privilegedHelperOverride
		}
	})
	if err != nil {
		logger.Error("load configuration", "error", err)
		os.Exit(1) //nolint:gocritic // the process exits; releasing the signal context and timers first is unnecessary
	}
	os.Exit(serve(signals, cfg, logger, func(ctx context.Context) (shutdownApplication, error) {
		application, err := app.New(ctx, cfg, app.Deps{})
		if err != nil {
			return nil, err
		}
		if err := application.StartWorkers(ctx, skippedWorkers(os.Getenv)...); err != nil {
			application.Close()
			return nil, err
		}
		return application, nil
	}))
}

// TEAMHUB_SKIP_STARTUP_SKILL_RECONCILIATION=1 skips built-in Skill
// installation and the startup package audit. Only processes that never
// read built-in Skills use it: mirrord debugging and the Room Document E2E harness.
func skippedWorkers(environment func(string) string) []app.Worker {
	if environment("TEAMHUB_SKIP_STARTUP_SKILL_RECONCILIATION") == "1" {
		return []app.Worker{app.SkillInstall, app.SkillPackageProbe}
	}
	return nil
}
