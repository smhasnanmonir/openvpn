package appui

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"

	"github.com/smhasnanmonir/openvpn/desktop/internal/app"
	"github.com/smhasnanmonir/openvpn/desktop/internal/autostart"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/profile"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
)

// View is the MyGo native view. It runs on the UI thread; all slow work lives
// in the service and is read through thread-safe snapshots.
func (a *App) View(c *ui.Context) {
	dark := false
	if a.svc != nil {
		dark = a.svc.Settings().Theme == settings.ThemeDark
	}
	c.SetTheme(appTheme(dark))

	if a.svc == nil {
		a.viewUnlock(c)
		c.After(500 * time.Millisecond)
		return
	}
	if a.takePendingAutoConnect() {
		a.connect()
	}
	a.viewMain(c)
	c.After(750 * time.Millisecond)
}

// ---------------------------------------------------------------------------
// Unlock / create vault
// ---------------------------------------------------------------------------

func (a *App) viewUnlock(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Center().Padding(24).Children(func() {
		ui.Column(c).WidthPercent(100).MaxWidth(440).Padding(26).Radius(14).Background(t.Surface).Border(1, t.Border).
			Shadow(0, 8, 24, 0, softShadow(t)).Children(func() {
			ui.Row(c).Gap(11).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(36, 36).Radius(9).Background(t.Accent).Center().Children(func() {
					ui.Icon(c, iconShieldCheck).FontSize(20).TextColor(t.AccentText)
				})
				ui.Column(c).Gap(0).Children(func() {
					ui.Text(c, "OpenVPN Desktop").FontSize(16).FontWeight(700).TextColor(t.Text).SingleLine()
					ui.Text(c, "Private VPN client").FontSize(11.5).TextColor(t.TextMuted).SingleLine()
				})
			})
			ui.Box(c).Height(22)
			switch {
			case a.recoveryKey != "":
				a.viewRecoveryKey(c)
			case a.recoveryOpened != nil:
				a.viewNewPassword(c)
			case a.recoveryMode:
				a.viewRecoveryEntry(c)
			default:
				a.viewPasswordForm(c)
			}
			if a.resetOpen {
				open := true
				res := ui.AlertDialog(c, &open, "Reset vault?",
					"A new vault will be created. The current encrypted vault is saved on this computer as a locked backup, but its profiles, credentials and settings cannot be recovered without the old master password.",
					"Cancel", "Back up and reset")
				if res == 1 {
					a.resetVault()
				} else if res != -1 {
					a.resetOpen = false
				}
			}
		})
	})
}

func (a *App) viewPasswordForm(c *ui.Context) {
	t := c.Theme()
	action := "Unlock vault"
	title := "Welcome back"
	subtitle := "Enter your master password to unlock your saved profiles and settings."
	if a.creating {
		action = "Create vault"
		title = "Create your vault"
		subtitle = "Choose a master password. It encrypts every profile and credential on this computer."
	}
	ui.Text(c, title).FontSize(20).FontWeight(700).TextColor(t.Text).LineHeight(1.2).SingleLine()
	ui.Box(c).Height(4)
	ui.Text(c, subtitle).FontSize(12.5).TextColor(t.TextMuted).Wrap()
	ui.Box(c).Height(18)

	ui.Text(c, "Password").FontSize(12).FontWeight(600).TextColor(t.Text).Padding(0, 1).SingleLine()
	first := ui.TextInput(c, &a.password).Password().Label("Master password").WidthPercent(100).Padding(9, 11).Radius(8).Border(1, t.Border)
	submit := first.Submitted()
	if a.creating {
		ui.Box(c).Height(12)
		ui.Text(c, "Confirm password").FontSize(12).FontWeight(600).TextColor(t.Text).Padding(0, 1).SingleLine()
		second := ui.TextInput(c, &a.confirm).Password().Label("Confirm master password").WidthPercent(100).Padding(9, 11).Radius(8).Border(1, t.Border)
		submit = submit || second.Submitted()
	}
	a.unlockMessages(c)
	a.rememberOption(c)
	ui.Box(c).Height(18)
	if ui.PrimaryButton(c, action).WidthPercent(100).Padding(10, 14).Radius(8).Clicked() || submit {
		a.submitUnlock()
	}
	ui.Box(c).Height(14)
	ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
		ui.Icon(c, iconInfo).FontSize(14).TextColor(t.TextMuted).Margin(1, 0, 0, 0)
		ui.Text(c, "Protected with AES-256-GCM and an Argon2id key. Save the recovery key shown at creation to get back in if you forget the password.").
			FontSize(11).TextColor(t.TextMuted).Wrap().Grow(1)
	})
	if !a.creating {
		ui.Box(c).Height(14)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			if a.secondaryButton(c, iconKey, "Use recovery key instead").Clicked() {
				a.startRecovery()
			}
			if ui.Button(c, "Reset vault").TextColor(t.Danger).Padding(7, 12).Radius(8).Clicked() {
				a.resetOpen = true
				a.unlockError = ""
			}
		})
		ui.Box(c).Height(8)
		ui.Text(c, "Vault: "+a.vaultPath).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
	}
}

func (a *App) viewRecoveryEntry(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, "Unlock with recovery key").FontSize(20).FontWeight(700).TextColor(t.Text).LineHeight(1.2).SingleLine()
	ui.Box(c).Height(4)
	ui.Text(c, "Enter the recovery key you saved when you created this vault. You will choose a new master password next.").
		FontSize(12.5).TextColor(t.TextMuted).Wrap()
	ui.Box(c).Height(18)
	ui.Text(c, "Saved recovery key").FontSize(12).FontWeight(600).TextColor(t.Text).Padding(0, 1).SingleLine()
	input := ui.TextInput(c, &a.recoveryInput).Label("Recovery key").Placeholder("XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX").
		WidthPercent(100).Padding(9, 11).Radius(8).Border(1, t.Border)
	submit := input.Submitted()
	a.unlockMessages(c)
	ui.Box(c).Height(18)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		if ui.PrimaryButton(c, "Unlock with key").Padding(10, 14).Radius(8).Clicked() || submit {
			a.submitRecoveryKey()
		}
		if a.secondaryButton(c, nil, "Back").Clicked() {
			a.cancelRecovery()
		}
	})
	ui.Box(c).Height(14)
	ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
		ui.Icon(c, iconInfo).FontSize(14).TextColor(t.TextMuted).Margin(1, 0, 0, 0)
		ui.Text(c, "Recovery keys are only available for vaults created after this feature was added. Older vaults can be backed up and reset instead.").
			FontSize(11).TextColor(t.TextMuted).Wrap().Grow(1)
	})
}

