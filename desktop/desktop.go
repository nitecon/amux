//go:build desktop

package desktop

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/desktop/hud"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/update"
	"github.com/rs/zerolog/log"
)

var errRestartDesktop = errors.New("restart desktop")

// appIconPNG is shown on every amux window and its taskbar or dock entry.
//
//go:embed amux.png
var appIconPNG []byte

var appIcon = fyne.NewStaticResource("amux.png", appIconPNG)

// Run opens the desktop. version is the running build shown in the header.
func Run(ctx context.Context, version string, args []string) error {
	// An update moves the running binary aside, after which the process no
	// longer reports the installed path. Read it before anything can update.
	executable, executableErr := os.Executable()
	err := run(ctx, version, args)
	if errors.Is(err, errRestartDesktop) {
		if executableErr != nil {
			return fmt.Errorf("locate desktop for restart: %w", executableErr)
		}
		return relaunchDesktop(executable, args)
	}
	if err != nil {
		recordDesktopExit(err)
	}
	return err
}

// recordDesktopExit keeps why the desktop stopped next to its crash traces. A
// desktop opened from the application menu has no terminal to print it to.
func recordDesktopExit(reason error) {
	path, err := config.DefaultClientPath()
	if err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(filepath.Dir(path), "desktop-crash.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "--- amux exited %s: %v\n", time.Now().Format(time.RFC3339), reason)
}

// GLFW's desktop driver runs once per process. Relaunch after run has released
// the desktop's application state.
func relaunchDesktop(executable string, args []string) error {
	if err := update.RelaunchDesktop(executable, args); err != nil {
		return fmt.Errorf("restart desktop: %w", err)
	}
	return nil
}

func run(parent context.Context, version string, args []string) (err error) {
	serverURL, enrolledProfile := "", ""
	keyEnv := "GATEWAY_API_KEY"
	configDirectory, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("locate desktop configuration: %w", err)
	}
	gatewayStateDirectory, err := filepath.Abs(filepath.Join(configDirectory, "amux"))
	if err != nil {
		return fmt.Errorf("resolve gateway state directory: %w", err)
	}
	gatewayPreferencesPath := filepath.Join(gatewayStateDirectory, "gateway.json")
	preferences := filepath.Join(gatewayStateDirectory, "navigation.json")
	gatewayPrefs, gatewayPrefsErr := hud.LoadGatewayPreferences(gatewayPreferencesPath)
	if gatewayPrefsErr != nil {
		gatewayPrefs = hud.DefaultGatewayPreferences()
	}
	clientConfigPath, err := config.DefaultClientPath()
	if err != nil {
		return err
	}
	// A crash of the window started from the application menu has no terminal, so
	// keep its trace next to the client log.
	if crashes, err := os.OpenFile(filepath.Join(filepath.Dir(clientConfigPath), "desktop-crash.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600); err == nil {
		fmt.Fprintf(crashes, "\n--- amux %s started %s\n", version, time.Now().Format(time.RFC3339))
		_ = debug.SetCrashOutput(crashes, debug.CrashOptions{})
		crashes.Close()
	}
	loadErr := config.LoadClient(clientConfigPath)
	if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return fmt.Errorf("load local client configuration: %w", loadErr)
	}
	existingClientConfig := loadErr == nil
	var clientSettings config.Client
	var selectedHostedGateway *config.HostedGateway
	if existingClientConfig {
		clientSettings = config.Get()
		enrolledProfile = clientSettings.EnrolledProfile
		serverURL = clientSettings.GatewayEndpoint
		if clientSettings.APIKeyEnv != "" {
			keyEnv = clientSettings.APIKeyEnv
		}
		selectedHostedGateway = clientSettings.HostedGateway
		gatewayPrefs.Mode = hud.GatewayModeClient
		gatewayPrefs.Endpoint, gatewayPrefs.EnrolledProfile = serverURL, enrolledProfile
		if selectedHostedGateway != nil {
			gatewayPrefs.Mode = hud.GatewayModeServer
			gatewayPrefs.RemoteHosting = selectedHostedGateway.RemoteHosting
			gatewayPrefs.AdvertisedHost = selectedHostedGateway.AdvertisedHost
			gatewayPrefs.ServerInstanceID = selectedHostedGateway.InstanceID
		}
	}
	if !existingClientConfig && gatewayPrefsErr != nil {
		return gatewayPrefsErr
	}
	if !existingClientConfig {
		if _, err := os.Stat(gatewayPreferencesPath); errors.Is(err, os.ErrNotExist) {
			return showGatewayOnboarding(parent, gatewayPreferencesPath, gatewayStateDirectory)
		} else if err != nil {
			return err
		}
	}
	if !existingClientConfig && gatewayPrefs.Mode == hud.GatewayModeClient {
		serverURL = gatewayPrefs.Endpoint
		enrolledProfile, err = filepath.Abs(gatewayPrefs.EnrolledProfile)
		if err != nil {
			return err
		}
	}
	workPreferencesPath, err := submission.OptionalPreferencesPath(clientSettings.WorkPreferences, os.Getenv("AMUX_WORK_SUBMISSION_PREFERENCES"))
	if err != nil {
		return fmt.Errorf("resolve work submission preferences: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	managedClient := false
	// The desktop owns the client it starts. However the desktop ends, also when
	// it restarts for an update, the client is asked to stop and then killed, and
	// the next desktop starts its own. A client that hosts the server other
	// machines depend on keeps running. On macOS a client left behind counts as
	// the running app, so the app could not be opened again.
	clientLifetime, killClient := context.WithCancel(context.Background())
	defer func() {
		if !managedClient || config.Get().HostedGateway != nil {
			return
		}
		if stopErr := stopDesktopClient(context.Background(), clientConfigPath); stopErr != nil {
			log.Warn().Err(stopErr).Msg("stop local client on close")
		}
		killClient()
	}()
	attachClient := func(endpoint string, hosted *config.HostedGateway) error {
		if !existingClientConfig {
			if err := writeClientConfig(ctx, clientConfigPath, enrolledProfile, endpoint, preferences, "", true, hosted); err != nil {
				return fmt.Errorf("configure local client: %w", err)
			}
			if err := config.LoadClient(clientConfigPath); err != nil {
				return err
			}
		}
		cli, err := amuxCLIPath()
		if err != nil {
			return err
		}
		if err := startOrAttachClient(ctx, clientLifetime, cli, clientConfigPath, endpoint); err != nil {
			return err
		}
		managedClient = true
		return nil
	}
	serverProfile, serverEndpoint := "", ""
	if !existingClientConfig && gatewayPrefs.Mode == hud.GatewayModeServer {
		serverProfile = gatewayStateDirectory
		hosted, err := hostedGatewaySettings(&gatewayPrefs)
		if err != nil {
			return err
		}
		if err := hud.SaveGatewayPreferences(gatewayPreferencesPath, gatewayPrefs); err != nil {
			return err
		}
		advertisedHost := hosted.AdvertisedHost
		serverURL = config.LocalGatewayEndpoint
		enrolledProfile = filepath.Join(serverProfile, "local-client.json")
		serverEndpoint = "https://" + net.JoinHostPort(advertisedHost, "7913")
		if err := attachClient(serverURL, hosted); err != nil {
			return err
		}
	} else if selectedHostedGateway != nil {
		serverProfile = filepath.Dir(enrolledProfile)
		serverURL = config.LocalGatewayEndpoint
		serverEndpoint = "https://" + net.JoinHostPort(selectedHostedGateway.AdvertisedHost, "7913")
		if err := attachClient(serverURL, selectedHostedGateway); err != nil {
			return err
		}
	}
	client, err := gatewayclient.FromSettings(config.Client{
		GatewayEndpoint: serverURL, EnrolledProfile: enrolledProfile, APIKeyEnv: keyEnv,
	})
	if err != nil {
		return err
	}
	if serverEndpoint == "" {
		serverEndpoint = client.Endpoint()
	}
	if !managedClient {
		if err := attachClient(client.Endpoint(), nil); err != nil {
			return err
		}
	}
	fleetCtx, stopFleet := context.WithTimeout(ctx, 3*time.Second)
	if err := config.LoadClientFleet(fleetCtx, clientConfigPath, client); err != nil {
		log.Warn().Err(err).Msg("load desktop fleet settings")
	}
	stopFleet()
	activeGatewayMode := gatewayPrefs.Mode

	windowApp := app.New()
	windowApp.SetIcon(appIcon)
	windowApp.Settings().SetTheme(hud.WorkspaceTheme())
	restartRequested := false
	var view *hud.Browser
	var generatePeeringKey func(context.Context, bool) (string, error)
	if serverProfile != "" && (gatewayPrefs.RemoteHosting || selectedHostedGateway != nil && selectedHostedGateway.RemoteHosting) {
		generatePeeringKey = func(keyCtx context.Context, copyCurrent bool) (string, error) {
			return requestServerPeeringKey(keyCtx, serverProfile, copyCurrent)
		}
	}
	hostedOnThisMachine := false
	if activeGatewayMode == hud.GatewayModeClient && endpointIsThisHost(ctx, serverEndpoint) {
		// This desktop is a client of a gateway on this machine, so treat it as the host
		// when the profile it is enrolled with holds the loopback administrator credentials.
		hostProfile := filepath.Dir(enrolledProfile)
		if _, err := storage.LoadLocalClientCredentials(hostProfile); err == nil {
			hostedOnThisMachine, serverProfile = true, hostProfile
			generatePeeringKey = func(keyCtx context.Context, copyCurrent bool) (string, error) {
				return requestServerPeeringKey(keyCtx, hostProfile, copyCurrent)
			}
		}
	}
	setupConfig := &hud.GatewaySetupConfig{
		Preferences: gatewayPrefs, ActiveMode: activeGatewayMode, PreferencesPath: gatewayPreferencesPath,
		StateDirectory: gatewayStateDirectory, ServerEndpoint: serverEndpoint,
		GeneratePeeringKey: generatePeeringKey, HostedOnThisMachine: hostedOnThisMachine, ServerProfile: serverProfile,
		Restart: func() {
			restartRequested = true
			view.Close()
			cancel()
			windowApp.Quit()
		},
	}
	setupConfig.Apply = func(changeCtx context.Context, prefs hud.GatewayPreferences) (hud.GatewayPreferences, error) {
		var hosted *config.HostedGateway
		enrollment, endpoint := prefs.EnrolledProfile, prefs.Endpoint
		if prefs.Mode == hud.GatewayModeServer {
			var err error
			hosted, err = hostedGatewaySettings(&prefs)
			if err != nil {
				return prefs, err
			}
			enrollment = filepath.Join(gatewayStateDirectory, "local-client.json")
			endpoint = config.LocalGatewayEndpoint
		}
		if err := writeClientConfig(changeCtx, clientConfigPath, enrollment, endpoint, preferences, "", true, hosted); err != nil {
			return prefs, err
		}
		return prefs, config.LoadClient(clientConfigPath)
	}
	cliExecutable, err := desktopCLI()
	if err != nil {
		return err
	}
	installUpdate := func(archive string) error {
		if err := scheduleDesktopUpdate(ctx, clientLifetime, cliExecutable, clientConfigPath, client.Endpoint(), archive, args); err != nil {
			return err
		}
		fyne.Do(windowApp.Quit)
		return nil
	}
	view, err = hud.NewBrowser(hud.BrowserConfig{Version: version, ClientConfigPath: clientConfigPath, Client: client, PreferencesPath: preferences, WorkPreferencesPath: workPreferencesPath, GatewaySetup: setupConfig, NewWindow: windowApp.NewWindow, NotifyGlobal: func(message string) {
		windowApp.SendNotification(fyne.NewNotification("Amux notification", message))
	}, AppControls: hud.NewAppControlsPanel(cliExecutable, installUpdate)})
	if err != nil {
		return err
	}

	window := windowApp.NewWindow("Amux")
	window.Resize(fyne.NewSize(1280, 820))
	window.SetContent(view.Content())
	window.SetCloseIntercept(func() {
		view.Close()
		cancel()
		window.Close()
	})
	view.Start(ctx)
	if runtime.GOOS == "windows" {
		// Windows cannot replace a running executable, so the desktop installs
		// updates by closing amux and letting the update helper reopen it.
		go update.Watch(ctx, cliExecutable, update.CheckInterval, func() bool { return config.Get().AutoUpdateEnabled() }, installUpdate)
	} else {
		// Elsewhere the local client installs updates in place; reopen on the
		// new version once it has.
		go func() {
			if update.WaitReplaced(ctx, cliExecutable, 5*time.Second) {
				fyne.Do(func() {
					restartRequested = true
					windowApp.Quit()
				})
			}
		}()
	}
	if failure := update.TakeFailure(); failure != "" {
		message := widget.NewLabel(failure)
		message.Wrapping = fyne.TextWrapWord
		var notice *widget.PopUp
		content := container.NewPadded(container.NewVBox(message, widget.NewButton("OK", func() { notice.Hide() })))
		notice = widget.NewModalPopUp(content, window.Canvas())
		notice.Resize(fyne.NewSize(480, content.MinSize().Height))
		notice.Show()
	}
	stopShutdown := context.AfterFunc(parent, func() { fyne.Do(windowApp.Quit) })
	defer stopShutdown()
	window.ShowAndRun()
	view.Close()
	cancel()
	view.Wait()
	if restartRequested {
		return errRestartDesktop
	}
	return nil
}
