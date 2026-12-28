//go:build desktop

package desktop

import (
	"context"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"github.com/nitecon/amux/desktop/hud"
)

func showGatewayOnboarding(ctx context.Context, preferences, state string) error {
	application := app.New()
	application.SetIcon(appIcon)
	application.Settings().SetTheme(hud.WorkspaceTheme())
	window := application.NewWindow("Set up Amux")
	completed := false
	panel := hud.GatewayOnboarding(hud.GatewaySetupConfig{
		Preferences:     hud.DefaultGatewayPreferences(),
		PreferencesPath: preferences,
		StateDirectory:  state,
		Restart: func() {
			completed = true
			application.Quit()
		},
	})
	window.SetContent(container.NewVScroll(panel))
	window.Resize(fyne.NewSize(720, 520))
	window.CenterOnScreen()
	stopShutdown := context.AfterFunc(ctx, func() { fyne.Do(application.Quit) })
	defer stopShutdown()
	window.ShowAndRun()
	if completed {
		return errRestartDesktop
	}
	return nil
}
