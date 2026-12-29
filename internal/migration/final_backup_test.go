package migration

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type handoffFinal struct {
	events *[]string
	err    error
}

func (f *handoffFinal) Take(context.Context, BackupRef) (BackupRef, error) {
	if f.events != nil {
		*f.events = append(*f.events, "final")
	}
	if f.err != nil {
		return BackupRef{}, f.err
	}
	return BackupRef{DumpPath: "/opt/alice/backups/final.dump"}, nil
}

func finalCoordinator(events *[]string, final *handoffFinal, container *handoffContainer) PreInstallMigrationCoordinator {
	final.events, container.events = events, events
	return PreInstallMigrationCoordinator{Legacy: &handoffBackup{events: events}, PM2: &handoffQuiescer{events: events, stopped: acknowledgedQuiescence()}, Container: container, Final: final}
}

func TestBeginTakesTheFinalCopyBetweenPM2AndPostgreSQL(t *testing.T) {
	events := []string{}
	coordinator := finalCoordinator(&events, &handoffFinal{}, &handoffContainer{})
	lease, err := coordinator.Begin(context.Background(), BackupRef{}, strings.Repeat("a", 64), DispositionStop)
	if err != nil || lease.Final.DumpPath != "/opt/alice/backups/final.dump" {
		t.Fatalf("lease = %#v, err = %v", lease, err)
	}
	if got := strings.Join(events, ","); got != "backup,quiesce,final,stop" {
		t.Fatalf("events = %q", got)
	}
}

func TestBeginRestartsPM2AndLeavesPostgreSQLWhenTheFinalCopyFails(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		code string
	}{
		"dump":          {errors.New("boom"), FinalBackupFailedCode},
		"other clients": {FinalBackupError{Code: OtherClientsCode, Detail: "report (psql)"}, OtherClientsCode},
	} {
		t.Run(name, func(t *testing.T) {
			events := []string{}
			coordinator := finalCoordinator(&events, &handoffFinal{err: tt.err}, &handoffContainer{})
			lease, err := coordinator.Begin(context.Background(), BackupRef{}, strings.Repeat("a", 64), DispositionRemove)
			var failed FinalBackupError
			if lease != nil || !errors.As(err, &failed) || failed.Code != tt.code {
				t.Fatalf("lease = %#v, err = %v", lease, err)
			}
			if got := strings.Join(events, ","); got != "backup,quiesce,final,pm2-recover" {
				t.Fatalf("events = %q", got)
			}
		})
	}
}

func TestBeginKeepsALeaseWhenPM2CannotBeRestartedAfterAFailedCopy(t *testing.T) {
	events := []string{}
	coordinator := finalCoordinator(&events, &handoffFinal{err: errors.New("boom")}, &handoffContainer{})
	coordinator.PM2.(*handoffQuiescer).recoveryErr = errors.New("still stopped")
	lease, err := coordinator.Begin(context.Background(), BackupRef{}, strings.Repeat("a", 64), DispositionStop)
	var failed FinalBackupError
	if lease == nil || !lease.pm2Only || !errors.As(err, &failed) {
		t.Fatalf("lease = %#v, err = %v", lease, err)
	}
}