func (a *App) viewNewPassword(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, "Set a new master password").FontSize(20).FontWeight(700).TextColor(t.Text).LineHeight(1.2).SingleLine()
	ui.Box(c).Height(4)
	ui.Text(c, "Your recovery key worked. Choose a new master password for this vault.").
		FontSize(12.5).TextColor(t.TextMuted).Wrap()
	ui.Box(c).Height(18)
	ui.Text(c, "New password").FontSize(12).FontWeight(600).TextColor(t.Text).Padding(0, 1).SingleLine()
	first := ui.TextInput(c, &a.password).Password().Label("New master password").WidthPercent(100).Padding(9, 11).Radius(8).Border(1, t.Border)
	submit := first.Submitted()
	ui.Box(c).Height(12)
	ui.Text(c, "Confirm password").FontSize(12).FontWeight(600).TextColor(t.Text).Padding(0, 1).SingleLine()
	second := ui.TextInput(c, &a.confirm).Password().Label("Confirm new master password").WidthPercent(100).Padding(9, 11).Radius(8).Border(1, t.Border)
	submit = submit || second.Submitted()
	a.unlockMessages(c)
	a.rememberOption(c)
	ui.Box(c).Height(18)
	if ui.PrimaryButton(c, "Set password and unlock").WidthPercent(100).Padding(10, 14).Radius(8).Clicked() || submit {
		a.submitNewPassword()
	}
	ui.Box(c).Height(12)
	ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
		ui.Icon(c, iconInfo).FontSize(14).TextColor(t.TextMuted).Margin(1, 0, 0, 0)
		ui.Text(c, "Your recovery key stays valid after this change. Store it separately from your password.").
			FontSize(11).TextColor(t.TextMuted).Wrap().Grow(1)
	})
	ui.Box(c).Height(10)
	ui.Row(c).Children(func() {
		if a.secondaryButton(c, nil, "Cancel").Clicked() {
			a.cancelRecovery()
		}
	})
}

func (a *App) rememberOption(c *ui.Context) {
	if !vault.RememberSupported() {
		return
	}
	t := c.Theme()
	ui.Box(c).Height(12)
	ui.Checkbox(c, &a.remember, "Remember on this device")
	ui.Text(c, "Stores the password in your system credential store so the app opens without asking. Anyone who can sign in as this user can then open the vault.").
		FontSize(11).TextColor(t.TextMuted).Wrap()
}

func (a *App) viewRecoveryKey(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, "Save your recovery key").FontSize(20).FontWeight(700).TextColor(t.Text).LineHeight(1.2).SingleLine()
	ui.Box(c).Height(4)
	ui.Text(c, "If you forget your master password, this key is the only way back into your vault.").
		FontSize(12.5).TextColor(t.TextMuted).Wrap()
	ui.Box(c).Height(14)
	ui.Column(c).WidthPercent(100).Padding(10).Radius(8).Background(t.Warning.Alpha(0.08)).Border(1, t.Warning.Alpha(0.30)).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
			ui.Icon(c, iconAlert).FontSize(15).TextColor(t.Warning).Margin(1, 0, 0, 0)
			ui.Text(c, "Shown once. Store it in a password manager or write it down somewhere safe.").
				FontSize(12).TextColor(t.Text).Wrap().Grow(1)
		})
	})
	ui.Box(c).Height(12)
	ui.Column(c).WidthPercent(100).Padding(12).Radius(8).Background(t.Background).Border(1, t.Border).Gap(4).Children(func() {
		ui.Text(c, "Recovery key").FontSize(11).FontWeight(600).TextColor(t.TextMuted).SingleLine()
		ui.Text(c, a.recoveryKey).Font(fontMono).FontSize(14).FontWeight(600).TextColor(t.Text).Wrap().Selectable()
	})
	a.unlockMessages(c)
	ui.Box(c).Height(14)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		if a.secondaryButton(c, iconCopy, "Copy key").Clicked() {
			c.WriteClipboard(a.recoveryKey)
			a.unlockNotice = "Recovery key copied to the clipboard."
		}
		if ui.PrimaryButton(c, "I saved it — continue").Padding(10, 14).Radius(8).Clicked() {
			a.finishVaultSetup()
		}
	})
	ui.Box(c).Height(12)
	ui.Text(c, "You will not be able to view this key again after continuing. The vault password alone still unlocks the vault.").
		FontSize(11).TextColor(t.TextMuted).Wrap()
}

func (a *App) unlockMessages(c *ui.Context) {
	t := c.Theme()
	if a.unlockError != "" {
		ui.Box(c).Height(10)
		ui.Row(c).Gap(7).AlignItems(ui.Start).Children(func() {
			ui.Icon(c, iconAlert).FontSize(14).TextColor(t.Danger).Margin(1, 0, 0, 0)
			ui.Text(c, a.unlockError).TextColor(t.Danger).FontSize(12).Wrap().Grow(1)
		})
	}
	if a.unlockNotice != "" {
		ui.Box(c).Height(10)
		ui.Row(c).Gap(7).AlignItems(ui.Start).Children(func() {
			ui.Icon(c, iconInfo).FontSize(14).TextColor(t.TextMuted).Margin(1, 0, 0, 0)
			ui.Text(c, a.unlockNotice).TextColor(t.TextMuted).FontSize(11.5).Wrap().Grow(1)
		})
	}
}

// ---------------------------------------------------------------------------
// Main shell: navigation rail + page
// ---------------------------------------------------------------------------

func (a *App) viewMain(c *ui.Context) {
	snap := a.svc.Snapshot()
	profiles := a.svc.Profiles()
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		a.rail(c, snap, len(profiles))
		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			a.pageHeader(c)
			switch a.tab {
			case 0:
				ui.Scroll(c).Grow(1).Children(func() {
					a.page(c, func() { a.home(c, snap) })
				})
			case 1:
				ui.Scroll(c).Grow(1).Children(func() {
					a.page(c, func() { a.profiles(c, profiles, snap) })
				})
			case 2:
				a.logs(c)
			case 3:
				ui.Scroll(c).Grow(1).Children(func() {
					a.page(c, func() { a.settings(c) })
				})
			}
			if msg := a.activeToast(); msg != "" {
				a.toastBar(c, msg)
			}
		})
	})
}

func (a *App) page(c *ui.Context, body func()) {
	ui.Row(c).WidthPercent(100).Justify(ui.Center).Children(func() {
		ui.Column(c).WidthPercent(100).MaxWidth(contentWidth).Padding(2, 28, 28, 28).Gap(16).Children(body)
	})
}

func (a *App) rail(c *ui.Context, snap model.Snapshot, profileCount int) {
	t := c.Theme()
	ui.Column(c).Width(railWidth).Shrink(0).Background(t.Surface).Padding(12, 14).Gap(2).
		DrawOver(func(p *ui.Painter, r ui.Rect) {
			p.Fill(ui.Rect{X: r.X + r.W - 1, Y: r.Y, W: 1, H: r.H}, t.Border, 0)
		}).Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(6, 8).Children(func() {
			ui.Box(c).Size(32, 32).Radius(8).Background(t.Accent).Center().Shrink(0).Children(func() {
				ui.Icon(c, iconShieldCheck).FontSize(18).TextColor(t.AccentText)
			})
			ui.Text(c, "OpenVPN Desktop").FontSize(14).FontWeight(700).TextColor(t.Text).SingleLine()
		})
		ui.Box(c).Height(18)

		count := ""
		if profileCount > 0 {
			count = fmt.Sprint(profileCount)
		}
		a.railItem(c, 0, iconHome, "Home", "")
		a.railItem(c, 1, iconProfiles, "Profiles", count)
		a.railItem(c, 2, iconLogs, "Logs", "")
		a.railItem(c, 3, iconSettings, "Settings", "")
		ui.Spacer(c)

		ui.Column(c).WidthPercent(100).Padding(10, 10).Radius(8).Background(t.Background).Gap(3).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(7, 7).Radius(4).Background(stateColor(t, snap.State))
				ui.Text(c, snap.State.Label()).FontSize(12).FontWeight(600).TextColor(t.Text).SingleLine().Grow(1)
			})
			name := snap.ProfileName
			if strings.TrimSpace(name) == "" {
				name = "No profile selected"
			}
			ui.Text(c, name).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		})
		ui.Box(c).Height(8)
		ui.Text(c, "Version "+mygo.App.Version()).FontSize(10.5).TextColor(t.TextMuted).Padding(6, 4)
	})
}

