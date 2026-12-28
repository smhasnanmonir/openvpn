package main

import (
	"bytes"
	_ "embed"
	"flag"
	"image"
	"image/png"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	updaternative "github.com/egoist/mygo/plugins/updater/native"
	"github.com/egoist/mygo/ui"
	xdraw "golang.org/x/image/draw"

	"github.com/smhasnanmonir/openvpn/desktop/internal/app"
	"github.com/smhasnanmonir/openvpn/desktop/internal/appui"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
)

//go:embed resources/icon.png
var appIconPNG []byte

func main() {
	mygo.Use(updaternative.Plugin)

	// ContinueOnError keeps a GUI launch working when the desktop passes an
	// argument this app does not know (for example macOS's old -psn_… token).
	flags := flag.NewFlagSet("openvpn-desktop", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	autoConnectFlag := flags.Bool("autoconnect", false, "connect the selected profile when the app starts")
	hiddenFlag := flags.Bool("hidden", false, "start minimized to the system tray when one is available")
	_ = flags.Parse(os.Args[1:])
	autoConnect := *autoConnectFlag || envAutoConnect()
	startHidden := shouldStartHidden(autoConnect, *hiddenFlag)

	dataDir := resolveDataDir()
	if err := app.EnsureDataDir(dataDir); err != nil {
		log.Fatalf("cannot create data directory %s: %v", dataDir, err)
	}
	resources := resourceDir()
	ovpn.SetAppVersion(mygo.App.Version())
	helper := ovpn.FindHelper(executableDir(), resources)
	vaultPath := filepath.Join(dataDir, "vault.ovpnx")
	a := appui.New(vaultPath, dataDir, helper, autoConnect)
	a.SetPaths(executableDir(), resources)

	trayStop := make(chan struct{})
	var trayStopOnce sync.Once
	stopTrayTicker := func() {
		trayStopOnce.Do(func() { close(trayStop) })
	}
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) { a.OnBeforeQuit(e) })
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		stopTrayTicker()
		a.OnWillQuit()
	})
	mygo.App.OnNotificationClick(func(string) { a.ShowWindow() })

	mygo.App.WhenReady(func() {
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{Label: "File", Submenu: []*mygo.MenuItem{
				{Label: "Import Profile…", Accelerator: "CmdOrCtrl+O", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.OpenImportDialog()
				}},
				mygo.Separator(),
				updater.MenuItem(),
				mygo.Separator(),
				{Label: "Quit", Accelerator: "CmdOrCtrl+Q", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.RequestQuit()
				}},
			}},
			{Label: "Connection", Submenu: []*mygo.MenuItem{
				{Label: "Connect", Accelerator: "CmdOrCtrl+Shift+C", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.ConnectFromMenu()
				}},
				{Label: "Disconnect", Accelerator: "CmdOrCtrl+Shift+D", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.DisconnectFromMenu()
				}},
				mygo.Separator(),
				{Label: "Check Public IP", Click: func(*mygo.MenuItem, *mygo.Window) {
					a.CheckPublicIPFromMenu()
				}},
			}},
			{Role: mygo.RoleEditMenu},
			{Role: mygo.RoleWindowMenu},
		}))

		tray, err := mygo.NewTray(mygo.TrayOptions{
			ID:      "openvpn-desktop",
			Icon:    trayIcon(appIconPNG),
			ToolTip: trayToolTip(a.TrayStatus()),
			Menu:    trayMenu(a),
		})
		trayAvailable := false
		if err != nil {
			log.Println("tray icon unavailable:", err)
		} else {
			trayAvailable = true
			a.SetTrayAvailable(true)
			tray.OnClick(func() { a.ShowWindow() })
			tray.SetMenu(trayMenu(a))
			go func() {
				ticker := time.NewTicker(500 * time.Millisecond)
				defer ticker.Stop()
				last := trayKey(a.TrayStatus())
				for {
					select {
					case <-ticker.C:
						st := a.TrayStatus()
						if key := trayKey(st); key != last {
							last = key
							tray.SetToolTip(trayToolTip(st))
							tray.SetMenu(trayMenu(a))
						}
					case <-trayStop:
						return
					}
				}
			}()
		}

		w := mygo.NewWindow(mygo.WindowOptions{
			Title:     "OpenVPN Desktop",
			Width:     1120,
			Height:    800,
			MinWidth:  940,
			MinHeight: 640,
			StateKey:  "main",
			Hidden:    startHidden && trayAvailable,
			Content:   ui.View(a.View),
		})
		a.SetWindow(w)
		w.OnClose(func(e *mygo.CloseEvent) {
			if a.ShouldHideOnClose() {
				e.PreventDefault()
				a.HideWindow()
				return
			}
			if a.ShouldConfirmClose() {
				e.PreventDefault()
				a.RequestQuitConfirmation()
			}
		})
		w.OnMinimize(func() {
			if a.ShouldHideOnClose() {
				a.HideWindow()
			}
		})
		a.StartPendingAutoConnect()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// shouldStartHidden keeps unattended launches out of the user's way when the
