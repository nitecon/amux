package hud

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	_ "modernc.org/sqlite"
)

func TestFirstLaunchAsksBeforeSavingGatewayMode(t *testing.T) {
	application := fynetest.NewApp()
	defer application.Quit()
	path := filepath.Join(t.TempDir(), "gateway.json")
	restarts := 0
	panel := newGatewaySettingsPanel(GatewaySetupConfig{
		FirstLaunch: true, Preferences: DefaultGatewayPreferences(), PreferencesPath: path,
		Restart: func() { restarts++ },
	})
	if panel.serverSection.Visible() || panel.clientSection.Visible() {
		t.Fatal("onboarding should show the mode choices first")
	}
	fynetest.Tap(panel.clientMode)
	if !panel.clientSection.Visible() || panel.serverSection.Visible() || restarts != 0 {
		t.Fatal("joining should offer the enrollment fields")
	}
	panel.enroll()
	if restarts != 0 {
		t.Fatal("started without gateway address and peering key")
	}
	fynetest.Tap(panel.serverMode)
	fynetest.Tap(panel.saveButton)
	prefs, err := LoadGatewayPreferences(path)
	if err != nil || prefs.Mode != GatewayModeServer || prefs.RemoteHosting || restarts != 1 {
		t.Fatalf("single-machine setup stored %+v, restarted %d times, error %v", prefs, restarts, err)
	}
}

func TestClientOnGatewayHostOffersPeeringKey(t *testing.T) {
	application := fynetest.NewApp()
	defer application.Quit()
	requests := make(chan bool, 1)
	config := GatewaySetupConfig{
		Preferences: GatewayPreferences{Mode: GatewayModeClient, Endpoint: "https://host:7913", EnrolledProfile: "client-profile.json"},
		ActiveMode:  GatewayModeClient, ServerEndpoint: "https://host:7913",
		GeneratePeeringKey: func(_ context.Context, copyCurrent bool) (string, error) {
			requests <- copyCurrent
			return "peering-key", nil
		},
	}
	if newGatewaySettingsPanel(config).hostActions != nil {
		t.Fatal("a client of a remote gateway must not offer host peering actions")
	}
	config.HostedOnThisMachine = true
	panel := newGatewaySettingsPanel(config)
	if panel.hostActions == nil || !panel.clientSection.Visible() {
		t.Fatal("a client on the gateway host should offer peering key actions")
	}
	fynetest.Tap(panel.hostActions.Objects[2].(*fyne.Container).Objects[0].(*widget.Button))
	if copyCurrent := <-requests; copyCurrent {
		t.Fatal("generate requested the current key instead of a new one")
	}
}

type desktopGatewayFixture struct {
	profile           string
	endpoint          string
	port              int
	instanceID        string
	enroll            *storage.SecurityEnrollment
	store             *storage.Store
	locks             []*os.File
	cancel            context.CancelFunc
	secure            chan error
	discovery         *http.Server
	discoveryListener net.Listener
	discoveryDone     chan error
	stopOnce          sync.Once
}

type enrollmentObservedApp struct {
	fyne.App
	driver *enrollmentObservedDriver
}

func (a *enrollmentObservedApp) Driver() fyne.Driver { return a.driver }

type enrollmentObservedDriver struct {
	fyne.Driver
	mu      sync.Mutex
	updates chan struct{}
}

const enrollmentTestTimeout = time.Minute

func (d *enrollmentObservedDriver) DoFromGoroutine(fn func(), wait bool) {
	d.Driver.DoFromGoroutine(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		fn()
		select {
		case d.updates <- struct{}{}:
		default:
		}
	}, wait)
}

func observeEnrollment(app fyne.App) *enrollmentObservedApp {
	driver := &enrollmentObservedDriver{Driver: app.Driver(), updates: make(chan struct{}, 4)}
	observed := &enrollmentObservedApp{App: app, driver: driver}
	fyne.SetCurrentApp(observed)
	return observed
}

func waitEnrollmentTerminal(driver *enrollmentObservedDriver, panel *gatewaySettingsPanel, timeout time.Duration) (string, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-driver.updates:
			driver.mu.Lock()
			busy, status := panel.busy, panel.status.Text
			driver.mu.Unlock()
			if !busy {
				return status, true
			}
		case <-timer.C:
			return "", false
		}
	}
}

func enrollmentBusy(driver *enrollmentObservedDriver, panel *gatewaySettingsPanel) bool {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	return panel.busy
}