func (a *App) railItem(c *ui.Context, idx int, icon *ui.SVG, label, badge string) {
	t := c.Theme()
	selected := a.tab == idx
	b := ui.ButtonBase(c).WidthPercent(100).Padding(8, 9).Radius(8).Gap(10).AlignItems(ui.Center)
	var color ui.Color
	if selected {
		b.Background(t.Accent.Alpha(0.10))
		color = t.Accent
	} else {
		color = t.TextMuted
		if b.Hovered() {
			b.Background(t.SurfaceHover)
			color = t.Text
		}
	}
	b.Children(func() {
		ui.Icon(c, icon).FontSize(16).TextColor(color)
		ui.Text(c, label).Grow(1).FontSize(13).FontWeight(600).TextColor(color).SingleLine()
		if badge != "" {
			ui.Text(c, badge).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
		}
	})
	if b.Clicked() {
		a.tab = idx
	}
}

func (a *App) pageHeader(c *ui.Context) {
	t := c.Theme()
	title := "Connection"
	switch a.tab {
	case 1:
		title = "Profiles"
	case 2:
		title = "Logs"
	case 3:
		title = "Settings"
	}
	ui.Row(c).WidthPercent(100).Padding(18, 28, 8, 28).Gap(16).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(22).FontWeight(700).TextColor(t.Text).Grow(1).SingleLine()
		switch a.tab {
		case 1:
			if a.iconButton(c, iconPlus, "Import .ovpn", true).Clicked() {
				a.openImportDialog()
			}
		case 3:
			if a.iconButton(c, iconCheck, "Save settings", true).Clicked() {
				a.saveSettings()
			}
		}
	})
}

// iconButton builds a button with a leading icon. The visible label is the
// button's accessible name.
func (a *App) iconButton(c *ui.Context, icon *ui.SVG, label string, primary bool) ui.Element {
	var b ui.Element
	if primary {
		b = ui.PrimaryButton(c, "")
	} else {
		b = ui.Button(c, "")
	}
	b.Padding(8, 13).Radius(8).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icon).FontSize(14)
		ui.Text(c, label).FontSize(12.5).FontWeight(600).SingleLine()
	})
	return b
}

func (a *App) secondaryButton(c *ui.Context, icon *ui.SVG, label string) ui.Element {
	b := ui.Button(c, "")
	b.Padding(7, 12).Radius(8).Gap(6).AlignItems(ui.Center).Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(14).TextColor(c.Theme().TextMuted)
		}
		ui.Text(c, label).FontSize(12.5).SingleLine()
	})
	return b
}

func (a *App) toastBar(c *ui.Context, msg string) {
	t := c.Theme()
	ui.Row(c).WidthPercent(100).Padding(0, 28, 16, 28).Justify(ui.Center).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Padding(9, 14).Radius(10).Background(t.Inverse).MaxWidth(620).Children(func() {
			ui.Icon(c, iconInfo).FontSize(14).TextColor(t.InverseText)
			ui.Text(c, msg).FontSize(12.5).TextColor(t.InverseText).Wrap()
		})
	})
}

// ---------------------------------------------------------------------------
// Home
// ---------------------------------------------------------------------------

func (a *App) home(c *ui.Context, snap model.Snapshot) {
	if snap.PausedForPortal {
		t := c.Theme()
		ui.Column(c).WidthPercent(100).Padding(12, 14).Gap(4).Background(t.Warning.Alpha(0.10)).Border(1, t.Warning.Alpha(0.35)).Radius(10).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, iconWifi).FontSize(15).TextColor(t.Warning)
				ui.Text(c, "VPN paused for captive-portal sign-in").FontWeight(700).TextColor(t.Warning).FontSize(13)
			})
			ui.Text(c, "The tunnel is down while you sign in. Traffic is not protected. Finish signing in, then reconnect.").
				FontSize(12).TextColor(t.Text).Wrap()
		})
	}
	a.statusCard(c, snap)
	a.statsStrip(c, snap)
	ui.Row(c).WidthPercent(100).Gap(14).Wrap().AlignItems(ui.Stretch).Children(func() {
		a.portalCard(c)
		a.publicIPCard(c)
	})
	a.warningsCard(c)
	a.detailsCard(c, snap)
}

func heroCopy(snap model.Snapshot) (headline, sub string) {
	switch snap.State {
	case model.StateConnected:
		return "You're protected", "Your traffic is encrypted and flowing through the tunnel."
	case model.StatePreparing:
		return "Preparing…", "Getting the tunnel ready. This only takes a moment."
	case model.StateConnecting:
		return "Connecting…", "Setting up a private tunnel to your VPN server."
	case model.StateReconnecting:
		return "Reconnecting…", "The connection dropped. Restoring your tunnel now."
	case model.StateDisconnecting:
		return "Disconnecting…", "Closing the tunnel and returning to your normal network."
	case model.StateAuthFailed:
		msg := strings.TrimSpace(snap.Error)
		if msg == "" {
			msg = "The server rejected your sign-in details. Check them, then try again."
		}
		return "Sign-in failed", msg
	case model.StateError:
		msg := strings.TrimSpace(snap.Error)
		if msg == "" {
			msg = "The VPN couldn't connect. Try again, or check the notices below."
		}
		return "Connection needs attention", msg
	default:
		return "Not connected", "Your traffic is using your normal network. Connect when you're ready."
	}
}

func (a *App) statusCard(c *ui.Context, snap model.Snapshot) {
	t := c.Theme()
	headline, sub := heroCopy(snap)
	ui.Column(c).WidthPercent(100).Padding(20).Radius(14).Background(t.Surface).Border(1, t.Border).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(8, 8).Radius(4).Background(stateColor(t, snap.State))
			ui.Text(c, snap.State.Label()).FontSize(12.5).FontWeight(700).TextColor(stateColor(t, snap.State)).SingleLine()
			if snap.ProfileName != "" {
				ui.Text(c, "· "+snap.ProfileName).FontSize(12.5).TextColor(t.TextMuted).SingleLine()
			}
		})
		ui.Box(c).Height(12)
		ui.Text(c, headline).FontSize(25).FontWeight(700).TextColor(t.Text).LineHeight(1.2).SingleLine()
		ui.Box(c).Height(4)
		ui.Text(c, sub).FontSize(13).TextColor(t.TextMuted).Wrap().MaxWidth(520)
		ui.Box(c).Height(18)
		ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
			a.statusAction(c, snap)
			if loc := profileLocation(snap); loc != "" {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, iconServer).FontSize(13).TextColor(t.TextMuted)
					ui.Text(c, loc).FontSize(12).TextColor(t.TextMuted).SingleLine()
				})
			}
		})
	})
}

func profileLocation(snap model.Snapshot) string {
	if label := snap.Details.ServerLabel(); label != "" {
		if snap.Details.Protocol != "" {
			return label + " · " + strings.ToUpper(snap.Details.Protocol)
		}
		return label
	}
	if snap.ProfileID != "" {
		return snap.ProfileName
	}
	return ""
}

