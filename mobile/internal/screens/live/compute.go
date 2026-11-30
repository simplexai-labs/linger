package live

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
	"github.com/oldwinter/linger/mobile/internal/api"
	"github.com/oldwinter/linger/mobile/internal/components"
	"github.com/oldwinter/linger/mobile/internal/i18n"
	"github.com/oldwinter/linger/mobile/internal/layout"
	"github.com/oldwinter/linger/mobile/internal/state"
	"github.com/oldwinter/linger/mobile/internal/theme"
)

func (ctl *Controller) viewCompute(c *ui.Context, snap state.Snapshot) {
	t := c.Theme()
	ex := theme.Extra(t)
	m := layout.Of(c)

	renderDesktopHostCard := func() {
		if snap.CompanionStatus == nil {
			return
		}
		cs := snap.CompanionStatus
		ver := cs.DesktopVersion
		if ver != "" && ver[0] >= '0' && ver[0] <= '9' {
			ver = "v" + ver
		}
		sub := cs.HostName
		if ver != "" {
			sub += " · " + ver
		}
		if snap.RTTMs > 0 {
			sub += " · " + i18n.Tf("live.compute.rtt_ms", map[string]any{"ms": snap.RTTMs})
		}
		daemonOK := cs.DaemonConnection == "connected" || cs.DaemonConnection == "online"
		components.SectionCard(c, i18n.T("live.compute.desktop_title"), sub, func() {
			tone := components.ToneSuccess
			if cs.LocalModelsDegraded || !daemonOK {
				tone = components.ToneWarning
			}
			components.StatusDotPill(c, i18n.StatusLabel(cs.RuntimeState), tone)
		}, func() {
			telemetryCell := func(text string, dotCol ui.Color) {
				ui.Row(c).Grow(1).Basis(0).Padding(9, 10).Radius(10).Background(ex.MutedBg).
					Border(0.75, ex.SubtleBorder).AlignItems(ui.Center).Gap(7).Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(dotCol).Shrink(0)
					ui.Text(c, text).FontSize(12).FontWeight(500).TextColor(t.Text).MaxLines(1)
				})
			}
			daemonDot := t.Success
			if !daemonOK {
				daemonDot = t.Warning
			}
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Row(c).FillWidth().Gap(6).Children(func() {
					telemetryCell(i18n.Tf("live.compute.daemon", map[string]any{"status": i18n.StatusLabel(cs.DaemonConnection)}), daemonDot)
					telemetryCell(i18n.Tf("live.compute.server", map[string]any{"status": i18n.StatusLabel(cs.LocalServerPhase)}), ex.Info)
				})
				ui.Row(c).FillWidth().Gap(6).Children(func() {
					telemetryCell(i18n.Tf("live.compute.active_ops", map[string]any{"count": cs.ActiveOperations}), ex.Brand)
					telemetryCell(i18n.Tf("live.compute.url", map[string]any{"url": i18n.ServerURLModeLabel(cs.ServerURLMode)}), ex.TextSubtle)
				})
			})
			if cs.PreventSleep || cs.LocalModelsDegraded {
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					if cs.PreventSleep {
						components.StatusDotPill(c, i18n.T("live.compute.awake_guard"), components.ToneSuccess)
					}
					if cs.LocalModelsDegraded {
						components.StatusDotPill(c, i18n.T("live.compute.models_degraded"), components.ToneWarning)
					}
				})
			}
			if cs.PairedDevicesCount > 0 {
				ui.Text(c, i18n.Tf("live.compute.computer_devices", map[string]any{
					"count": cs.PairedDevicesCount,
				})).FontSize(11.5).TextColor(ex.TextSubtle)
			}
		})
	}

	activeCompID := ctl.activeComputerID(snap)
	renderComputersCard := func() {
		components.SectionCard(c, i18n.Tf("live.compute.computers_title", map[string]any{"count": len(snap.Computers)}), i18n.T("live.compute.computers_subtitle"), nil, func() {
			if len(snap.Computers) == 0 {
				ui.Text(c, i18n.T("live.compute.computers_empty")).FontSize(13).TextColor(t.TextMuted)
				return
			}
			for _, comp := range snap.Computers {
				comp := comp
				tone := components.ToneSuccess
				if strings.ToLower(comp.Status) != "online" {
					tone = components.ToneWarning
				}
				ui.Column(c.Key(comp.ComputerID)).FillWidth().Padding(12, 12).Radius(12).Background(ex.MutedBg).
					Border(0.75, ex.SubtleBorder).Gap(10).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Row(c).Size(36, 36).Radius(10).Background(t.Surface).Border(0.75, ex.SubtleBorder).
							AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Children(func() {
							theme.IconBox(c, 18, t.Text, theme.IconHost)
						})
						ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
							ui.Text(c, comp.DisplayName).FontSize(14.5).FontWeight(600).TextColor(t.Text).MaxLines(1)
							ui.Text(c, i18n.Tf("live.compute.computer_ops_runtimes", map[string]any{
								"ops":      comp.ActiveOperations,
								"runtimes": len(comp.Runtimes),
							})).FontSize(12).TextColor(t.TextMuted).MaxLines(1)
						})
						components.StatusDotPill(c, i18n.StatusLabel(comp.Status), tone)
					})
					ui.Row(c).FillWidth().Gap(6).Children(func() {
						permBtn := components.CompactSecondaryButton(c, i18n.T("live.compute.permissions_btn"), nil, false)
						permBtn.Grow(1).Basis(0).MinHeight(theme.TouchTarget).Padding(6, 6)
						if permBtn.Clicked() {
							ctl.openPermissionsSheet(comp.ComputerID)
						}
						brBtn := components.CompactSecondaryButton(c, i18n.T("live.compute.chrome_link_btn"), nil, false)
						brBtn.Grow(1).Basis(0).MinHeight(theme.TouchTarget).Padding(6, 6)
						if brBtn.Clicked() {
							ctl.openBrowserSheet(comp.ComputerID)
						}
						scanBtn := components.CompactSecondaryButton(c, i18n.T("live.compute.scan_skills_btn"), nil, false)
						scanBtn.Grow(1).Basis(0).MinHeight(theme.TouchTarget).Padding(6, 6)
						if scanBtn.Clicked() {
							ctl.scanSkillsAsync(snap.TenantID, comp.ComputerID)
						}
					})
					if ctl.nav.OnOpenTerminals != nil {
						termBtn := components.CompactSecondaryButton(c, i18n.T("terminals.live_entry_btn"), theme.IconTerminal, false)
						termBtn.FillWidth().MinHeight(theme.TouchTarget)
						if termBtn.Clicked() {
							ctl.nav.OnOpenTerminals(comp.ComputerID)
						}
					}
				})
			}
			ctl.mu.Lock()
			scanRes := ctl.scanResult
			ctl.mu.Unlock()
			if scanRes != "" {
				ui.Text(c, scanRes).FontSize(12).TextColor(t.Success)
			}
		})
	}

	// 1 & 2. Desktop Companion Host + Enrolled Local Computers (side-by-side on unfolded screens).
	layout.TwoPaneRow(c, m.GridColumns >= 2 && snap.CompanionStatus != nil, 12, renderDesktopHostCard, renderComputersCard)

	// 3. Model Source & BYOK Switcher (GET/POST .../model-source)
	msMode := "local"
	msModel := i18n.T("live.compute.not_configured")
	if snap.ModelSource != nil && snap.ModelSource.Status != nil {
		msMode = snap.ModelSource.Status.Mode
		msModel = resolveFriendlyModelName(snap, snap.ModelSource.Status.RuntimeModel, msModel)
	}
	components.SectionCard(c, i18n.T("live.compute.source_title"), i18n.Tf("live.compute.source_active", map[string]any{
		"source":  i18n.ModelSourceLabel(msMode),
		"runtime": msModel,
	}), func() {
		components.StatusDotPill(c, i18n.ModelSourceLabel(msMode), components.ToneBrand)
	}, func() {
		// Full-width 3-column tactile switcher tray (no ragged wrapping, high-contrast active state).
		ui.Row(c).FillWidth().Background(ex.MutedBg).Radius(12).Padding(3, 3).Gap(3).Children(func() {
			for _, m := range []string{"local", "subscription", "byok"} {
				m := m
				isCurrent := strings.EqualFold(msMode, m)
				label := i18n.ModelSourceLabel(m)
				disabled := activeCompID == ""
				bg := ui.Transparent
				fg := t.TextMuted
				if isCurrent {
					bg = t.Accent
					fg = t.AccentText
				}
				segLabel := label
				if isCurrent {
					segLabel = label + " \u2713"
				}
				btn := ui.Row(c.Key("ms_" + m)).Grow(1).Basis(0).MinHeight(theme.TouchTarget).PaddingX(6).Radius(9).
					Background(bg).AlignItems(ui.Center).Justify(ui.Center).
					Role(ui.RoleTab).Label(label).Checked(isCurrent).Disabled(disabled)
				if !disabled && !isCurrent && btn.Pressed() {
					btn.Background(t.SurfacePressed)
				}
				btn.Children(func() {
					txt := ui.Text(c, segLabel).FontSize(12.5).TextColor(fg).NoWrap().MaxLines(1)
					if isCurrent {
						txt.FontWeight(700)
					} else {
						txt.FontWeight(500)
					}
				})
				if btn.Clicked() && !isCurrent && !disabled {
					switch m {
					case "byok":
						ctl.openBYOKSheet(snap)
					case "subscription":
						components.HapticLight()
						rt := ctl.effectiveSubscriptionRuntime(snap, activeCompID)
						ctl.mu.Lock()
						ctl.subRuntime = rt
						ctl.mu.Unlock()
						go func() {
							_, _ = ctl.store.SwitchModelSource(context.Background(), activeCompID, api.ModelSourceSwitchRequest{
								Mode:    "subscription",
								Runtime: &rt,
							})
						}()
					default:
						components.HapticLight()
						go func() {
							rt := "pi"
							_, _ = ctl.store.SwitchModelSource(context.Background(), activeCompID, api.ModelSourceSwitchRequest{
								Mode:    "local",
								Runtime: &rt,
							})
						}()
					}
				}
			}
		})
		cfgBtn := components.SecondaryTouchButton(c, i18n.T("live.compute.configure_byok"), activeCompID == "")
		cfgBtn.FillWidth()
		if cfgBtn.Clicked() {
			ctl.openBYOKSheet(snap)
		}
		if strings.EqualFold(msMode, "subscription") {
			curSub := ctl.effectiveSubscriptionRuntime(snap, activeCompID)
			subIdx := 0
			if curSub == "codex" {
				subIdx = 1
			}
			if components.SegmentedControl(c, &subIdx, i18n.HarnessLabel("claude"), i18n.HarnessLabel("codex")) {
				nextRt := "claude"
				if subIdx == 1 {
					nextRt = "codex"
				}
				ctl.mu.Lock()
				ctl.subRuntime = nextRt
				ctl.mu.Unlock()
				components.HapticLight()
				go func() {
					_, _ = ctl.store.SwitchModelSource(context.Background(), activeCompID, api.ModelSourceSwitchRequest{
						Mode:    "subscription",
						Runtime: &nextRt,
					})
				}()
			}
		}
	})

	// 4. Local Models Manager (Memory Pools + Pull/Load/Make Room & Load/Unload/Remove + Recheck Hardware)
	if snap.LocalModels != nil {
		lm := snap.LocalModels
		ctl.mu.Lock()
		rechecking := ctl.recheckBusy
		ctl.mu.Unlock()

		components.SectionCard(c, i18n.T("live.compute.local_models_title"), i18n.Tf("live.compute.models_subtitle", map[string]any{
			"pool":  lm.Computer.DisplayName,
			"count": len(lm.Models),
		}), func() {
			recheckLbl := i18n.T("live.compute.recheck")
			if rechecking {
				recheckLbl = i18n.T("live.compute.checking")
			}
			btn := components.CompactSecondaryButton(c, recheckLbl, theme.IconRefresh, rechecking)
			if btn.Clicked() {
				ctl.recheckHardwareAsync(lm.Computer.ComputerID)
			}
		}, func() {
			// GPU / Unified / System RAM memory pool utilization bars
			for _, pool := range lm.Pools {
				frac := 0.0
				if pool.TotalBytes > 0 {
					frac = float64(pool.UsedBytes) / float64(pool.TotalBytes)
				}
				ui.Column(c.Key(pool.ID)).FillWidth().Gap(5).Children(func() {
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, nonEmptyOr(pool.Label, pool.ID)).FontSize(12.5).FontWeight(600).TextColor(t.Text)
						ui.Text(c, i18n.Tf("live.compute.mem_used", map[string]any{
							"used":  i18n.FormatMemorySize(pool.UsedBytes),
							"total": i18n.FormatMemorySize(pool.TotalBytes),
						})).FontSize(11.5).TextColor(t.TextMuted)
					})
					ui.Progress(c, frac).FillWidth().Height(7)
				})
			}

			// Collect currently loaded model IDs & display names for "Make Room & Load",
			// and compute max free pool memory for memory-fit guidance.
			var loadedIDs []string
			var loadedNames []string
			for _, mv := range lm.Models {
				if mv.Model.State == "loaded" {
					loadedIDs = append(loadedIDs, mv.Model.ID)
					loadedNames = append(loadedNames, nonEmptyOr(mv.Model.Name, mv.Model.ID))
				}
			}
			var maxFreeBytes int64
			for _, pool := range lm.Pools {
				if free := pool.TotalBytes - pool.UsedBytes; free > maxFreeBytes {
					maxFreeBytes = free
				}
			}

			// Individual model cards (2-column grid on unfolded foldables)
			layout.TwoColumnCards(c, m.GridColumns, 8, len(lm.Models), func(i int) {
				mv := lm.Models[i]
				mod := mv.Model
				ctl.mu.Lock()
				inFlight := ctl.modelBusy[mod.ID]
				ctl.mu.Unlock()
				busy := inFlight != ""

				stateTone := components.ToneNeutral
				switch mod.State {
				case "loaded":
					stateTone = components.ToneSuccess
				case "downloading", "loading":
					stateTone = components.ToneBrand
				case "idle":
					stateTone = components.ToneWarning
				case "failed":
					stateTone = components.ToneDanger
				}

				ui.Column(c.Key("lm_"+mod.ID)).FillWidth().Padding(12, 12).Radius(12).Background(ex.MutedBg).Border(0.75, ex.SubtleBorder).Gap(8).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
						ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
							ui.Text(c, mod.Name).FontSize(14.5).FontWeight(600).TextColor(t.Text).MaxLines(1)
							ui.Text(c, i18n.Tf("live.compute.model_specs", map[string]any{
								"quant": mod.Quant,
								"disk":  i18n.FormatMemorySize(mod.DownloadBytes),
								"vram":  i18n.FormatMemorySize(mod.MemoryBytes),
							})).FontSize(11.5).TextColor(t.TextMuted)
						})
						components.StatusDotPill(c, i18n.StatusLabel(mod.State), stateTone)
					})

					hasDegraded := mod.Degraded != nil && *mod.Degraded
					hasForced := mod.Forced != nil && *mod.Forced
					hasPressure := mod.MemoryPressureWarning != nil
					if hasDegraded || hasForced || hasPressure {
						ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
							if hasDegraded {
								if mod.EffectivePosture != nil && mod.EffectivePosture.ContextTokens > 0 {
									components.StatusPill(c, i18n.Tf("live.compute.badge_degraded_ctx", map[string]any{
										"ctx": strconv.FormatInt(mod.EffectivePosture.ContextTokens, 10),
									}), components.ToneWarning)
								} else {
									components.StatusPill(c, i18n.T("live.compute.badge_degraded"), components.ToneWarning)
								}
							}
							if hasForced {
								components.StatusPill(c, i18n.T("live.compute.badge_forced"), components.ToneWarning)
							}
							if hasPressure {
								components.StatusPill(c, i18n.T("live.compute.badge_mem_pressure"), components.ToneDanger)
							}
						})
					}

					if mod.Download != nil && mod.Download.TotalBytes > 0 {
						pct := float64(mod.Download.DoneBytes) / float64(mod.Download.TotalBytes)
						ui.Progress(c, pct).FillWidth().Height(6)
						ui.Text(c, i18n.Tf("live.compute.downloading_pct", map[string]any{
							"pct":   strconv.Itoa(int(pct*100 + 0.5)),
							"done":  i18n.FormatMemorySize(mod.Download.DoneBytes),
							"total": i18n.FormatMemorySize(mod.Download.TotalBytes),
						})).FontSize(11.5).FontWeight(600).TextColor(ex.BrandText)
					}

					if mod.Error != nil && (mod.Error.Detail != nil && *mod.Error.Detail != "" || mod.Error.Code != "") {
						errMsg := mod.Error.Code
						if mod.Error.Detail != nil && *mod.Error.Detail != "" {
							errMsg = *mod.Error.Detail
						}
						components.ErrorInline(c, errMsg, nil)
					}

					if mod.State == "idle" && mod.MemoryBytes > 0 && maxFreeBytes > 0 && mod.MemoryBytes > maxFreeBytes {
						hintKey := "live.compute.mem_tight_hint"
						if len(loadedNames) > 0 {
							hintKey = "live.compute.mem_make_room_hint"
						}
						ui.Text(c, i18n.Tf(hintKey, map[string]any{
							"need": i18n.FormatMemorySize(mod.MemoryBytes),
							"free": i18n.FormatMemorySize(maxFreeBytes),
						})).FontSize(11.5).TextColor(t.Warning)
					}

					canForceLoad := mod.Error != nil && mod.Error.CanForce != nil && *mod.Error.CanForce
					var errShortfall int64
					if mod.Error != nil && mod.Error.ShortfallBytes != nil {
						errShortfall = *mod.Error.ShortfallBytes
					}

					// Action buttons tailored to state, with explicit busy labels disabling duplicate taps!
					ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
						switch mod.State {
						case "absent":
							lbl := i18n.T("live.compute.download")
							if inFlight == "download" {
								lbl = i18n.T("live.compute.downloading")
							}
							b := components.CompactPrimaryButton(c, lbl, nil, busy)
							if b.Clicked() {
								ctl.actOnLocalModelAsync(lm.Computer.ComputerID, mod.ID, mod.Name, "download", nil, false)
							}
						case "downloading":
							lbl := i18n.T("live.compute.cancel_download")
							if inFlight == "cancel" {
								lbl = i18n.T("live.compute.canceling")
							}
							b := components.DangerTouchButton(c, lbl, busy)
							b.MinHeight(theme.TouchTarget)
							if b.Clicked() {
								ctl.actOnLocalModelAsync(lm.Computer.ComputerID, mod.ID, mod.Name, "cancel", nil, false)
							}
						case "idle":
							loadLbl := i18n.T("live.compute.load")
							if inFlight == "load" {
								loadLbl = i18n.T("live.compute.loading")
							}
							b := components.CompactPrimaryButton(c, loadLbl, nil, busy)
							if b.Clicked() {
								ctl.actOnLocalModelAsync(lm.Computer.ComputerID, mod.ID, mod.Name, "load", nil, false)
							}
							if len(loadedIDs) > 0 {
								mrLbl := i18n.T("live.compute.make_room_load")
								if inFlight == "make_room_load" {
									mrLbl = i18n.T("live.compute.loading")
								}
								mr := components.CompactSecondaryButton(c, mrLbl, nil, busy)
								if mr.Clicked() {
									ctl.mu.Lock()
									ctl.makeRoomComputerID = lm.Computer.ComputerID
									ctl.makeRoomModelID = mod.ID
									ctl.makeRoomModelName = nonEmptyOr(mod.Name, mod.ID)
									ctl.makeRoomUnloadIDs = append([]string(nil), loadedIDs...)
									ctl.makeRoomUnloadNames = append([]string(nil), loadedNames...)
									ctl.makeRoomConfirmOpen = true
									ctl.mu.Unlock()
								}
							}
							if canForceLoad {
								flLbl := i18n.T("live.compute.load_anyway")
								if inFlight == "force_load" {
									flLbl = i18n.T("live.compute.loading")
								}
								fl := components.CompactSecondaryButton(c, flLbl, nil, busy)
								if fl.Clicked() {
									ctl.openForceLoadConfirm(lm.Computer.ComputerID, mod.ID, nonEmptyOr(mod.Name, mod.ID), errShortfall)
								}
							}
							rm := components.DangerTouchButton(c, i18n.T("common.remove"), busy)
							rm.MinHeight(theme.TouchTarget)
							if rm.Clicked() {
								ctl.mu.Lock()
								ctl.removeModelID = mod.ID
								ctl.removeModelName = mod.Name
								ctl.removeModelOpen = true
								ctl.mu.Unlock()
							}
						case "failed":
							retryAction := "download"
							retryLbl := i18n.T("live.compute.retry_download")
							if mod.Storage != nil && mod.Storage.FilesPresent {
								retryAction = "load"
								retryLbl = i18n.T("live.compute.retry_load")
							}
							if inFlight == retryAction {
								if retryAction == "load" {
									retryLbl = i18n.T("live.compute.loading")
								} else {
									retryLbl = i18n.T("live.compute.downloading")
								}
							}
							rb := components.CompactPrimaryButton(c, retryLbl, nil, busy)
							if rb.Clicked() {
								ctl.actOnLocalModelAsync(lm.Computer.ComputerID, mod.ID, mod.Name, retryAction, nil, false)
							}
							if canForceLoad {
								flLbl := i18n.T("live.compute.load_anyway")
								if inFlight == "force_load" {
									flLbl = i18n.T("live.compute.loading")
								}
								fl := components.CompactSecondaryButton(c, flLbl, nil, busy)
								if fl.Clicked() {
									ctl.openForceLoadConfirm(lm.Computer.ComputerID, mod.ID, nonEmptyOr(mod.Name, mod.ID), errShortfall)
								}
							}
							if mod.Storage != nil {
								rm := components.DangerTouchButton(c, i18n.T("common.remove"), busy)
								rm.MinHeight(theme.TouchTarget)
								if rm.Clicked() {
									ctl.mu.Lock()
									ctl.removeModelID = mod.ID
									ctl.removeModelName = mod.Name
									ctl.removeModelOpen = true
									ctl.mu.Unlock()
								}
							}
						case "loaded":
							unLbl := i18n.T("live.compute.unload")
							if inFlight == "unload" {
								unLbl = i18n.T("live.compute.unloading")
							}
							b := components.CompactSecondaryButton(c, unLbl, nil, busy)
							if b.Clicked() {
								ctl.actOnLocalModelAsync(lm.Computer.ComputerID, mod.ID, mod.Name, "unload", nil, false)
							}
							rm := components.DangerTouchButton(c, i18n.T("common.remove"), busy)
							rm.MinHeight(theme.TouchTarget)
							if rm.Clicked() {
								ctl.mu.Lock()
								ctl.removeModelID = mod.ID
								ctl.removeModelName = mod.Name
								ctl.removeModelOpen = true
								ctl.mu.Unlock()
							}
						}
					})
				})
			})
		})
	}
}