// tray is available; main falls back to showing the window without a tray.
func shouldStartHidden(autoConnect, hidden bool) bool {
	return autoConnect || hidden
}

func trayKey(st appui.TrayStatus) string {
	paused := "0"
	if st.PausedForPortal {
		paused = "1"
	}
	return string(st.State) + "\x00" + st.ProfileName + "\x00" + paused
}

func trayToolTip(st appui.TrayStatus) string {
	status := st.State.Label()
	if st.PausedForPortal {
		status = "Paused for portal sign-in"
	}
	text := "OpenVPN Desktop — " + status
	if st.ProfileName != "" {
		text += " (" + st.ProfileName + ")"
	}
	return text
}

func trayMenu(a *appui.App) *mygo.Menu {
	st := a.TrayStatus()
	status := st.State.Label()
	if st.PausedForPortal {
		status = "Paused for portal sign-in"
	}
	if st.ProfileName != "" {
		status += " — " + st.ProfileName
	}
	var connection *mygo.MenuItem
	if st.State.CanDisconnect() {
		label := "Disconnect"
		if st.State == model.StateDisconnecting {
			label = "Disconnecting…"
		}
		connection = &mygo.MenuItem{
			Label:    label,
			Disabled: st.State == model.StateDisconnecting,
			Click:    func(*mygo.MenuItem, *mygo.Window) { a.DisconnectFromMenu() },
		}
	} else {
		connection = &mygo.MenuItem{
			Label: "Connect",
			Click: func(*mygo.MenuItem, *mygo.Window) { a.ConnectFromMenu() },
		}
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: status, Disabled: true},
		mygo.Separator(),
		{Label: "Show Window", Click: func(*mygo.MenuItem, *mygo.Window) { a.ShowWindow() }},
		connection,
		mygo.Separator(),
		{Label: "Check Public IP", Click: func(*mygo.MenuItem, *mygo.Window) { a.CheckPublicIPFromMenu() }},
		mygo.Separator(),
		{Label: "Quit", Click: func(*mygo.MenuItem, *mygo.Window) { a.RequestQuit() }},
	})
}

func resolveDataDir() string {
	if dir := os.Getenv("OPENVPN_DESKTOP_DATA_DIR"); dir != "" {
		return dir
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "."
	}
	return filepath.Join(base, "openvpn-desktop")
}

func resourceDir() string {
	exeDir := executableDir()
	if p, err := mygo.App.Path(mygo.PathResources); err == nil && p != "" {
		// A packaged Linux app is launched through /usr/bin/openvpn-desktop,
		// a symlink into /opt; MyGo can then report /usr/bin as the resource
		// directory. Prefer the directory that actually holds the app files.
		if st, statErr := os.Stat(filepath.Join(p, "openvpn-desktop-helper")); statErr == nil && !st.IsDir() {
			return p
		}
		if p == exeDir {
			return p
		}
	}
	if st, err := os.Stat(filepath.Join(exeDir, "openvpn-desktop-helper")); err == nil && !st.IsDir() {
		return exeDir
	}
	if st, err := os.Stat("resources"); err == nil && st.IsDir() {
		if abs, err := filepath.Abs("resources"); err == nil {
			return abs
		}
	}
	return exeDir
}

func dirForExecutable(exe string) string {
	// Resolve /usr/bin/openvpn-desktop -> /opt/openvpn-desktop/openvpn-desktop
	// so resources and the bundled helper are found in the real app directory.
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

func executableDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return dirForExecutable(exe)
}

// trayIcon scales the embedded 1024 px app icon to the 32 px the tray expects.
func trayIcon(src []byte) []byte {
	img, err := png.Decode(bytes.NewReader(src))
	if err != nil {
		return src
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	xdraw.CatmullRom.Scale(dst, dst.Rect, img, img.Bounds(), xdraw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return src
	}
	return buf.Bytes()
}