func (a *App) statusAction(c *ui.Context, snap model.Snapshot) {
	label := "Connect"
	disconnect := false
	disabled := false
	switch snap.State {
	case model.StatePreparing, model.StateConnecting, model.StateConnected, model.StateReconnecting:
		label, disconnect = "Disconnect", true
	case model.StateDisconnecting:
		label, disconnect, disabled = "Disconnecting…", true, true
	case model.StateAuthFailed, model.StateError:
		label = "Try again"
	default:
		disabled = snap.IsBusy()
	}
	var b ui.Element
	if disconnect {
		b = ui.Button(c, label)
	} else {
		b = ui.PrimaryButton(c, label)
	}
	b.Padding(9, 18).Radius(8).Disabled(disabled)
	if b.Clicked() && !disabled {
		if disconnect {
			a.disconnect()
		} else {
			a.connect()
		}
	}
}

func (a *App) statsStrip(c *ui.Context, snap model.Snapshot) {
	ui.Row(c).WidthPercent(100).Gap(12).Children(func() {
		a.statTile(c, "Connected time", formatDuration(snap.Duration(time.Now())))
		a.statTile(c, "Download", formatBytes(snap.Stats.BytesIn))
		a.statTile(c, "Upload", formatBytes(snap.Stats.BytesOut))
		a.statTile(c, "Tunnel IP", orDash(firstNonEmpty(snap.Details.VPNIP4, snap.Details.VPNIP6)))
	})
}

func (a *App) statTile(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Padding(12, 12).Radius(10).Background(t.Surface).Border(1, t.Border).Gap(4).Children(func() {
		ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		ui.Text(c, value).FontSize(16).FontWeight(700).TextColor(t.Text).FontFeatures("tnum").SingleLine().Tooltip(value)
	})
}

type panelOpts struct {
	title    string
	subtitle string
	grow     bool
	minWidth float32
}

func (a *App) panel(c *ui.Context, o panelOpts, body func()) {
	t := c.Theme()
	e := ui.Column(c).Padding(16).Radius(12).Background(t.Surface).Border(1, t.Border).Gap(10)
	if o.grow {
		e.Grow(1)
	}
	if o.minWidth > 0 {
		e.MinWidth(o.minWidth)
	}
	e.Children(func() {
		if o.title != "" {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, o.title).FontSize(14).FontWeight(700).TextColor(t.Text).SingleLine()
				if o.subtitle != "" {
					ui.Text(c, o.subtitle).FontSize(11.5).TextColor(t.TextMuted).Wrap()
				}
			})
		}
		body()
	})
}

func (a *App) portalCard(c *ui.Context) {
	t := c.Theme()
	portal := a.svc.Portal()
	snap := a.svc.Snapshot()
	a.panel(c, panelOpts{title: "Network / captive portal", grow: true, minWidth: 290}, func() {
		switch portal.Status {
		case model.PortalChecking:
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Checking this network…").FontSize(12.5).TextColor(t.TextMuted)
			})
		case model.PortalInternet:
			ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
				ui.Icon(c, iconCheck).FontSize(15).TextColor(t.Success).Margin(1, 0, 0, 0)
				ui.Text(c, "Internet is reachable — no sign-in page is intercepting traffic.").FontSize(12.5).TextColor(t.Text).Wrap().Grow(1)
			})
		case model.PortalDetected:
			ui.Column(c).Gap(3).Children(func() {
				ui.Text(c, "A sign-in page is blocking this network.").FontSize(12.5).FontWeight(600).TextColor(t.Warning).Wrap()
				if portal.URL != "" {
					ui.Text(c, portal.URL).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
				}
			})
		case model.PortalOffline:
			ui.Text(c, "Network check failed: "+orDash(portal.Error)).FontSize(12.5).TextColor(t.Warning).Wrap()
		default:
			ui.Text(c, "Check whether this network needs a browser sign-in page before the VPN can connect.").
				FontSize(12.5).TextColor(t.TextMuted).Wrap()
		}
		ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if a.secondaryButton(c, nil, "Check network").Clicked() {
				a.checkPortal()
			}
			if portal.Status == model.PortalDetected && portal.URL != "" {
				if ui.Button(c, "Open sign-in page").Padding(8, 13).Radius(8).Clicked() {
					a.openPortal(portal.URL)
				}
			}
			if !snap.PausedForPortal && snap.State.IsActive() && portal.Status == model.PortalDetected {
				if ui.PrimaryButton(c, "Pause VPN and sign in").Padding(8, 14).Radius(8).Clicked() {
					a.pauseForPortal()
				}
			}
			if snap.PausedForPortal {
				if portal.URL != "" {
					if ui.Button(c, "Open sign-in page").Padding(8, 13).Radius(8).Clicked() {
						a.openPortal(portal.URL)
					}
				}
				if ui.PrimaryButton(c, "I signed in — reconnect").Padding(8, 14).Radius(8).Clicked() {
					a.resumeForPortal()
				}
			}
		})
	})
}

func (a *App) publicIPCard(c *ui.Context) {
	t := c.Theme()
	state := a.svc.PublicIP()
	a.panel(c, panelOpts{title: "Public IP address", grow: true, minWidth: 250}, func() {
		switch {
		case state.Loading:
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c)
				ui.Text(c, "Checking…").FontSize(12.5).TextColor(t.TextMuted)
			})
		case state.Error != "":
			ui.Text(c, state.Error).FontSize(12.5).TextColor(t.Danger).Wrap()
		case state.IP != "":
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, state.IP).FontSize(19).FontWeight(700).TextColor(t.Text).FontFeatures("tnum").SingleLine().Selectable()
				via := "from a direct connection"
				if state.ThroughTunnel {
					via = "through the tunnel"
				}
				ui.Text(c, fmt.Sprintf("Checked %s %s.", state.CheckedAt.Format("15:04:05"), via)).
					FontSize(11.5).TextColor(t.TextMuted).Wrap()
			})
		default:
			ui.Text(c, "Not checked yet. The app contacts the configured public-IP service only when you ask.").
				FontSize(12.5).TextColor(t.TextMuted).Wrap()
		}
		ui.Row(c).Children(func() {
			if a.secondaryButton(c, nil, "Check now").Clicked() {
				a.checkIP()
			}
		})
	})
}

func (a *App) warningsCard(c *ui.Context) {
	t := c.Theme()
	warnings := profile.RuntimeWarnings(a.svc.Settings())
	if !a.helper.Available {
		warnings = append([]string{"The privileged helper is not ready. " + a.helper.Detail}, warnings...)
	}
	if a.helper.VersionMismatch {
		warnings = append([]string{fmt.Sprintf("The installed privileged helper is version %s, but this app is %s. Update it in Settings.",
			a.helper.InstalledVersion, mygo.App.Version())}, warnings...)
	}
	if len(warnings) == 0 {
		return
	}
	ui.Column(c).WidthPercent(100).Padding(14).Radius(10).Background(t.Warning.Alpha(0.08)).
		Border(1, t.Warning.Alpha(0.30)).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, iconAlert).FontSize(15).TextColor(t.Warning)
			ui.Text(c, "Security notices").FontSize(13.5).FontWeight(700).TextColor(t.Text)
		})
		ui.Column(c).Gap(5).Children(func() {
			for _, w := range warnings {
				ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
					ui.Box(c).Size(4, 4).Radius(2).Background(t.Warning).Margin(6, 0, 0, 0).Shrink(0)
					ui.Text(c, w).FontSize(12).TextColor(t.Text).Wrap().Grow(1)
				})
			}
		})
		if (!a.helper.Available && a.helper.InstallAvailable) || (a.helper.VersionMismatch && a.helper.InstallAvailable) {
			ui.Row(c).Gap(10).Wrap().AlignItems(ui.Center).Children(func() {
				if ui.PrimaryButton(c, "Install privileged helper").Padding(8, 14).Radius(8).Clicked() {
					a.InstallHelper()
				}
				ui.Text(c, "One administrator prompt; the app rechecks without restarting.").
					FontSize(11).TextColor(t.TextMuted)
			})
		}
		if a.helperError != "" {
			ui.Text(c, a.helperError).FontSize(11.5).TextColor(t.Danger).Wrap()
		}
	})
}