func resolveFriendlyModelName(snap state.Snapshot, raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	trimmedID := strings.TrimPrefix(trimmed, "localmodels/")
	if snap.LocalModels != nil {
		for _, mv := range snap.LocalModels.Models {
			if mv.Model.ID == trimmed || mv.Model.ID == trimmedID {
				return nonEmptyOr(mv.Model.Name, mv.Model.ID)
			}
		}
	}
	return trimmedID
}

func (ctl *Controller) viewMakeRoomConfirm(c *ui.Context) {
	ctl.mu.Lock()
	compID := ctl.makeRoomComputerID
	mID := ctl.makeRoomModelID
	mName := ctl.makeRoomModelName
	unloadIDs := append([]string(nil), ctl.makeRoomUnloadIDs...)
	unloadNames := append([]string(nil), ctl.makeRoomUnloadNames...)
	ctl.mu.Unlock()
	if mID == "" || len(unloadIDs) == 0 {
		ctl.makeRoomConfirmOpen = false
		return
	}
	components.ActionSheet(c, &ctl.makeRoomConfirmOpen, mobile.ActionSheetOptions{
		Title: i18n.Tf("live.compute.make_room_title", map[string]any{"name": mName}),
		Message: i18n.Tf("live.compute.make_room_body", map[string]any{
			"loaded": strings.Join(unloadNames, ", "),
			"target": mName,
		}),
		Cancel: i18n.T("common.cancel"),
	}, mobile.Action{
		Label:       i18n.T("live.compute.make_room_confirm"),
		Destructive: true,
		OnTap: func() {
			ctl.actOnLocalModelAsync(compID, mID, mName, "load", unloadIDs, false)
		},
	})
}

