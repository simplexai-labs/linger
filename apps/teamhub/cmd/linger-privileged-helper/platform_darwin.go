//go:build darwin

package main

import "github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"

func newDarwinDeveloperIDVerifier(teamID, bundleID string, authorizedUID int) daemon.PeerVerifier {
	return &daemon.DarwinDeveloperIDVerifier{
		TeamID:            teamID,
		AllowedBundleID:   bundleID,
		AuthorizedUID:     authorizedUID,
		RequireHardenedRT: true,
	}
}

func newNonRootSameUIDVerifier(uid int) daemon.PeerVerifier {
	return &daemon.NonRootSameUIDVerifier{ExpectedUID: uid}
}

func buildPlatformBackend(rfbAddr, accountHint string, requireRFBAuth bool) daemon.Backend {
	return &daemon.MacOSScreenSharingBackend{
		RFBAddr:        rfbAddr,
		AccountHint:    accountHint,
		Probe:          daemon.LiveMacOSHostProbe{},
		RequireRFBAuth: requireRFBAuth,
	}
}