func (a *App) detailsCard(c *ui.Context, snap model.Snapshot) {
	a.panel(c, panelOpts{title: "Connection details",
		subtitle: "Counters come from OpenVPN's management interface and reset when the tunnel reconnects."}, func() {
		dns := orDash(snap.Details.DNSServers)
		if snap.DNSFallbackUsed {
			dns += " (fallback)"
		}
		ui.Row(c).WidthPercent(100).Gap(22).Wrap().AlignItems(ui.Start).Children(func() {
			ui.Column(c).Grow(1).MinWidth(220).Gap(0).Children(func() {
				a.detailRow(c, "Profile", orDash(snap.ProfileName))
				a.detailRow(c, "Server", orDash(snap.Details.ServerLabel()))
				a.detailRow(c, "Protocol", orDash(snap.Details.Protocol))
				a.detailRow(c, "Tunnel IP", orDash(firstNonEmpty(snap.Details.VPNIP4, snap.Details.VPNIP6)))
			})
			ui.Column(c).Grow(1).MinWidth(220).Gap(0).Children(func() {
				a.detailRow(c, "TUN device", orDash(snap.Details.TunName))
				a.detailRow(c, "DNS", dns)
				a.detailRow(c, "MTU", orDash(snap.Details.MTU))
				if snap.KillSwitch {
					a.detailRow(c, "Kill switch", "On")
				}
			})
		})
	})
}

func (a *App) detailRow(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).WidthPercent(100).Gap(10).Padding(5, 0).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Width(96).Shrink(0)
		ui.Text(c, value).FontSize(12.5).TextColor(t.Text).Wrap().Grow(1).Selectable()
	})
}

// ---------------------------------------------------------------------------
// Profiles
// ---------------------------------------------------------------------------

func (a *App) profiles(c *ui.Context, profiles []model.ProfileSummary, snap model.Snapshot) {
	if len(profiles) == 0 {
		a.emptyProfilesCard(c)
	}
	for _, p := range profiles {
		a.profileCard(c, p, p.ID == snap.ProfileID)
	}
	if a.editProfile != "" {
		a.credentialsCard(c)
	}
	if len(a.importOutcomes) > 0 {
		a.importCard(c)
	}

	if a.confirmDeleteOpen {
		open := true
		res := ui.AlertDialog(c, &open, "Delete profile?",
			fmt.Sprintf("Delete “%s” and its saved credentials? This cannot be undone.", a.confirmDeleteName),
			"Cancel", "Delete")
		if res == 1 {
			a.deleteProfile(a.confirmDeleteID, a.confirmDeleteName)
			a.confirmDeleteOpen = false
		} else if res != -1 {
			a.confirmDeleteOpen = false
		}
	}
}

func (a *App) emptyProfilesCard(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).WidthPercent(100).Padding(22).Radius(14).Background(t.Surface).Border(1, t.Border).Gap(10).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(40, 40).Radius(10).Background(t.Accent.Alpha(0.10)).Center().Shrink(0).Children(func() {
				ui.Icon(c, iconShield).FontSize(20).TextColor(t.Accent)
			})
			ui.Text(c, "No profiles yet.").FontSize(19).FontWeight(700).TextColor(t.Text).SingleLine()
		})
		ui.Text(c, "Import a .ovpn file from your VPN provider. If it references certificates or keys, select them in the same dialog — the app inlines them and stores the result encrypted in your vault.").
			FontSize(12.5).TextColor(t.TextMuted).Wrap().MaxWidth(600)
		ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
			if a.iconButton(c, iconPlus, "Import profile", true).Clicked() {
				a.openImportDialog()
			}
			ui.Text(c, "Nothing is uploaded anywhere. Profiles stay on this computer.").FontSize(11.5).TextColor(t.TextMuted)
		})
	})
}

func (a *App) profileCard(c *ui.Context, p model.ProfileSummary, selected bool) {
	t := c.Theme()
	border := t.Border
	if selected {
		border = t.Accent
	}
	ui.Column(c).WidthPercent(100).Padding(14, 16).Gap(8).Background(t.Surface).Border(1, border).Radius(12).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			avatar := p.Emoji
			if strings.TrimSpace(avatar) == "" {
				avatar = "◈"
			}
			ui.Box(c).Size(40, 40).Radius(10).Background(t.Background).Border(1, t.Border).Center().Shrink(0).Children(func() {
				ui.Text(c, avatar).FontSize(19)
			})
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, p.Name).FontSize(14.5).FontWeight(700).TextColor(t.Text).SingleLine()
					if selected {
						ui.Text(c, "Selected").FontSize(11).FontWeight(600).TextColor(t.Accent)
					}
				})
				meta := strings.Join(nonEmpty(p.Metadata.DisplayServer(), p.Metadata.ProtocolLabel()), " · ")
				if meta == "" {
					meta = "Server details not found in profile"
				}
				ui.Text(c, meta).FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
			ui.Row(c).Gap(6).Shrink(0).Children(func() {
				if !selected {
					if ui.Button(c, "Use").Padding(6, 11).Radius(8).Clicked() {
						if err := a.svc.SelectProfile(p.ID); err == nil {
							a.editProfile = p.ID
							a.loadCredentials(p.ID)
						}
					}
				}
				if ui.Button(c, "Credentials").Padding(6, 11).Radius(8).Clicked() {
					a.editProfile = p.ID
					a.loadCredentials(p.ID)
				}
				if ui.Button(c, "Delete").Padding(6, 11).Radius(8).TextColor(t.Danger).Clicked() {
					a.confirmDeleteOpen = true
					a.confirmDeleteID = p.ID
					a.confirmDeleteName = p.Name
				}
			})
		})
		ui.Text(c, signInLine(p.Metadata)).FontSize(12).TextColor(t.TextMuted).Wrap()
		if p.Warning != "" {
			ui.Column(c).WidthPercent(100).Padding(9, 10).Radius(8).Background(t.Warning.Alpha(0.08)).Gap(2).Children(func() {
				ui.Text(c, "Cleaned up automatically when imported:").FontSize(11).FontWeight(700).TextColor(t.Warning)
				ui.Text(c, p.Warning).FontSize(11.5).TextColor(t.Text).Wrap()
			})
		}
	})
}