func (ctl *Controller) openForceLoadConfirm(computerID, modelID, modelName string, shortfallBytes int64) {
	ctl.mu.Lock()
	ctl.forceLoadComputerID = computerID
	ctl.forceLoadModelID = modelID
	ctl.forceLoadModelName = modelName
	ctl.forceLoadShortfall = shortfallBytes
	ctl.forceLoadConfirmOpen = true
	ctl.mu.Unlock()
}

func (ctl *Controller) viewForceLoadConfirm(c *ui.Context) {
	ctl.mu.Lock()
	compID := ctl.forceLoadComputerID
	mID := ctl.forceLoadModelID
	mName := ctl.forceLoadModelName
	shortfall := ctl.forceLoadShortfall
	ctl.mu.Unlock()
	if mID == "" {
		ctl.forceLoadConfirmOpen = false
		return
	}
	msg := i18n.T("live.compute.force_load_body")
	if shortfall > 0 {
		msg = i18n.Tf("live.compute.force_load_shortfall_body", map[string]any{
			"shortfall": i18n.FormatMemorySize(shortfall),
		})
	}
	components.ActionSheet(c, &ctl.forceLoadConfirmOpen, mobile.ActionSheetOptions{
		Title:   i18n.Tf("live.compute.force_load_title", map[string]any{"name": mName}),
		Message: msg,
		Cancel:  i18n.T("common.cancel"),
	}, mobile.Action{
		Label:       i18n.T("live.compute.load_anyway"),
		Destructive: true,
		OnTap: func() {
			ctl.actOnLocalModelAsync(compID, mID, mName, "load", nil, true)
		},
	})
}

