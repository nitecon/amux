package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

// Phases of an auto-update report.
const (
	PhaseRunning    = "running"    // a process started on this version
	PhaseAttempt    = "attempt"    // a newer release is being installed
	PhaseInstalled  = "installed"  // the release is installed; the process still runs the old binary
	PhaseFailed     = "failed"     // the check, the install, or the restart did not succeed
	PhaseRestarting = "restarting" // the process is leaving for the installed binary
	PhaseRestarted  = "restarted"  // the process came back on the installed binary
)

// Report is one auto-update record that a process sends to its gateway.
// Operation is the same for every report about one version transition.
type Report struct {
	ID        string `json:"id"`
	Operation string `json:"operation,omitempty"`
	Role      string `json:"role"`
	Hostname  string `json:"hostname"`
	Phase     string `json:"phase"`
	From      string `json:"from"`
	To        string `json:"to,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Status is a report and when the gateway accepted it.
type Status struct {
	Report
	At int64 `json:"at"`
}

// Overview is what a gateway knows about auto update in its fleet.
type Overview struct {
	AutoUpdate bool `json:"auto_update"`
	// Installations holds the latest report of every installation that has reported.
	Installations []Status `json:"installations"`
	// Events holds the newest reports still in the gateway's event journal, newest first.
	Events []Status `json:"events"`
}

// AutoState stores the restart record so that it outlives the process. An
// unset key reads as the empty string.
type AutoState interface {
	Setting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

// restartRecord is committed before a process leaves for a new binary. The
// next process uses it to report the outcome, and to never leave twice for a
// binary it did not come back on.
type restartRecord struct {
	Operation  string `json:"operation"`
	From       string `json:"from"`
	FromDigest string `json:"from_digest"`
	To         string `json:"to"`
	ToDigest   string `json:"to_digest"`
	Settled    bool   `json:"settled,omitempty"`
}

// Auto keeps one long-running process on the installed release. A process is
// out of date when the executable on disk differs from the one it started from.
// With install set, Auto also installs a newer published release itself.
type Auto struct {
	role, hostname, executable string
	digest, version            string
	release, install           bool
	state                      AutoState
	report                     func(context.Context, Report) error
	stage                      func(context.Context, string) (string, UpdateInfo, error)
	apply                      func(string, string) (Build, error)
	onDisk                     func() (string, string, error)
	next                       time.Time
	every                      time.Duration
	resumed                    bool
	pending                    *restartRecord
}

// NewAuto identifies the running executable. Only a verified release
// installation installs updates; any other build just follows its executable.
func NewAuto(role string, install bool, state AutoState, report func(context.Context, Report) error) (*Auto, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, err
	}
	digest, err := fileSHA256(executable)
	if err != nil {
		return nil, fmt.Errorf("identify running amux binary: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	first, err := time.ParseDuration(firstCheck)
	if err != nil {
		return nil, err
	}
	every, err := time.ParseDuration(checkInterval)
	if err != nil {
		return nil, err
	}
	a := &Auto{role: role, hostname: hostname, executable: executable, digest: digest, install: install,
		state: state, report: report, stage: Stage, apply: Apply, next: time.Now().Add(first), every: every}
	a.onDisk = func() (string, string, error) {
		current, err := fileSHA256(executable)
		if err != nil {
			return "", "", err
		}
		version, _ := describeBuild(executable, current)
		return version, current, nil
	}
	a.version, a.release = describeBuild(executable, digest)
	return a, nil
}

// describeBuild names a binary by its release tag when BUILD.json beside it
// describes exactly that binary.
func describeBuild(executable, digest string) (string, bool) {
	if build, err := readInstalled(filepath.Dir(executable)); err == nil && (build.BinarySHA256 == digest || build.GUIBinarySHA256 == digest) {
		return build.Tag, true
	}
	return "build-" + digest[:12], false
}

// Version names the binary this process started from.
func (a *Auto) Version() string { return a.version }

// Tick runs a check when one is due and reports whether the process should
// restart. It keeps returning true until the process restarts, so the caller
// can wait for a safe moment and then call Restarting. A due check is skipped
// when enabled, the host's current policy, reports false; nil always checks.
func (a *Auto) Tick(ctx context.Context, now time.Time, enabled func() bool) (bool, error) {
	return a.TickWhenIdle(ctx, now, enabled, nil)
}

// TickWhenIdle defers a due installation until the caller can hold worker turns.
func (a *Auto) TickWhenIdle(ctx context.Context, now time.Time, enabled func() bool, hold func() (bool, error)) (bool, error) {
	if a.pending != nil {
		if hold != nil {
			return hold()
		}
		return true, nil
	}
	if now.Before(a.next) {
		return false, nil
	}
	// A failure waits for the next interval like any other check.
	if enabled != nil && !enabled() {
		a.next = now.Add(a.every)
		return false, nil
	}
	if err := a.resume(ctx); err != nil {
		a.next = now.Add(a.every)
		return false, err
	}
	if hold != nil {
		if held, err := hold(); err != nil || !held {
			return false, err
		}
	}
	a.next = now.Add(a.every)
	err := a.check(ctx)
	return a.pending != nil, err
}

func (a *Auto) check(ctx context.Context) error {
	version, digest, err := a.onDisk()
	if err != nil {
		return err
	}
	if digest == a.digest {
		if !a.install || !a.release {
			return nil
		}
		archive, info, err := a.stage(ctx, a.executable)
		if err != nil {
			return a.failed(ctx, "", err)
		}
		if !info.Available {
			return nil
		}
		a.send(ctx, Report{Phase: PhaseAttempt, To: info.Version})
		if _, err := a.apply(a.executable, archive); err != nil {
			return a.failed(ctx, info.Version, err)
		}
		a.send(ctx, Report{Phase: PhaseInstalled, To: info.Version})
		if version, digest, err = a.onDisk(); err != nil {
			return err
		}
		if digest == a.digest {
			return a.failed(ctx, info.Version, errors.New("the installed release left the running binary unchanged"))
		}
	}
	record, err := a.record(ctx)
	if err != nil {
		return err
	}
	if record != nil && record.ToDigest == digest {
		// A process already left for this binary and this one is still not it.
		return nil
	}
	a.pending = &restartRecord{Operation: a.operation(version), From: a.version, FromDigest: a.digest, To: version, ToDigest: digest}
	return nil
}

// Restarting commits the restart record. Call it immediately before the
// process stops; do not stop when it fails.
func (a *Auto) Restarting(ctx context.Context) error {
	if a.pending == nil {
		return errors.New("no update restart is pending")
	}
	raw, err := json.Marshal(a.pending)
	if err != nil {
		return err
	}
	if err := a.state.SetSetting(ctx, a.key(), string(raw)); err != nil {
		return fmt.Errorf("record update restart: %w", err)
	}
	a.send(ctx, Report{ID: phaseID(a.pending.Operation, PhaseRestarting), Phase: PhaseRestarting, To: a.pending.To})
	return nil
}

// resume reports how the previous process's restart ended. It runs once per
// process and is retried until the report is accepted.
func (a *Auto) resume(ctx context.Context) error {
	if a.resumed {
		return nil
	}
	record, err := a.record(ctx)
	if err != nil {
		return err
	}
	report := Report{ID: uuid.NewString(), Role: a.role, Hostname: a.hostname, Phase: PhaseRunning, From: a.version}
	settled := ""
	switch {
	case record == nil:
	case record.ToDigest == a.digest:
		report = Report{ID: phaseID(record.Operation, PhaseRestarted), Operation: record.Operation, Role: a.role, Hostname: a.hostname,
			Phase: PhaseRestarted, From: record.From, To: record.To}
	case record.Settled:
		settled = "kept"
	default:
		report = Report{ID: phaseID(record.Operation, PhaseFailed), Operation: record.Operation, Role: a.role, Hostname: a.hostname,
			Phase: PhaseFailed, From: record.From, To: record.To,
			Error: fmt.Sprintf("restarted on %s instead of %s; not restarting again for this release", a.version, record.To)}
		record.Settled = true
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		settled = string(raw)
	}
	if err := a.report(ctx, report); err != nil {
		return fmt.Errorf("report update state: %w", err)
	}
	if record != nil && settled != "kept" {
		if err := a.state.SetSetting(ctx, a.key(), settled); err != nil {
			return err
		}
	}
	a.resumed = true
	return nil
}

func (a *Auto) record(ctx context.Context) (*restartRecord, error) {
	raw, err := a.state.Setting(ctx, a.key())
	if err != nil || raw == "" {
		return nil, err
	}
	var record restartRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, fmt.Errorf("read update restart record: %w", err)
	}
	return &record, nil
}

func (a *Auto) failed(ctx context.Context, to string, cause error) error {
	a.send(ctx, Report{Phase: PhaseFailed, To: to, Error: cause.Error()})
	return cause
}

// send reports progress. The update does not depend on its delivery.
func (a *Auto) send(ctx context.Context, report Report) {
	if report.ID == "" {
		report.ID = uuid.NewString()
	}
	report.Role, report.Hostname, report.From = a.role, a.hostname, a.version
	if report.To != "" {
		report.Operation = a.operation(report.To)
	}
	_ = a.report(ctx, report)
}

func (a *Auto) key() string { return "update." + a.role + ".restart" }

func (a *Auto) operation(to string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("amux-update\x00"+a.role+"\x00"+a.hostname+"\x00"+a.digest+"\x00"+to)).String()
}

func phaseID(operation, phase string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(operation+"\x00"+phase)).String()
}

// InstalledVersion returns the release tag of the installation holding
// executable, or the empty string when it is not a verified release.
func InstalledVersion(executable string) string {
	digest, err := fileSHA256(executable)
	if err != nil {
		return ""
	}
	if version, release := describeBuild(executable, digest); release {
		return version
	}
	return ""
}