func (a *App) credentialsCard(c *ui.Context) {
	t := c.Theme()
	p, ok := a.svc.Profile(a.editProfile)
	if !ok {
		return
	}
	md := p.Summary.Metadata
	a.panel(c, panelOpts{title: "Sign-in details — " + p.Summary.Name,
		subtitle: "Saved inside your encrypted vault on this computer."}, func() {
		if md.NeedsPassword {
			ui.Text(c, "Your VPN provider gave you an account. Type those details here once; they are stored encrypted.").
				FontSize(12.5).TextColor(t.TextMuted).Wrap()
		} else {
			ui.Text(c, "This profile authenticates with certificates, so no username or password is needed. "+
				"The certificates are already inside the profile.").FontSize(12.5).TextColor(t.TextMuted).Wrap()
		}
		ui.Row(c).Gap(14).Wrap().AlignItems(ui.Start).Children(func() {
			if md.NeedsPassword {
				a.field(c, "Username", "The account name from your provider.", func() {
					ui.TextInput(c, &a.credUsername).Label("Username").Width(250)
				})
				a.field(c, "Password", "Kept encrypted; used only while connecting.", func() {
					ui.TextInput(c, &a.credPassword).Password().Label("Password").Width(250)
				})
			}
			if md.PrivateKeyNeed {
				a.field(c, "Key password", "Your provider encrypted the certificate file; this is its password.", func() {
					ui.TextInput(c, &a.credKeyPass).Password().Label("Key password").Width(250)
				})
			}
		})
		if md.StaticChallenge != "" {
			ui.Column(c).WidthPercent(100).Padding(10).Radius(8).Background(t.Warning.Alpha(0.08)).Gap(6).Children(func() {
				ui.Text(c, "Your provider also asks for: "+md.StaticChallenge).FontSize(12).TextColor(t.Warning).Wrap()
				a.field(c, "Answer", "Asked once per connection; not saved.", func() {
					ui.TextInput(c, &a.credResponse).Password().Label("Answer").Width(320)
				})
			})
		}
		ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if a.iconButton(c, iconCheck, "Save", true).Clicked() {
				a.saveCredentials()
			}
			if ui.Button(c, "Save and connect").Padding(8, 13).Radius(8).Clicked() {
				a.saveCredentials()
				if err := a.svc.SelectProfile(p.Summary.ID); err != nil {
					a.setToast(err.Error())
				} else {
					a.connect()
				}
			}
			ui.Text(c, "Blank fields are not saved.").FontSize(11.5).TextColor(t.TextMuted)
		})
	})
}

// field puts a visible label above an input. TextInput's Label() is only an
// accessibility name, so a bare input leaves the user guessing.
func (a *App) field(c *ui.Context, label, hint string, input func()) {
	t := c.Theme()
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, label).FontSize(12).FontWeight(600).TextColor(t.Text)
		input()
		if hint != "" {
			ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).Wrap()
		}
	})
}

// signInLine explains, in plain words, what the user has to supply. The
// imported profile is otherwise a wall of OpenVPN vocabulary.
func signInLine(md model.ProfileMetadata) string {
	switch {
	case md.StaticChallenge != "":
		return "Signs in with a username, a password and a one-time answer."
	case md.NeedsPassword:
		return "Signs in with a username and password from your provider."
	case md.PrivateKeyNeed:
		return "Uses a certificate; its file needs a password."
	default:
		return "Uses certificates only: nothing to type in."
	}
}