func (ctl *Controller) actOnLocalModelAsync(computerID, modelID, modelName, action string, unloadFirst []string, force bool) {
	key := action
	if action == "load" && force {
		key = "force_load"
	} else if action == "load" && len(unloadFirst) > 0 {
		key = "make_room_load"
	}
	ctl.mu.Lock()
	if ctl.modelBusy[modelID] != "" {
		ctl.mu.Unlock()
		return
	}
	ctl.modelBusy[modelID] = key
	ctl.mu.Unlock()

	if action == "remove" || action == "cancel" {
		components.HapticWarning()
	} else {
		components.HapticLight()
	}

	displayName := nonEmptyOr(modelName, modelID)
	go func() {
		req := api.LocalModelActionRequest{
			Action:      action,
			UnloadFirst: unloadFirst,
		}
		if force {
			f := true
			req.Force = &f
		}
		err := ctl.store.ActOnLocalModelWithOptions(context.Background(), computerID, modelID, req)
		ctl.mu.Lock()
		delete(ctl.modelBusy, modelID)
		ctl.mu.Unlock()
		if err == nil {
			components.HapticSuccess()
			ctl.setNotice(i18n.Tf("live.compute.toast.model_accepted", map[string]any{
				"id":     displayName,
				"action": i18n.LocalModelActionLabel(key),
			}))
		} else if action == "load" && !force {
			var apiErr *api.APIError
			if errors.As(err, &apiErr) && apiErr.IsCode("LOCAL_MODEL_NO_ROOM") && strings.EqualFold(apiErr.DetailField("can_force"), "true") {
				var shortfall int64
				if raw := apiErr.DetailField("shortfall_bytes"); raw != "" {
					if parsed, pErr := strconv.ParseInt(raw, 10, 64); pErr == nil && parsed > 0 {
						shortfall = parsed
					}
				}
				ctl.store.EnqueueUI(func() {
					ctl.openForceLoadConfirm(computerID, modelID, displayName, shortfall)
				})
			}
		}
		ctl.store.Notify()
	}()
}