func startDesktopGatewayFixture(t *testing.T, profile string, port int, seedProject bool, instanceID string) *desktopGatewayFixture {
	return startDesktopGatewayFixtureWithEnrollmentDelay(t, profile, port, seedProject, instanceID, 0)
}

func startDesktopGatewayFixtureWithEnrollmentDelay(t *testing.T, profile string, port int, seedProject bool, instanceID string, delay time.Duration) *desktopGatewayFixture {
	t.Helper()
	ctx := context.Background()
	securityLock, err := server.LockSecurityProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := storage.EnsureSecurityInstallation(ctx, profile)
	if err != nil {
		securityLock.Close()
		t.Fatal(err)
	}
	if err := storage.EnsureSecurityRoot(profile, cluster); err != nil {
		securityLock.Close()
		t.Fatal(err)
	}
	enrollment, err := storage.OpenSecurityEnrollment(ctx, profile)
	if err != nil {
		securityLock.Close()
		t.Fatal(err)
	}
	listen := "127.0.0.1:0"
	if port != 0 {
		listen = fmt.Sprintf("127.0.0.1:%d", port)
	}
	rawListener, err := net.Listen("tcp", listen)
	if err != nil {
		enrollment.Close()
		securityLock.Close()
		t.Fatal(err)
	}
	securePort := rawListener.Addr().(*net.TCPAddr).Port
	discoveryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		rawListener.Close()
		enrollment.Close()
		securityLock.Close()
		t.Fatal(err)
	}
	discoveryPort := uint16(discoveryListener.Addr().(*net.TCPAddr).Port)
	endpoint := fmt.Sprintf("https://127.0.0.1:%d", securePort)
	if instanceID == "" {
		instanceID = uuid.NewString()
	}
	admin, err := enrollment.ProvisionLocal(ctx, endpoint, instanceID)
	if err != nil {
		rawListener.Close()
		discoveryListener.Close()
		enrollment.Close()
		securityLock.Close()
		t.Fatal(err)
	}
	certificate, err := storage.EnsureProfileServerTLS(profile, cluster, []string{"127.0.0.1"})
	if err != nil {
		rawListener.Close()
		discoveryListener.Close()
		enrollment.Close()
		securityLock.Close()
		t.Fatal(err)
	}
	rootPEM, err := os.ReadFile(filepath.Join(profile, "root.pem"))
	if err != nil {
		t.Fatal(err)
	}
	clientRoots := x509.NewCertPool()
	if !clientRoots.AppendCertsFromPEM(rootPEM) {
		t.Fatal("profile root PEM could not be loaded")
	}
	appLock, err := server.LockProfile(filepath.Join(profile, "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(profile, "application.sqlite"))
	if err != nil {
		appLock.Close()
		t.Fatal(err)
	}
	if seedProject {
		if err := store.InsertProject(ctx, storage.Project{Ident: "gateway-ui", ChannelName: "gateway-ui", Kind: "adhoc"}); err != nil {
			store.Close()
			appLock.Close()
			t.Fatal(err)
		}
	}
	config := server.HandlerConfig{
		SecurityEnrollment: enrollment, LocalNodeID: admin.NodeID, DiscoveryPort: discoveryPort,
		ProcessNonce: uuid.NewString(), SecureBind: rawListener.Addr().String(), DiscoveryBind: discoveryListener.Addr().String(), Shutdown: func() {},
	}
	handler, err := server.New(store, "gateway-fixture-only", config)
	if err != nil {
		store.Close()
		appLock.Close()
		t.Fatal(err)
	}
	var secureHandler http.Handler = handler
	if delay > 0 {
		next := secureHandler
		secureHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/enrollment/requests" {
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	secureListener, _, err := server.TrackSecureConnections(rawListener, &tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate},
		ClientCAs: clientRoots, ClientAuth: tls.VerifyClientCertIfGiven,
	})
	if err != nil {
		store.Close()
		appLock.Close()
		t.Fatal(err)
	}
	serverCtx, cancel := context.WithCancel(context.Background())
	secureDone := make(chan error, 1)
	go func() { secureDone <- server.Serve(serverCtx, secureListener, secureHandler, 2*time.Second) }()
	discoveryInfo := enrollment.Discovery(uint16(securePort))
	discovery := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/discovery" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(discoveryInfo)
	})}
	discoveryDone := make(chan error, 1)
	go func() { discoveryDone <- discovery.Serve(discoveryListener) }()
	fixture := &desktopGatewayFixture{
		profile: profile, endpoint: endpoint, port: securePort, instanceID: instanceID, enroll: enrollment, store: store,
		locks: []*os.File{securityLock, appLock}, cancel: cancel, secure: secureDone,
		discovery: discovery, discoveryListener: discoveryListener, discoveryDone: discoveryDone,
	}
	t.Cleanup(func() { fixture.stop(t) })
	return fixture
}