func (a *App) importCard(c *ui.Context) {
	t := c.Theme()
	a.panel(c, panelOpts{title: "Last import"}, func() {
		for _, o := range a.importOutcomes {
			ui.Row(c).Gap(8).AlignItems(ui.Start).Children(func() {
				switch {
				case o.Error != "":
					ui.Icon(c, iconAlert).FontSize(15).TextColor(t.Danger)
					ui.Text(c, o.FileName+": "+o.Error).FontSize(12.5).TextColor(t.Danger).Wrap().Grow(1)
				case o.AlreadyImported:
					ui.Icon(c, iconInfo).FontSize(15).TextColor(t.TextMuted)
					ui.Text(c, o.FileName+" was already imported.").FontSize(12.5).TextColor(t.TextMuted).Wrap().Grow(1)
				default:
					ui.Icon(c, iconCheck).FontSize(15).TextColor(t.Success)
					ui.Text(c, o.FileName).FontSize(12.5).TextColor(t.Success).Wrap().Grow(1)
				}
			})
			if o.Warning != "" {
				ui.Text(c, o.Warning).FontSize(11.5).TextColor(t.Warning).Wrap()
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Logs
// ---------------------------------------------------------------------------

func (a *App) logs(c *ui.Context) {
	t := c.Theme()
	logs := a.filteredLogs()
	ui.Row(c).WidthPercent(100).Justify(ui.Center).Children(func() {
		ui.Column(c).WidthPercent(100).MaxWidth(contentWidth).Grow(1).Padding(2, 28, 24, 28).Gap(12).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				ui.SearchField(c, &a.logFilter).Label("Filter logs").Width(300)
				ui.Text(c, fmt.Sprintf("%d entries", len(logs))).FontSize(11.5).TextColor(t.TextMuted)
				ui.Spacer(c)
				if a.secondaryButton(c, iconCopy, "Copy all").Clicked() {
					var b strings.Builder
					for _, e := range logs {
						b.WriteString(e.Time.Format("15:04:05") + " [" + string(e.Level) + "] " + e.Message + "\n")
					}
					c.WriteClipboard(b.String())
					a.setToast("Copied " + fmt.Sprint(len(logs)) + " log lines.")
				}
				if a.secondaryButton(c, nil, "Clear").Clicked() {
					a.svc.ClearLogs()
				}
			})
			box := ui.Column(c).WidthPercent(100).Grow(1).MinHeight(180).Padding(8, 10).Radius(12).
				Background(t.Surface).Border(1, t.Border)
			box.Children(func() {
				if len(logs) == 0 {
					ui.Column(c).Grow(1).Center().Gap(8).Children(func() {
						ui.Icon(c, iconLogs).FontSize(24).TextColor(t.TextMuted)
						ui.Text(c, "No log entries yet.").FontSize(13).FontWeight(600).TextColor(t.Text)
						ui.Text(c, "Connection activity will appear here. Logs stay in memory and are never written to disk.").
							FontSize(12).TextColor(t.TextMuted).Wrap()
					})
					return
				}
				a.logList.FollowEnd = strings.TrimSpace(a.logFilter) == ""
				ui.List(c, &a.logList, len(logs), func(i int) {
					e := logs[i]
					ui.Row(c).Gap(10).Padding(5, 6).AlignItems(ui.Start).Children(func() {
						ui.Text(c, e.Time.Format("15:04:05")).Font(fontMono).FontSize(11).TextColor(t.TextMuted).Width(58).Shrink(0)
						ui.Text(c, levelName(e.Level)).Font(fontMono).FontSize(10.5).FontWeight(600).TextColor(levelColor(t, e.Level)).Width(42).Shrink(0)
						ui.Text(c, e.Message).Font(fontMono).FontSize(11.5).TextColor(t.Text).Wrap().Grow(1)
					})
				}).Grow(1).Label("Logs")
			})
		})
	})
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

func (a *App) settings(c *ui.Context) {
	t := c.Theme()
	if a.settingsError != "" {
		ui.Column(c).WidthPercent(100).Padding(10, 12).Radius(10).Background(t.Danger.Alpha(0.10)).Border(1, t.Danger.Alpha(0.35)).Children(func() {
			ui.Text(c, a.settingsError).FontSize(12.5).TextColor(t.Danger).Wrap()
		})
	}

	a.sectionLabel(c, "Privacy & security")

	a.settingsCard(c, "DNS leak protection", func() {
		ui.Row(c).Gap(11).AlignItems(ui.Start).Children(func() {
			ui.Switch(c, &a.requireDNS)
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "Require tunnel DNS").FontSize(13).FontWeight(600).TextColor(t.Text)
				ui.Text(c, "When the server pushes no usable resolver, stop the connection instead of using the underlying network's DNS. This is the fail-closed default.").
					FontSize(12).TextColor(t.TextMuted).Wrap()
			})
		})
		a.inputField(c, "Fallback DNS servers", "Comma separated, used through the tunnel.", func() ui.Element {
			return ui.TextInput(c, &a.fallbackDNS).Label("Fallback DNS servers (comma separated, used through the tunnel)").Width(440).MaxWidthPercent(100)
		})
		ui.Text(c, "Example: 1.1.1.1, 9.9.9.9, 2606:4700:4700::1111. IPv6 entries are dropped when the tunnel has no IPv6 address.").
			FontSize(11.5).TextColor(t.TextMuted).Wrap()
	})

	a.settingsCard(c, "Tunnel", func() {
		ui.Row(c).Gap(16).Wrap().AlignItems(ui.Start).Children(func() {
			a.selectField(c, "MTU override", &a.mtuMode, []string{"Automatic", "1500", "1400", "1280"}, 160)
			a.selectField(c, "Compression", &a.compression, []string{"Compatibility", "Strict"}, 180)
			a.selectField(c, "Data ciphers", &a.cipher, []string{"Profile default", "AEAD only"}, 180)
		})
		comp := settings.CompressionCompatibility
		if a.compression == "Strict" {
			comp = settings.CompressionStrict
		}
		ui.Text(c, profile.CompressionDescription(comp)).FontSize(11.5).TextColor(t.TextMuted).Wrap()
		ciph := settings.CipherProfile
		if a.cipher == "AEAD only" {
			ciph = settings.CipherAEADOnly
		}
		ui.Text(c, profile.CipherDescription(ciph)).FontSize(11.5).TextColor(t.TextMuted).Wrap()
	})

	a.settingsCard(c, "Kill switch and public IP", func() {
		if runtime.GOOS == "linux" {
			a.switchRow(c, &a.killSwitch, "Kill switch (nftables)",
				"Drop all traffic outside the tunnel except loopback, DHCP, IPv6 neighbour discovery and the VPN server. Off by default. If the app is force-killed while it is on, run `openvpn-desktop-helper cleanup` to restore networking.")
		} else {
			ui.Text(c, "The nftables kill switch is implemented for Linux only.").FontSize(12).TextColor(t.TextMuted).Wrap()
		}
		a.switchRow(c, &a.autoIP, "Check the public IP automatically after connecting", "")
		a.inputField(c, "Public-IP service URL", "", func() ui.Element {
			return ui.TextInput(c, &a.publicIPURL).Label("Public-IP service URL").Width(440).MaxWidthPercent(100)
		})
	})

	a.sectionLabel(c, "Network & routing")

	a.settingsCard(c, "Split tunneling (desktop)", func() {
		ui.Text(c, "Android selects apps; a desktop routes by network. Off routes everything through the tunnel.").
			FontSize(12).TextColor(t.TextMuted).Wrap()
		a.selectField(c, "Mode", &a.splitMode, []string{"All traffic", "Only these networks", "All except these networks"}, 270)
		a.inputField(c, "Networks (CIDR, comma separated)", "", func() ui.Element {
			return ui.TextInput(c, &a.splitCIDRs).Label("Networks (CIDR, comma separated)").Width(460).MaxWidthPercent(100)
		})
		ui.Text(c, "Example: 192.168.50.0/24, 10.20.0.0/16. “Only these” removes the default route; “All except these” routes the listed networks outside the tunnel.").
			FontSize(11.5).TextColor(t.TextMuted).Wrap()
		a.switchRow(c, &a.lanBypass, "Bypass the VPN for private LAN ranges", "")
	})

	a.settingsCard(c, "Per-app split tunneling (Linux)", func() {
		if !a.perAppSupported() {
			ui.Text(c, "Per-app split tunneling is implemented for Linux (cgroup v2 + nftables).").
				FontSize(12).TextColor(t.TextMuted).Wrap()
			return
		}
		ui.Text(c, "Route-based split tunneling above is independent; both policies can be active. Per-app rules need the privileged helper, cgroup v2, nftables and a non-VPN default route.").
			FontSize(11.5).TextColor(t.TextMuted).Wrap()
		a.selectField(c, "Per-app mode", &a.perAppMode, []string{"Off", "Only selected apps use the VPN", "Selected apps bypass the VPN"}, 320)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			ui.SearchField(c, &a.perAppFilter).Label("Filter applications").Width(260)
			if a.secondaryButton(c, iconRefresh, "Refresh running apps").Clicked() {
				a.refreshPerApps()
			}
			ui.Text(c, fmt.Sprintf("%d selected", len(a.selectedPerApps()))).FontSize(11.5).TextColor(t.TextMuted)
		})
		entries := a.filteredPerApps()
		if len(entries) == 0 {
			ui.Text(c, "No running applications match. Add an absolute executable path below.").
				FontSize(11.5).TextColor(t.TextMuted)
		} else {
			a.perAppList.FollowEnd = false
			ui.List(c, &a.perAppList, len(entries), func(i int) {
				entry := entries[i]
				ui.Row(c).Gap(8).Padding(3, 4).AlignItems(ui.Center).Children(func() {
					ui.Checkbox(c, &entry.Selected, entry.Name())
					ui.Text(c, entry.Path).FontSize(11).TextColor(t.TextMuted).SingleLine()
				})
			}).Height(220).Label("Applications")
		}
		ui.Row(c).Gap(8).AlignItems(ui.End).Wrap().Children(func() {
			a.inputField(c, "Add an executable path", "", func() ui.Element {
				return ui.TextInput(c, &a.perAppManual).Placeholder("/usr/bin/firefox").Label("Add an executable path").Width(320).MaxWidthPercent(100)
			})
			if ui.Button(c, "Add").Padding(8, 13).Radius(8).Clicked() {
				a.addPerAppPath()
			}
		})
		if a.perAppError != "" {
			ui.Text(c, a.perAppError).FontSize(11.5).TextColor(t.Danger).Wrap()
		}
		ui.Text(c, "DNS: the system resolver is kept on the VPN path so selected apps' system DNS does not leak to the ISP; apps using their own DoH/DoT follow the per-app rule. A newly started app is moved into its cgroup by a one-second monitor, so there is a short window. Scripts match their interpreter, not the script path.").
			FontSize(11.5).TextColor(t.TextMuted).Wrap()
	})

	a.settingsCard(c, "Captive portal", func() {
		a.switchRow(c, &a.autoPortalDetect, "Detect a captive portal automatically after a failed connection",
			"A plain-HTTP connectivity check is sent to the probe URL. A 204 means internet, a redirect or 200 means a portal; an offline result is shown without blocking the app.")
		a.inputField(c, "Connectivity probe URL (http or https)", "", func() ui.Element {
			return ui.TextInput(c, &a.portalProbeURL).Label("Connectivity probe URL (http or https)").Width(460).MaxWidthPercent(100)
		})
	})

	a.sectionLabel(c, "Application")

	a.settingsCard(c, "Appearance", func() {
		a.selectField(c, "Theme", &a.themeMode, []string{"System", "Light", "Dark"}, 180)
	})

	a.settingsCard(c, "Startup and system tray", func() {
		a.switchRow(c, &a.minimizeTray, "Keep running in the system tray when the window is closed",
			"The tray icon offers Show Window, Connect, Disconnect and Quit.")
		a.switchRow(c, &a.autoConnect, "Connect automatically after the vault is unlocked",
			"The master password is never stored. Start at login opens the app locked; the tunnel connects only after you unlock it.")
		status := "not installed"
		if a.autostartInstalled {
			status = "installed for this user"
		}
		if !autostart.Supported() {
			ui.Text(c, "Start at login is not supported on this platform.").FontSize(12).TextColor(t.TextMuted).Wrap()
		} else {
			ui.Text(c, "Start at login: "+status).FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Children(func() {
				if a.autostartInstalled {
					if ui.Button(c, "Remove start at login").Padding(8, 13).Radius(8).Clicked() {
						a.removeAutostart()
					}
				} else {
					if ui.PrimaryButton(c, "Install start at login").Padding(8, 14).Radius(8).Clicked() {
						a.installAutostart()
					}
				}
			})
		}
		if a.autostartError != "" {
			ui.Text(c, a.autostartError).FontSize(11.5).TextColor(t.Danger).Wrap()
		}
	})

	a.settingsCard(c, "Updates", func() {
		ui.Text(c, "Version "+mygo.App.Version()).FontSize(12.5).TextColor(t.Text)
		ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
			if ui.Button(c, "Check for updates").Padding(8, 13).Radius(8).Clicked() {
				updater.CheckForUpdates()
			}
			ui.Text(c, "Updates are signed and installed from desktop-v* releases.").FontSize(11.5).TextColor(t.TextMuted)
		})
	})

	a.sectionLabel(c, "System & data")

	a.settingsCard(c, "Privileged helper", func() {
		ui.Text(c, app.HelperHint(a.helper)).FontSize(12.5).TextColor(t.Text).Wrap()
		ui.Text(c, "Engine: "+ovpn.EngineLabel()+".").FontSize(11.5).TextColor(t.TextMuted).Wrap()
		ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if a.helper.InstallAvailable {
				label := "Install privileged helper"
				if a.helper.VersionMismatch {
					label = "Update privileged helper"
				}
				if ui.PrimaryButton(c, label).Padding(8, 14).Radius(8).Clicked() {
					a.InstallHelper()
				}
			}
			if a.secondaryButton(c, iconRefresh, "Recheck").Clicked() {
				a.recheckHelper()
				if a.helper.Available {
					a.setToast("Privileged helper is ready.")
				} else {
					a.setToast("Helper still not ready: " + a.helper.Detail)
				}
			}
			if cmd := app.HelperSetupCommand(a.helper); cmd != "" && !a.helper.InstallAvailable {
				if ui.Button(c, "Copy setup command").Padding(8, 13).Radius(8).Clicked() {
					c.WriteClipboard(cmd)
					a.setToast("Setup command copied.")
				}
			}
		})
		if a.helper.InstalledVersion != "" {
			ui.Text(c, fmt.Sprintf("Installed helper version: %s. App version: %s.",
				a.helper.InstalledVersion, mygo.App.Version())).FontSize(11.5).TextColor(t.TextMuted)
		}
		if a.helper.InstallAvailable {
			ui.Text(c, "Installing asks for administrator approval once, then the helper starts connections for this user. The helper binary is installed in a privileged location and the GUI never runs as root.").
				FontSize(11.5).TextColor(t.TextMuted).Wrap()
		} else if a.helper.VersionMismatch {
			ui.Text(c, "Update the system package, or run sudo scripts/install-helper.sh, to replace the stale helper.").
				FontSize(11.5).TextColor(t.Warning).Wrap()
		}
		if a.helperError != "" {
			ui.Text(c, a.helperError).FontSize(11.5).TextColor(t.Danger).Wrap()
		}
	})

	a.settingsCard(c, "Vault and data", func() {
		ui.Column(c).WidthPercent(100).Padding(10).Radius(8).Background(t.Background).Border(1, t.Border).Gap(3).Children(func() {
			ui.Text(c, "Vault location").FontSize(11).FontWeight(600).TextColor(t.TextMuted)
			ui.Text(c, a.vaultPath).FontSize(12).TextColor(t.Text).Wrap().Selectable()
			if a.svc != nil {
				ui.Text(c, "Salt fingerprint: "+a.svc.Vault().Fingerprint()).FontSize(11).TextColor(t.TextMuted).Wrap().Selectable()
			}
		})
		if vault.RememberSupported() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				if ui.Button(c, "Forget saved password").Padding(8, 13).Radius(8).Clicked() {
					a.ForgetRemembered()
				}
				ui.Text(c, "The next launch asks for the master password again.").FontSize(11.5).TextColor(t.TextMuted).Wrap()
			})
		}
		ui.Text(c, "Profiles, credentials and settings are encrypted together. Logs stay in memory and are never written to disk. There is no analytics, crash reporter or backend.").
			FontSize(11.5).TextColor(t.TextMuted).Wrap()
		ui.Row(c).Children(func() {
			if ui.Button(c, "Lock vault").TextColor(t.Danger).Padding(8, 13).Radius(8).Clicked() {
				a.lock()
			}
		})
	})
}