func (ctl *Controller) recheckHardwareAsync(computerID string) {
	ctl.mu.Lock()
	ctl.recheckBusy = true
	ctl.mu.Unlock()
	go func() {
		_ = ctl.store.RecheckLocalModels(context.Background(), computerID)
		ctl.mu.Lock()
		ctl.recheckBusy = false
		ctl.mu.Unlock()
		ctl.store.Notify()
	}()
}

func (ctl *Controller) viewRemoveModelConfirm(c *ui.Context, snap state.Snapshot) {
	ctl.mu.Lock()
	mID := ctl.removeModelID
	mName := ctl.removeModelName
	ctl.mu.Unlock()
	components.ActionSheet(c, &ctl.removeModelOpen, mobile.ActionSheetOptions{
		Title:   i18n.Tf("live.compute.remove_title", map[string]any{"name": mName}),
		Message: i18n.T("live.compute.remove_body"),
		Cancel:  i18n.T("common.cancel"),
	}, mobile.Action{
		Label:       i18n.T("live.compute.delete_weights"),
		Destructive: true,
		OnTap: func() {
			if snap.LocalModels != nil {
				ctl.actOnLocalModelAsync(snap.LocalModels.Computer.ComputerID, mID, mName, "remove", nil, false)
			}
		},
	})
}

func (ctl *Controller) openPermissionsSheet(computerID string) {
	ctl.mu.Lock()
	if computerID != "" {
		ctl.selectedComputerID = computerID
	}
	ctl.permAppGrants = nil
	ctl.permAppGrantBusy = ""
	ctl.permSheetOpen = true
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		tid := ctl.store.Snapshot().TenantID
		cid := ctl.activeComputerID(ctl.store.Snapshot())
		if cl == nil || tid == "" || cid == "" {
			return
		}
		if st, err := cl.GetLocalComputerPermissionsTyped(context.Background(), tid, cid); err == nil {
			ctl.mu.Lock()
			ctl.permStatus = &st
			ctl.mu.Unlock()
		}
		if grants, err := cl.ListLocalComputerAppGrants(context.Background(), tid, cid); err == nil {
			ctl.mu.Lock()
			ctl.permAppGrants = grants
			ctl.mu.Unlock()
		}
		ctl.store.Notify()
	}()
}

func (ctl *Controller) viewPermissionsSheet(c *ui.Context, snap state.Snapshot) {
	t := c.Theme()
	mobile.Sheet(c, &ctl.permSheetOpen, mobile.SheetOptions{Detents: []float32{0.65, 0.90}, Label: i18n.T("live.compute.perms_a11y")}, func() {
		ctl.mu.Lock()
		st := ctl.permStatus
		appGrants := append([]api.LocalComputerAppGrant(nil), ctl.permAppGrants...)
		grantBusy := ctl.permAppGrantBusy
		ctl.mu.Unlock()
		cid := ctl.activeComputerID(snap)
		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(10, 16, 24, 16).Gap(10).Children(func() {
				ui.Text(c, i18n.T("live.compute.host_perms_title")).FontSize(18).Bold().TextColor(t.Text)
				if st == nil {
					components.LoadingSkeleton(c, 2)
					return
				}
				for _, subj := range st.Subjects {
					subj := subj
					components.SectionCard(c.Key(subj.Subject), i18n.Tf("live.compute.app_line", map[string]any{"name": subj.Subject}), st.Platform, nil, func() {
						for _, p := range subj.Permissions {
							p := p
							tone := components.ToneWarning
							if p.State == "granted" {
								tone = components.ToneSuccess
							}
							ui.Row(c.Key(p.ID)).FillWidth().MinHeight(44).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
								ui.Text(c, p.ID).FontSize(13).TextColor(t.Text).Grow(1).Basis(0)
								components.StatusPill(c, i18n.StatusLabel(p.State), tone)
								if p.State != "granted" {
									action := "open_settings"
									lbl := i18n.T("live.compute.settings_btn")
									if p.Prompt == "available" {
										action = "prompt"
										lbl = i18n.T("live.compute.prompt_btn")
									}
									btn := components.SecondaryTouchButton(c, lbl, false)
									if btn.Clicked() {
										go func() {
											if cl := ctl.store.Client(); cl != nil {
												if updated, err := cl.ActOnLocalComputerPermissionTyped(context.Background(), snap.TenantID, cid, subj.Subject, p.ID, action); err == nil {
													ctl.mu.Lock()
													ctl.permStatus = &updated
													ctl.mu.Unlock()
													ctl.store.Notify()
												}
											}
										}()
									}
								}
							})
						}
					})
				}

				if len(appGrants) > 0 {
					components.SectionCard(c, i18n.Tf("live.compute.app_grants_title", map[string]any{"count": len(appGrants)}), i18n.T("live.compute.app_grants_sub"), nil, func() {
						for _, g := range appGrants {
							g := g
							busy := grantBusy == g.ID
							ui.Row(c.Key("ag_" + g.ID)).FillWidth().MinHeight(48).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
								ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
									ui.Text(c, nonEmptyOr(g.AppName, g.BundleID)).FontSize(13.5).FontWeight(600).TextColor(t.Text).MaxLines(1)
									ui.Text(c, i18n.Tf("live.compute.app_grant_meta", map[string]any{
										"agent":  g.AgentDisplayName,
										"bundle": g.BundleID,
									})).FontSize(11.5).TextColor(t.TextMuted).MaxLines(1)
								})
								revBtn := components.DangerTouchButton(c, i18n.T("live.compute.app_grant_revoke"), busy)
								revBtn.MinHeight(theme.TouchTarget)
								if revBtn.Clicked() {
									ctl.revokeAppGrantAsync(snap.TenantID, cid, g.ID)
								}
							})
						}
					})
				}
			})
		})
	})
}

func (ctl *Controller) revokeAppGrantAsync(tenantID, computerID, grantID string) {
	ctl.mu.Lock()
	if ctl.permAppGrantBusy != "" {
		ctl.mu.Unlock()
		return
	}
	ctl.permAppGrantBusy = grantID
	ctl.mu.Unlock()
	components.HapticWarning()
	go func() {
		cl := ctl.store.Client()
		var err error
		if cl != nil && tenantID != "" && computerID != "" {
			err = cl.RevokeLocalComputerAppGrant(context.Background(), tenantID, computerID, grantID)
		}
		ctl.mu.Lock()
		ctl.permAppGrantBusy = ""
		if err == nil {
			filtered := ctl.permAppGrants[:0]
			for _, g := range ctl.permAppGrants {
				if g.ID != grantID {
					filtered = append(filtered, g)
				}
			}
			ctl.permAppGrants = filtered
		}
		ctl.mu.Unlock()
		if err != nil {
			ctl.store.SetTransientError(api.PresentError(err))
		}
		ctl.store.Notify()
	}()
}

func (ctl *Controller) openBrowserSheet(computerID string) {
	ctl.mu.Lock()
	if computerID != "" {
		ctl.selectedComputerID = computerID
	}
	ctl.browserToken = ""
	ctl.browserErr = ""
	ctl.browserNotice = ""
	ctl.browserSheetOpen = true
	ctl.mu.Unlock()
	ctl.refreshBrowserStatus(computerID)
}