func TestTheContainerIsRemovedOnlyAfterASuccessfulMigration(t *testing.T) {
	id := strings.Repeat("a", 64)
	source := BackupRef{SourceHost: "127.0.0.1", SourcePort: 5435}
	events := []string{}
	coordinator := finalCoordinator(&events, &handoffFinal{}, &handoffContainer{})
	lease, err := coordinator.Begin(context.Background(), source, id, DispositionRemove)
	if err != nil || strings.Join(events, ",") != "backup,quiesce,final,stop" {
		t.Fatalf("events = %v, err = %v", events, err)
	}
	events = events[:0]
	if err := coordinator.CompleteSuccess(lease); err != nil || strings.Join(events, ",") != "disable-restart,pm2-save,remove" {
		t.Fatalf("success events = %v, err = %v", events, err)
	}

	lease, err = coordinator.Begin(context.Background(), source, id, DispositionRemove)
	if err != nil {
		t.Fatal(err)
	}
	events = events[:0]
	recovery, err := coordinator.CompleteFailure(lease)
	if got := strings.Join(events, ","); err != nil || got != "container-recover,wait 127.0.0.1:5435,pm2-recover" {
		t.Fatalf("failure events = %q, recovery = %#v, err = %v", got, recovery, err)
	}

	container := &handoffContainer{}
	coordinator = finalCoordinator(&events, &handoffFinal{}, container)
	lease, err = coordinator.Begin(context.Background(), source, id, DispositionRemove)
	if err != nil {
		t.Fatal(err)
	}
	container.applyErr = errors.New("rm failed")
	if err := coordinator.CompleteSuccess(lease); err != nil || len(lease.Retirement.Pending) != 1 {
		t.Fatalf("CompleteSuccess() = %v, %+v", err, lease.Retirement)
	}
}

type clientsExecutor struct {
	clients []string // answer of each session query, the last one repeating
	queries int
	dumps   int
}

func (e *clientsExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	switch {
	case slices.Contains(spec.Args, "psql"):
		if len(e.clients) > 0 {
			_, _ = io.WriteString(stdout, e.clients[min(e.queries, len(e.clients)-1)])
		}
		e.queries++
	case slices.Contains(spec.Args, "--format=custom"):
		e.dumps++
		_, _ = io.WriteString(stdout, "final dump")
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestFinalLegacyBackupRefusesOtherClientsAndCopiesAgain(t *testing.T) {
	for _, tt := range []struct {
		name    string
		clients []string
		dumps   int
		code    string
	}{
		{"alone", []string{""}, 1, ""},
		{"a client closing late", []string{"app (node)\n", ""}, 1, ""},
		{"a client stays", []string{"report (psql)\n"}, 0, OtherClientsCode},
		{"a client arrives during the dump", []string{"", "report (psql)\n"}, 1, OtherClientsCode},
	} {
		t.Run(tt.name, func(t *testing.T) {
			destination := filepath.Join(secureTempDir(t), "backups")
			action := testBackupAction(t, nil)
			executor := &clientsExecutor{clients: tt.clients}
			action.Executor = executor
			action.Resolver = freshResolver{}
			// The first copy measured the room for this one.
			action.Space = spaceFunc(func() error { return errors.New("measured again") })
			final := FinalLegacyBackup{Action: action, Destination: destination, DrainLimit: 50 * time.Millisecond, DrainInterval: time.Millisecond}
			ref, err := final.Take(context.Background(), BackupRef{Environment: EnvironmentProduction})
			if executor.dumps != tt.dumps {
				t.Fatalf("dumps = %d, err = %v", executor.dumps, err)
			}
			if tt.code != "" {
				var failed FinalBackupError
				if !errors.As(err, &failed) || failed.Code != tt.code || !strings.Contains(failed.Detail, "report (psql)") || ref != (BackupRef{}) {
					t.Fatalf("ref = %+v, err = %v", ref, err)
				}
				return
			}
			if err != nil || ref.SourceHost != "127.0.0.1" || ref.SourcePort != 5432 || ref.Environment != EnvironmentProduction {
				t.Fatalf("ref = %+v, err = %v", ref, err)
			}
			if data := mustReadFile(t, ref.DumpPath); string(data) != "final dump" {
				t.Fatalf("dump = %q", data)
			}
		})
	}
}

// freshResolver returns a new secret each time, as reading the legacy file does.
type freshResolver struct{}

func (freshResolver) Resolve(context.Context, ConfigRequest) (ResolvedConfig, error) {
	return testProcessConfig(processSecretSentinel), nil
}

func TestBackupValidationDoesNotLoadTheDumpIntoMemory(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "legacy.dump")
	writeBackupPair(t, dump, strings.Repeat("d", 32<<20))
	ref := backupRefFor(t, dump)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if !validRestoreBackup(ref) {
		t.Fatal("validRestoreBackup() = false")
	}
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("checking a 32 MiB dump allocated %d bytes", allocated)
	}
}
