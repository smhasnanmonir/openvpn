package appui

import (
	"github.com/egoist/mygo/ui"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
)

const (
	fontMono = "monospace"

	railWidth    = 224
	contentWidth = 780
)

// appTheme returns a quiet neutral palette with one blue accent. Both themes
// derive from MyGo's defaults so stock widgets (inputs, selects, switches,
// dialogs, scrollbars) pick up the same colours.
func appTheme(dark bool) *ui.Theme {
	if dark {
		t := ui.DarkTheme()
		t.Background = ui.Hex("#0D1117")
		t.Surface = ui.Hex("#151B23")
		t.SurfaceHover = ui.Hex("#1C2430")
		t.SurfacePressed = ui.Hex("#232D3B")
		t.Border = ui.Hex("#2A3441")
		t.Text = ui.Hex("#E6EDF3")
		t.TextMuted = ui.Hex("#9AA6B6")
		t.Accent = ui.Hex("#7AA2FF")
		t.AccentHover = ui.Hex("#93B4FF")
		t.AccentPressed = ui.Hex("#648DF0")
		t.AccentText = ui.Hex("#0A1A3B")
		t.InactiveAccent = ui.Hex("#3A4A60")
		t.Danger = ui.Hex("#FF8A7A")
		t.Warning = ui.Hex("#E3B341")
		t.Success = ui.Hex("#4CC38A")
		t.Selection = ui.RGBA(122, 162, 255, 0.26)
		t.Focus = ui.RGBA(122, 162, 255, 0.55)
		t.Inverse = ui.Hex("#E6EDF3")
		t.InverseText = ui.Hex("#0D1117")
		t.Scrollbar = ui.RGBA(230, 237, 243, 0.20)
		t.Radius = 8
		t.Spacing = 4
		t.FontSize = 13.5
		return t
	}
	t := ui.LightTheme()
	t.Background = ui.Hex("#F6F7F9")
	t.Surface = ui.Hex("#FFFFFF")
	t.SurfaceHover = ui.Hex("#F2F4F7")
	t.SurfacePressed = ui.Hex("#E8ECF1")
	t.Border = ui.Hex("#E4E7EC")
	t.Text = ui.Hex("#111827")
	t.TextMuted = ui.Hex("#667085")
	t.Accent = ui.Hex("#2563EB")
	t.AccentHover = ui.Hex("#1D4ED8")
	t.AccentPressed = ui.Hex("#1E40AF")
	t.AccentText = ui.Hex("#FFFFFF")
	t.InactiveAccent = ui.Hex("#98A2B3")
	t.Danger = ui.Hex("#B42318")
	t.Warning = ui.Hex("#B54708")
	t.Success = ui.Hex("#067647")
	t.Selection = ui.RGBA(37, 99, 235, 0.16)
	t.Focus = ui.RGBA(37, 99, 235, 0.45)
	t.Inverse = ui.Hex("#111827")
	t.InverseText = ui.Hex("#F9FAFB")
	t.Scrollbar = ui.RGBA(17, 24, 39, 0.20)
	t.Radius = 8
	t.Spacing = 4
	t.FontSize = 13.5
	return t
}

func softShadow(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0, 0, 0, 0.30)
	}
	return ui.RGBA(16, 24, 40, 0.06)
}

func stateColor(t *ui.Theme, s model.VPNState) ui.Color {
	switch s {
	case model.StateConnected:
		return t.Success
	case model.StateAuthFailed, model.StateError:
		return t.Danger
	case model.StateConnecting, model.StateReconnecting, model.StatePreparing, model.StateDisconnecting:
		return t.Warning
	default:
		return t.TextMuted
	}
}