func (ctl *Controller) refreshBrowserStatus(computerID string) {
	go func() {
		cl := ctl.store.Client()
		tid := ctl.store.Snapshot().TenantID
		cid := computerID
		if cid == "" {
			cid = ctl.activeComputerID(ctl.store.Snapshot())
		}
		if cl == nil || tid == "" || cid == "" {
			return
		}
		st, err := cl.GetLocalComputerBrowserConnectionTyped(context.Background(), tid, cid)
		ctl.store.EnqueueUI(func() {
			ctl.mu.Lock()
			if err != nil {
				ctl.browserErr = api.PresentError(err)
			} else {
				cp := st
				ctl.browserStatus = &cp
				ctl.browserErr = ""
				if cp.Profile != nil {
					ctl.browserProfile = *cp.Profile
				}
			}
			ctl.mu.Unlock()
		})
	}()
}

func (ctl *Controller) viewBrowserSheet(c *ui.Context, snap state.Snapshot) {
	t := c.Theme()
	ex := theme.Extra(t)
	wasOpen := ctl.browserSheetOpen
	mobile.Sheet(c, &ctl.browserSheetOpen, mobile.SheetOptions{Detents: []float32{0.68, 0.90}, Label: i18n.T("live.compute.browser_a11y")}, func() {
		ctl.mu.Lock()
		st := ctl.browserStatus
		busy := ctl.browserBusy
		bErr := ctl.browserErr
		bNotice := ctl.browserNotice
		ctl.mu.Unlock()
		cid := ctl.activeComputerID(snap)
		pairingActive := st != nil && st.Pairing != nil && (st.Pairing.State == "pending" || st.Pairing.State == "verifying")

		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(10, 16, 24, 16).Gap(10).Children(func() {
				ui.Text(c, i18n.T("live.compute.browser_title")).FontSize(18).Bold().TextColor(t.Text)
				if bErr != "" {
					components.StatusBanner(c, components.ToneDanger, bErr, i18n.T("common.dismiss"), func() {
						ctl.mu.Lock()
						ctl.browserErr = ""
						ctl.mu.Unlock()
					})
				}
				if bNotice != "" {
					components.StatusBanner(c, components.ToneSuccess, bNotice, i18n.T("common.ok"), func() {
						ctl.mu.Lock()
						ctl.browserNotice = ""
						ctl.mu.Unlock()
					})
				}
				if st != nil {
					stateTone := components.ToneInfo
					if st.State == "connected" {
						stateTone = components.ToneSuccess
					} else if st.State == "token_invalid" || st.State == "browser_unavailable" || st.State == "extension_unavailable" {
						stateTone = components.ToneWarning
					}
					ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
						components.StatusDotPill(c, i18n.StatusLabel(st.State)+" ("+i18n.BrowserModeLabel(st.Mode)+")", stateTone)
						if st.Extension != nil && *st.Extension != "" {
							components.StatusPill(c, *st.Extension, components.ToneNeutral)
						}
					})
					if st.Message != nil && strings.TrimSpace(*st.Message) != "" {
						ui.Text(c, *st.Message).FontSize(12.5).TextColor(t.TextMuted)
					}
				}

				if pairingActive {
					code := "----"
					if st.Pairing.Code != nil && strings.TrimSpace(*st.Pairing.Code) != "" {
						code = strings.TrimSpace(*st.Pairing.Code)
					}
					ui.Column(c).FillWidth().Padding(12, 14).Radius(12).Background(ex.BrandTint).
						Border(0.75, ex.Brand.Alpha(0.32)).Gap(6).Children(func() {
						ui.Text(c, i18n.T("live.compute.browser_pairing_title")).FontSize(12).FontWeight(700).TextColor(ex.BrandText)
						ui.Text(c, code).Font("monospace").FontSize(26).Bold().TextColor(t.Text)
						ui.Text(c, i18n.T("live.compute.browser_pairing_hint")).FontSize(12).LineHeight(1.35).TextColor(t.TextMuted)
						ui.Row(c).FillWidth().Gap(8).Children(func() {
							checkBtn := components.SecondaryTouchButton(c, i18n.T("common.refresh"), busy)
							checkBtn.Grow(1).Basis(0)
							if checkBtn.Clicked() {
								ctl.refreshBrowserStatus(cid)
							}
							cancelBtn := components.DangerTouchButton(c, i18n.T("live.compute.browser_cancel_pairing"), busy)
							cancelBtn.Grow(1).Basis(0)
							if cancelBtn.Clicked() {
								ctl.cancelBrowserPairingAsync(snap.TenantID, cid)
							}
						})
					})
				}

				components.FormField(c, i18n.T("live.compute.chrome_profile"), i18n.T("common.default"), &ctl.browserProfile, false)

				pairBtn := components.PrimaryTouchButton(c, func() string {
					if busy {
						return i18n.T("common.saving")
					}
					return i18n.T("live.compute.pair_chrome_btn")
				}(), busy || pairingActive)
				pairBtn.FillWidth()
				if pairBtn.Clicked() {
					ctl.startBrowserPairingAsync(snap.TenantID, cid, strings.TrimSpace(ctl.browserProfile))
				}

				components.FormField(c, i18n.T("live.compute.browser_token_label"), i18n.T("live.compute.browser_token_placeholder"), &ctl.browserToken, true)
				ui.Row(c).FillWidth().Gap(8).Children(func() {
					connBtn := components.SecondaryTouchButton(c, i18n.T("live.compute.connect_chrome"), busy || strings.TrimSpace(ctl.browserToken) == "")
					connBtn.Grow(1).Basis(0)
					if connBtn.Clicked() {
						tok := strings.TrimSpace(ctl.browserToken)
						prof := strings.TrimSpace(ctl.browserProfile)
						ctl.browserToken = "" // immediately wipe token from UI buffer
						ctl.connectBrowserWithTokenAsync(snap.TenantID, cid, tok, prof)
					}
					discBtn := components.DangerTouchButton(c, i18n.T("live.compute.disconnect"), busy)
					if discBtn.Clicked() {
						ctl.disconnectBrowserAsync(snap.TenantID, cid)
					}
				})
			})
		})
	})
	if wasOpen && !ctl.browserSheetOpen {
		ctl.mu.Lock()
		ctl.browserToken = ""
		ctl.mu.Unlock()
	}
}

func (ctl *Controller) startBrowserPairingAsync(tenantID, computerID, profile string) {
	ctl.mu.Lock()
	ctl.browserBusy = true
	ctl.browserErr = ""
	ctl.browserNotice = ""
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		if cl == nil || tenantID == "" || computerID == "" {
			ctl.mu.Lock()
			ctl.browserBusy = false
			ctl.mu.Unlock()
			return
		}
		updated, err := cl.StartLocalComputerBrowserPairing(context.Background(), tenantID, computerID, profile)
		ctl.store.EnqueueUI(func() {
			ctl.mu.Lock()
			ctl.browserBusy = false
			if err != nil {
				ctl.browserErr = api.PresentError(err)
			} else {
				cp := updated
				ctl.browserStatus = &cp
				ctl.browserNotice = i18n.T("live.compute.toast.browser_pairing_started")
			}
			ctl.mu.Unlock()
		})
	}()
}