func (f *desktopGatewayFixture) stop(t *testing.T) {
	t.Helper()
	f.stopOnce.Do(func() {
		f.cancel()
		_ = f.discovery.Shutdown(context.Background())
		if err := <-f.secure; err != nil {
			t.Errorf("secure gateway shutdown: %v", err)
		}
		if err := <-f.discoveryDone; err != nil && err != http.ErrServerClosed {
			t.Errorf("discovery shutdown: %v", err)
		}
		if err := f.store.Close(); err != nil {
			t.Errorf("close gateway storage: %v", err)
		}
		if err := f.enroll.Close(); err != nil {
			t.Errorf("close gateway enrollment: %v", err)
		}
		for _, lock := range f.locks {
			if err := lock.Close(); err != nil {
				t.Errorf("release gateway profile lock: %v", err)
			}
		}
	})
}

func gatewayAdminClient(t *testing.T, profile string) *http.Client {
	t.Helper()
	credentials, err := storage.LoadLocalClientCredentials(profile)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12, RootCAs: credentials.RootCAs, Certificates: []tls.Certificate{credentials.Certificate},
	}}}
}

func requestGatewayInvitation(t *testing.T, client *http.Client, endpoint, method string) (storage.Invitation, int) {
	t.Helper()
	request, err := http.NewRequest(method, endpoint+"/v1/server/invitation", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var invitation storage.Invitation
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&invitation); err != nil {
			t.Fatal(err)
		}
	}
	return invitation, response.StatusCode
}

