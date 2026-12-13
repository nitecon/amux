package update

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type memoryState map[string]string

func (m memoryState) Setting(_ context.Context, key string) (string, error) { return m[key], nil }
func (m memoryState) SetSetting(_ context.Context, key, value string) error {
	m[key] = value
	return nil
}

// autoFixture is one installation: the binary on disk and the release origin.
type autoFixture struct {
	state              memoryState
	diskVersion, disk  string
	published          string
	stageErr, applyErr error
	stages             int
	reports            []Report
}

func (f *autoFixture) start(now time.Time, install bool) *Auto {
	a := &Auto{role: "server", hostname: "host", executable: "amux", digest: f.disk, version: f.diskVersion, release: true,
		install: install, state: f.state, next: now, every: time.Hour}
	a.report = func(_ context.Context, report Report) error {
		f.reports = append(f.reports, report)
		return nil
	}
	a.onDisk = func() (string, string, error) { return f.diskVersion, f.disk, nil }
	a.stage = func(context.Context, string) (string, UpdateInfo, error) {
		f.stages++
		if f.stageErr != nil {
			return "", UpdateInfo{}, f.stageErr
		}
		if f.published == f.diskVersion {
			return "", UpdateInfo{Version: f.diskVersion}, nil
		}
		return "bundle", UpdateInfo{Available: true, Version: f.published}, nil
	}
	a.apply = func(string, string) (Build, error) {
		if f.applyErr != nil {
			return Build{}, f.applyErr
		}
		f.diskVersion, f.disk = f.published, "digest-"+f.published
		return Build{Tag: f.published}, nil
	}
	return a
}

func (f *autoFixture) phases() []string {
	phases := make([]string, len(f.reports))
	for i, report := range f.reports {
		phases[i] = report.Phase + " " + report.From + ">" + report.To
	}
	f.reports = nil
	return phases
}

func TestAutoInstallsRestartsOnceAndReportsTheTransition(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "digest-v1.0.0", published: "v1.0.1"}
	old := fixture.start(now, true)

	restart, err := old.Tick(ctx, now, nil)
	if err != nil || !restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	if got, want := fixture.phases(), []string{"running v1.0.0>", "attempt v1.0.0>v1.0.1", "installed v1.0.0>v1.0.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	// The pending restart is repeated without another check until the host can stop.
	if restart, _ := old.Tick(ctx, now.Add(time.Second), nil); !restart || fixture.stages != 1 {
		t.Fatalf("restart = %t after %d release checks", restart, fixture.stages)
	}
	if len(fixture.state) != 0 {
		t.Fatal("restart was recorded before the host agreed to stop")
	}
	if err := old.Restarting(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := fixture.phases(), []string{"restarting v1.0.0>v1.0.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}

	current := fixture.start(now, true)
	if restart, err := current.Tick(ctx, now, nil); err != nil || restart {
		t.Fatalf("current version restart = %t, err = %v", restart, err)
	}
	if got, want := fixture.phases(), []string{"restarted v1.0.0>v1.0.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	if fixture.state["update.server.restart"] != "" {
		t.Fatalf("restart record kept after success: %q", fixture.state["update.server.restart"])
	}
}

func TestAutoNeverLeavesTwiceForABinaryItDidNotComeBackOn(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "digest-v1.0.0", published: "v1.0.1"}
	old := fixture.start(now, true)
	if restart, err := old.Tick(ctx, now, nil); err != nil || !restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	if err := old.Restarting(ctx); err != nil {
		t.Fatal(err)
	}
	fixture.phases()

	// The supervisor started the stale binary again although v1.0.1 is on disk.
	for attempt := 0; attempt < 3; attempt++ {
		stale := fixture.start(now, true)
		stale.digest, stale.version = "digest-v1.0.0", "v1.0.0"
		if restart, err := stale.Tick(ctx, now, nil); err != nil || restart {
			t.Fatalf("stale process %d: restart = %t, err = %v", attempt, restart, err)
		}
	}
	got := fixture.phases()
	if want := []string{"failed v1.0.0>v1.0.1", "running v1.0.0>", "running v1.0.0>"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	if fixture.stages != 1 {
		t.Fatalf("stale processes checked for releases %d more times", fixture.stages-1)
	}
}

func TestAutoFollowsABinaryInstalledByAnotherProcess(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "digest-v1.0.0", published: "v1.0.0"}
	follower := fixture.start(now, false)
	if restart, err := follower.Tick(ctx, now, nil); err != nil || restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	fixture.diskVersion, fixture.disk = "v1.0.1", "digest-v1.0.1"
	if restart, err := follower.Tick(ctx, now.Add(time.Hour), nil); err != nil || !restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	if fixture.stages != 0 {
		t.Fatal("a follower downloaded a release")
	}
}

func TestAutoKeepsRunningAfterAFailureAndWaitsForTheNextInterval(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "digest-v1.0.0", published: "v1.0.1",
		applyErr: errors.New("new bundle failed verification")}
	auto := fixture.start(now, true)
	if restart, err := auto.Tick(ctx, now, nil); err == nil || restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	if got, want := fixture.phases(), []string{"running v1.0.0>", "attempt v1.0.0>v1.0.1", "failed v1.0.0>v1.0.1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	for _, later := range []time.Duration{time.Second, 59 * time.Minute} {
		if restart, err := auto.Tick(ctx, now.Add(later), nil); err != nil || restart {
			t.Fatalf("restart = %t, err = %v", restart, err)
		}
	}
	if fixture.stages != 1 {
		t.Fatalf("retried %d times before the next interval", fixture.stages-1)
	}
	if _, err := auto.Tick(ctx, now.Add(time.Hour), nil); err == nil || fixture.stages != 2 {
		t.Fatalf("next interval: err = %v, release checks = %d", err, fixture.stages)
	}
}

func TestAutoDoesNothingWhileThePolicyIsOffOrTheBuildIsNotARelease(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "digest-v1.0.0", published: "v1.0.1"}
	off := fixture.start(now, true)
	if restart, err := off.Tick(ctx, now, func() bool { return false }); err != nil || restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	source := fixture.start(now, true)
	source.release = false
	if restart, err := source.Tick(ctx, now, nil); err != nil || restart {
		t.Fatalf("restart = %t, err = %v", restart, err)
	}
	if fixture.stages != 0 || fixture.diskVersion != "v1.0.0" {
		t.Fatalf("release checks = %d, installed = %s", fixture.stages, fixture.diskVersion)
	}
	if got, want := fixture.phases(), []string{"running v1.0.0>"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
}

func TestAutoWaitsForIdleBeforeInstalling(t *testing.T) {
	ctx, now := context.Background(), time.Unix(1000, 0)
	fixture := &autoFixture{state: memoryState{}, diskVersion: "v1.0.0", disk: "old", published: "v1.0.1"}
	auto := fixture.start(now, true)
	idle := false
	hold := func() (bool, error) { return idle, nil }
	if restart, err := auto.TickWhenIdle(ctx, now, nil, hold); err != nil || restart || fixture.stages != 0 {
		t.Fatalf("busy worker: restart=%t checks=%d err=%v", restart, fixture.stages, err)
	}
	if got := fixture.phases(); !reflect.DeepEqual(got, []string{"running v1.0.0>"}) {
		t.Fatalf("busy worker reports = %v", got)
	}
	idle = true
	if restart, err := auto.TickWhenIdle(ctx, now.Add(time.Second), nil, hold); err != nil || !restart || fixture.diskVersion != fixture.published {
		t.Fatalf("idle worker: restart=%t installed=%s err=%v", restart, fixture.diskVersion, err)
	}
}