func (ctl *Controller) cancelBrowserPairingAsync(tenantID, computerID string) {
	ctl.mu.Lock()
	ctl.browserBusy = true
	ctl.browserErr = ""
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		if cl == nil || tenantID == "" || computerID == "" {
			ctl.mu.Lock()
			ctl.browserBusy = false
			ctl.mu.Unlock()
			return
		}
		updated, err := cl.CancelLocalComputerBrowserPairing(context.Background(), tenantID, computerID)
		ctl.store.EnqueueUI(func() {
			ctl.mu.Lock()
			ctl.browserBusy = false
			if err != nil {
				ctl.browserErr = api.PresentError(err)
			} else {
				cp := updated
				ctl.browserStatus = &cp
			}
			ctl.mu.Unlock()
		})
	}()
}

func (ctl *Controller) connectBrowserWithTokenAsync(tenantID, computerID, token, profile string) {
	ctl.mu.Lock()
	ctl.browserBusy = true
	ctl.browserErr = ""
	ctl.browserNotice = ""
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		if cl == nil || tenantID == "" || computerID == "" {
			ctl.mu.Lock()
			ctl.browserBusy = false
			ctl.mu.Unlock()
			return
		}
		updated, err := cl.PutLocalComputerBrowserConnectionTyped(context.Background(), tenantID, computerID, token, profile)
		ctl.store.EnqueueUI(func() {
			ctl.mu.Lock()
			ctl.browserBusy = false
			if err != nil {
				ctl.browserErr = api.PresentError(err)
			} else {
				cp := updated
				ctl.browserStatus = &cp
				ctl.browserNotice = i18n.T("live.compute.toast.browser_connected")
			}
			ctl.mu.Unlock()
		})
	}()
}

func (ctl *Controller) disconnectBrowserAsync(tenantID, computerID string) {
	ctl.mu.Lock()
	ctl.browserBusy = true
	ctl.browserErr = ""
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		if cl == nil || tenantID == "" || computerID == "" {
			ctl.mu.Lock()
			ctl.browserBusy = false
			ctl.mu.Unlock()
			return
		}
		err := cl.DeleteLocalComputerBrowserConnection(context.Background(), tenantID, computerID)
		ctl.store.EnqueueUI(func() {
			ctl.mu.Lock()
			ctl.browserBusy = false
			if err != nil {
				ctl.browserErr = api.PresentError(err)
			}
			ctl.mu.Unlock()
		})
		if err == nil {
			ctl.refreshBrowserStatus(computerID)
		}
	}()
}

func validModelSourceRuntime(rt string) bool {
	return rt == "pi" || rt == "claude" || rt == "codex"
}

func validByokProtocol(protocol string) bool {
	return protocol == "openai-chat" || protocol == "openai-responses" || protocol == "anthropic"
}

func (ctl *Controller) effectiveSubscriptionRuntime(snap state.Snapshot, compID string) string {
	ctl.mu.Lock()
	saved := ctl.subRuntime
	ctl.mu.Unlock()
	if saved == "claude" || saved == "codex" {
		return saved
	}
	if snap.ModelSource != nil && snap.ModelSource.Status != nil {
		rt := snap.ModelSource.Status.Runtime
		if rt == "claude" || rt == "codex" {
			return rt
		}
	}
	for _, comp := range snap.Computers {
		if compID != "" && comp.ComputerID != compID {
			continue
		}
		for _, rt := range comp.Runtimes {
			if rt.Type == "claude" || rt.Type == "codex" {
				return rt.Type
			}
		}
	}
	return "claude"
}

func (ctl *Controller) openBYOKSheet(snap state.Snapshot) {
	ctl.mu.Lock()
	if snap.ModelSource != nil && snap.ModelSource.Status != nil {
		st := snap.ModelSource.Status
		ctl.byokMode = st.Mode
		if validModelSourceRuntime(st.Runtime) {
			ctl.byokRuntime = st.Runtime
		}
		if st.Byok.BaseURL != nil {
			ctl.byokBaseURL = *st.Byok.BaseURL
		}
		if st.Byok.Path != nil {
			ctl.byokPath = *st.Byok.Path
		} else if st.Byok.Configured {
			ctl.byokPath = ""
		}
		if st.Byok.Endpoint != nil {
			ctl.byokEndpoint = *st.Byok.Endpoint
		} else if st.Byok.Configured {
			ctl.byokEndpoint = ""
		}
		if st.Byok.Protocol != nil && validByokProtocol(*st.Byok.Protocol) {
			ctl.byokProtocol = *st.Byok.Protocol
		}
		if st.Byok.ModelID != nil {
			ctl.byokModelID = *st.Byok.ModelID
		}
	}
	if !validModelSourceRuntime(ctl.byokRuntime) {
		ctl.byokRuntime = "pi"
	}
	if !validByokProtocol(ctl.byokProtocol) {
		ctl.byokProtocol = "openai-chat"
	}
	ctl.byokAPIKey = ""
	ctl.byokTestMsg = ""
	ctl.byokSheetOpen = true
	ctl.mu.Unlock()
}