func TestGatewaySettingsEnrollmentPersistsAuthenticatingPeerAcrossRestart(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "server-profile")
	stateDir := filepath.Join(t.TempDir(), "client-state")
	prefsPath := filepath.Join(t.TempDir(), "gateway.json")
	var delay time.Duration
	if os.Getenv("AMUX_INTEGRATION") == "1" {
		// Exercise the old five-second UI deadline in the dedicated integration run.
		delay = 6 * time.Second
	}
	host := startDesktopGatewayFixtureWithEnrollmentDelay(t, profile, 0, true, "", delay)
	admin := gatewayAdminClient(t, profile)
	defer admin.CloseIdleConnections()
	first, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodPost)
	if status != http.StatusOK || first.Invitation == "" {
		t.Fatalf("generate invitation status=%d invitation=%v", status, first)
	}
	copied, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodGet)
	if status != http.StatusOK || copied.Invitation != first.Invitation {
		t.Fatalf("copy invitation status=%d got=%v want same active key", status, copied)
	}
	application := observeEnrollment(fynetest.NewApp())
	wizardDone := make(chan struct{}, 1)
	panel := newGatewaySettingsPanel(GatewaySetupConfig{
		FirstLaunch: true, Preferences: DefaultGatewayPreferences(), PreferencesPath: prefsPath,
		StateDirectory: stateDir, Restart: func() { wizardDone <- struct{}{} },
	})
	fynetest.Tap(panel.clientMode)
	panel.endpoint.SetText(host.endpoint)
	panel.invitation.SetText(copied.Invitation)
	// This cleanup is registered after the gateway fixture, so LIFO cleanup
	// waits for the UI callback and quits the app before stopping the server.
	t.Cleanup(func() {
		if enrollmentBusy(application.driver, panel) {
			if status, settled := waitEnrollmentTerminal(application.driver, panel, enrollmentTestTimeout); !settled {
				t.Errorf("enrollment did not settle before fixture shutdown; status=%q", status)
			}
		}
		application.Quit()
	})
	panel.enroll()
	if status, settled := waitEnrollmentTerminal(application.driver, panel, enrollmentTestTimeout); !settled {
		t.Fatal("first-launch enrollment did not settle before the test deadline")
	} else if status != "Saved. Restarting gateway connection…" {
		t.Fatalf("first-launch enrollment failed: %s", status)
	}
	select {
	case <-wizardDone:
	default:
		t.Fatal("successful first-launch enrollment did not restart the desktop")
	}
	prefs, err := LoadGatewayPreferences(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Mode != GatewayModeClient || prefs.EnrolledProfile == "" || prefs.RemoteHosting {
		t.Fatalf("enrollment preferences: %+v", prefs)
	}
	saved, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(saved, []byte(first.Invitation)) {
		t.Fatal("raw peering key was persisted with gateway preferences")
	}
	peerClient, err := gatewayclient.NewEnrolledFromManifest(prefs.Endpoint, prefs.EnrolledProfile)
	if err != nil {
		t.Fatal(err)
	}
	projectsBefore, err := peerClient.Projects(context.Background())
	if err != nil || len(projectsBefore) != 1 || projectsBefore[0].Ident != "gateway-ui" {
		t.Fatalf("saved peer manifest could not authenticate: projects=%+v err=%v", projectsBefore, err)
	}
	second, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodPost)
	if status != http.StatusOK || second.Invitation == "" || second.Invitation == first.Invitation {
		t.Fatalf("new invitation was not generated: status=%d got=%v", status, second)
	}
	secondCopy, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodGet)
	if status != http.StatusOK || secondCopy.Invitation != second.Invitation {
		t.Fatalf("current invitation was not reusable: status=%d got=%v", status, secondCopy)
	}
	securityDB, err := sql.Open("sqlite", filepath.Join(profile, "security.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := securityDB.Exec("UPDATE invitations SET expires_at=?", time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		securityDB.Close()
		t.Fatal(err)
	}
	if err := securityDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodGet); status != http.StatusNotFound {
		t.Fatalf("expired invitation copy status=%d, want 404", status)
	}
	port := host.port
	host.stop(t)
	restarted := startDesktopGatewayFixture(t, profile, port, false, host.instanceID)
	peerAfterRestart, err := gatewayclient.NewEnrolledFromManifest(prefs.Endpoint, prefs.EnrolledProfile)
	if err != nil {
		t.Fatal(err)
	}
	projectsAfter, err := peerAfterRestart.Projects(context.Background())
	if err != nil || len(projectsAfter) != 1 || projectsAfter[0].Ident != "gateway-ui" {
		t.Fatalf("saved peer manifest failed after gateway restart: projects=%+v err=%v", projectsAfter, err)
	}
	adminAfter := gatewayAdminClient(t, profile)
	defer adminAfter.CloseIdleConnections()
	if _, status := requestGatewayInvitation(t, adminAfter, restarted.endpoint, http.MethodGet); status != http.StatusNotFound {
		t.Fatalf("invitation survived a secure server restart: status=%d", status)
	}
}

func TestGatewaySettingsEnrollmentReportsFailureBeforeFixtureShutdown(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "server-profile")
	stateDir := filepath.Join(t.TempDir(), "client-state")
	prefsPath := filepath.Join(t.TempDir(), "gateway.json")
	host := startDesktopGatewayFixture(t, profile, 0, true, "")
	admin := gatewayAdminClient(t, profile)
	defer admin.CloseIdleConnections()
	invitation, status := requestGatewayInvitation(t, admin, host.endpoint, http.MethodPost)
	if status != http.StatusOK || invitation.Invitation == "" {
		t.Fatalf("read invitation status=%d invitation=%v", status, invitation)
	}
	application := observeEnrollment(fynetest.NewApp())
	panel := newGatewaySettingsPanel(GatewaySetupConfig{
		FirstLaunch: true, Preferences: DefaultGatewayPreferences(), PreferencesPath: prefsPath,
		StateDirectory: stateDir,
	})
	fynetest.Tap(panel.clientMode)
	panel.endpoint.SetText(host.endpoint)
	panel.invitation.SetText(invitation.Invitation + "-invalid")
	t.Cleanup(func() {
		if enrollmentBusy(application.driver, panel) {
			if _, settled := waitEnrollmentTerminal(application.driver, panel, enrollmentTestTimeout); !settled {
				t.Error("failed enrollment did not settle before fixture shutdown")
			}
		}
		application.Quit()
	})
	panel.enroll()
	statusText, settled := waitEnrollmentTerminal(application.driver, panel, enrollmentTestTimeout)
	if !settled {
		t.Fatal("enrollment error was not reported before the client request budget expired")
	}
	if statusText == "" || statusText == "Saved. Restarting gateway connection…" {
		t.Fatalf("enrollment failure was not shown in the UI: %q", statusText)
	}
}