func (a *App) sectionLabel(c *ui.Context, text string) {
	t := c.Theme()
	ui.Text(c, text).FontSize(12.5).FontWeight(700).TextColor(t.TextMuted).Padding(4, 8, 0, 0).SingleLine()
}

func (a *App) settingsCard(c *ui.Context, title string, body func()) {
	a.panel(c, panelOpts{title: title}, body)
}

func (a *App) switchRow(c *ui.Context, value *bool, title, hint string) {
	t := c.Theme()
	ui.Row(c).Gap(11).AlignItems(ui.Start).Children(func() {
		ui.Switch(c, value)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(600).TextColor(t.Text).Wrap()
			if hint != "" {
				ui.Text(c, hint).FontSize(11.5).TextColor(t.TextMuted).Wrap()
			}
		})
	})
}

func (a *App) selectField(c *ui.Context, label string, value *string, options []string, width float32) {
	t := c.Theme()
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
		ui.Select(c, value, options).Width(width)
	})
}

// inputField puts a visible label (and optional helper text) above an input.
func (a *App) inputField(c *ui.Context, label, hint string, input func() ui.Element) {
	t := c.Theme()
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
		input()
		if hint != "" {
			ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).Wrap()
		}
	})
}

// ---- formatting ----

func formatBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %02dm %02ds", h, m, s)
	}
	return fmt.Sprintf("%02dm %02ds", m, s)
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func levelName(l model.LogLevel) string {
	switch l {
	case model.LogWarn:
		return "WARN"
	case model.LogError:
		return "ERROR"
	default:
		return "INFO"
	}
}

func levelColor(t *ui.Theme, l model.LogLevel) ui.Color {
	switch l {
	case model.LogWarn:
		return t.Warning
	case model.LogError:
		return t.Danger
	default:
		return t.TextMuted
	}
}