func (ctl *Controller) viewBYOKSheet(c *ui.Context, snap state.Snapshot) {
	t := c.Theme()
	wasOpen := ctl.byokSheetOpen
	mobile.Sheet(c, &ctl.byokSheetOpen, mobile.SheetOptions{Detents: []float32{0.80, 0.94}, Label: i18n.T("live.compute.byok_a11y")}, func() {
		ctl.mu.Lock()
		busy := ctl.byokBusy
		testMsg := ctl.byokTestMsg
		curRuntime := ctl.byokRuntime
		curProtocol := ctl.byokProtocol
		models := append([]api.ByokModel(nil), ctl.byokModels...)
		ctl.mu.Unlock()
		cid := ctl.activeComputerID(snap)

		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(10, 16, 24, 16).Gap(10).Children(func() {
				ui.Text(c, i18n.T("live.compute.byok_title")).FontSize(18).Bold().TextColor(t.Text)
				if testMsg != "" {
					components.StatusBanner(c, components.ToneInfo, testMsg, "", nil)
				}

				runtimes := []string{"pi", "claude", "codex"}
				rtIdx := 0
				for i, r := range runtimes {
					if curRuntime == r {
						rtIdx = i
						break
					}
				}
				ui.Text(c, i18n.T("live.compute.harness_label")).FontSize(12).FontWeight(600).TextColor(t.TextMuted)
				if components.SegmentedControl(c, &rtIdx, i18n.T("live.compute.harness_pi"), i18n.T("live.compute.harness_claude"), i18n.T("live.compute.harness_codex")) {
					ctl.mu.Lock()
					ctl.byokRuntime = runtimes[rtIdx]
					ctl.mu.Unlock()
				}

				protocols := []string{"openai-chat", "openai-responses", "anthropic"}
				protoIdx := 0
				for i, p := range protocols {
					if curProtocol == p {
						protoIdx = i
						break
					}
				}
				ui.Text(c, i18n.T("live.compute.protocol_label")).FontSize(12).FontWeight(600).TextColor(t.TextMuted)
				if components.SegmentedControl(c, &protoIdx, i18n.T("live.compute.protocol.openai_chat"), i18n.T("live.compute.protocol.responses"), i18n.T("live.compute.protocol.anthropic")) {
					ctl.mu.Lock()
					ctl.byokProtocol = protocols[protoIdx]
					ctl.mu.Unlock()
				}

				components.FormField(c, i18n.T("live.compute.base_url"), "https://api.openai.com", &ctl.byokBaseURL, false)
				components.FormField(c, i18n.T("live.compute.path_label"), "/v1", &ctl.byokPath, false)
				components.FormField(c, i18n.T("live.compute.endpoint_label"), "/chat/completions", &ctl.byokEndpoint, false)
				components.FormField(c, i18n.T("live.compute.model_id_label"), "gpt-4o-mini", &ctl.byokModelID, false)
				components.FormField(c, i18n.T("live.compute.api_key_desktop"), "sk-...", &ctl.byokAPIKey, true)

				ui.Row(c).FillWidth().Gap(8).Children(func() {
					testBtn := components.SecondaryTouchButton(c, i18n.T("live.compute.test_conn"), busy)
					testBtn.Grow(1).Basis(0)
					if testBtn.Clicked() {
						ctl.testBYOKAsync(snap.TenantID, cid)
					}
					listBtn := components.SecondaryTouchButton(c, i18n.T("live.compute.list_models"), busy)
					listBtn.Grow(1).Basis(0)
					if listBtn.Clicked() {
						ctl.listBYOKModelsAsync(snap.TenantID, cid)
					}
				})

				if len(models) > 0 {
					components.SectionCard(c, i18n.Tf("live.compute.provider_models", map[string]any{"count": len(models)}), i18n.T("live.compute.provider_models_sub"), nil, func() {
						for _, m := range models {
							m := m
							lbl := m.ID
							if m.Name != nil && *m.Name != "" {
								lbl = *m.Name + " (" + m.ID + ")"
							}
							row := ui.Row(c.Key("bm_"+m.ID)).FillWidth().MinHeight(theme.TouchTarget).Padding(6, 8).Radius(8).
								AlignItems(ui.Center).Role(ui.RoleButton).Label(i18n.Tf("live.compute.select_model_a11y", map[string]any{"id": m.ID}))
							row.Children(func() { ui.Text(c, lbl).FontSize(13).TextColor(t.Accent) })
							if row.Clicked() {
								ctl.mu.Lock()
								ctl.byokModelID = m.ID
								ctl.mu.Unlock()
							}
						}
					})
				}

				applyBtn := components.PrimaryTouchButton(c, i18n.T("live.compute.switch_byok"), busy || strings.TrimSpace(ctl.byokModelID) == "")
				applyBtn.FillWidth()
				if applyBtn.Clicked() {
					in := ctl.currentBYOKInput()
					ctl.mu.Lock()
					rt := ctl.byokRuntime
					if !validModelSourceRuntime(rt) {
						rt = "pi"
					}
					ctl.byokBusy = true
					ctl.mu.Unlock()
					go func() {
						_, err := ctl.store.SwitchModelSource(context.Background(), cid, api.ModelSourceSwitchRequest{
							Mode:    "byok",
							Runtime: &rt,
							Byok:    &in,
						})
						ctl.store.EnqueueUI(func() {
							ctl.mu.Lock()
							ctl.byokBusy = false
							if err == nil {
								ctl.byokAPIKey = ""
								ctl.byokSheetOpen = false
							} else {
								ctl.byokTestMsg = i18n.Tf("live.compute.toast.switch_failed", map[string]any{"err": api.PresentError(err)})
							}
							ctl.mu.Unlock()
						})
					}()
				}
			})
		})
	})
	if wasOpen && !ctl.byokSheetOpen {
		// Wipe sensitive API key from memory immediately when the BYOK sheet closes.
		ctl.mu.Lock()
		ctl.byokAPIKey = ""
		ctl.mu.Unlock()
	}
}

func (ctl *Controller) currentBYOKInput() api.ByokInput {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	var keyPtr *string
	if ctl.byokAPIKey != "" {
		k := ctl.byokAPIKey
		keyPtr = &k
	}
	proto := ctl.byokProtocol
	if !validByokProtocol(proto) {
		proto = "openai-chat"
	}
	return api.ByokInput{
		BaseURL:  strings.TrimSpace(ctl.byokBaseURL),
		Path:     strings.TrimSpace(ctl.byokPath),
		Endpoint: strings.TrimSpace(ctl.byokEndpoint),
		Protocol: proto,
		ModelID:  strings.TrimSpace(ctl.byokModelID),
		APIKey:   keyPtr,
	}
}

func (ctl *Controller) testBYOKAsync(tenantID, compID string) {
	in := ctl.currentBYOKInput()
	ctl.mu.Lock()
	ctl.byokBusy = true
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		var msg string
		if cl != nil {
			res, err := cl.TestLocalComputerModelSourceTyped(context.Background(), tenantID, compID, in)
			if err != nil {
				msg = i18n.Tf("live.compute.toast.test_failed", map[string]any{"err": api.PresentError(err)})
			} else if res.Ok {
				msg = i18n.Tf("live.compute.toast.connected_ok", map[string]any{
					"model": res.ModelID,
					"ctx":   res.ContextWindow,
				})
			} else {
				msg = i18n.T("live.compute.toast.endpoint_not_ok")
			}
		}
		ctl.mu.Lock()
		ctl.byokBusy = false
		ctl.byokTestMsg = msg
		ctl.mu.Unlock()
		ctl.store.Notify()
	}()
}

func (ctl *Controller) listBYOKModelsAsync(tenantID, compID string) {
	in := ctl.currentBYOKInput()
	ctl.mu.Lock()
	ctl.byokBusy = true
	ctl.mu.Unlock()
	go func() {
		cl := ctl.store.Client()
		var list []api.ByokModel
		var msg string
		if cl != nil {
			res, err := cl.ListLocalComputerByokModelsTyped(context.Background(), tenantID, compID, in)
			if err != nil {
				msg = i18n.Tf("live.compute.toast.list_failed", map[string]any{"err": api.PresentError(err)})
			} else {
				list = res.Models
				msg = i18n.Tf("live.compute.toast.loaded_models", map[string]any{"count": len(res.Models)})
			}
		}
		ctl.mu.Lock()
		ctl.byokBusy = false
		ctl.byokModels = list
		ctl.byokTestMsg = msg
		ctl.mu.Unlock()
		ctl.store.Notify()
	}()
}

func (ctl *Controller) scanSkillsAsync(tenantID, compID string) {
	go func() {
		if cl := ctl.store.Client(); cl != nil {
			_, err := cl.ScanLocalComputerSkills(context.Background(), tenantID, compID)
			ctl.mu.Lock()
			if err != nil {
				ctl.scanResult = i18n.Tf("live.compute.toast.skill_scan_failed", map[string]any{"err": api.PresentError(err)})
			} else {
				ctl.scanResult = i18n.T("live.compute.toast.skill_scan_ok")
			}
			ctl.mu.Unlock()
			ctl.store.Notify()
			_ = ctl.store.RefreshActiveHost(context.Background())
		}
	}()
}

func (ctl *Controller) activeComputerID(snap state.Snapshot) string {
	ctl.mu.Lock()
	cid := ctl.selectedComputerID
	ctl.mu.Unlock()
	if cid != "" {
		return cid
	}
	if len(snap.Computers) > 0 {
		return snap.Computers[0].ComputerID
	}
	if snap.LocalModels != nil {
		return snap.LocalModels.Computer.ComputerID
	}
	return ""
}
