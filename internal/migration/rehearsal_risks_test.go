package migration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type chunkedListingExecutor struct{ entries int }

func (e chunkedListingExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	if spec.Args[0] == "rm" {
		return ProcessResult{Outcome: ProcessSucceeded}
	}
	var built strings.Builder
	built.WriteString("; Archive created\n;\n")
	for i := range e.entries {
		fmt.Fprintf(&built, "%d; 1259 %d TABLE public table_%d alice\n", i+1, 16000+i, i)
	}
	listing := built.String()
	// Chunks cut lines anywhere, as a pipe does.
	for len(listing) > 0 {
		size := min(len(listing), 1000)
		if _, err := stdout.Write([]byte(listing[:size])); err != nil {
			return ProcessResult{Outcome: ProcessFailed}
		}
		listing = listing[size:]
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestArchiveValidatorReadsAListingOfThousandsOfObjects(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "staged.dump.part")
	if err := os.WriteFile(dump, []byte(strings.Repeat("d", minimumArchiveBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (PostgreSQLArchiveValidator{Executor: chunkedListingExecutor{entries: 20000}}).Validate(context.Background(), dump); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

// Through the real executor, as in production: the listing must not pile up in memory.
func TestArchiveValidatorDoesNotKeepALargeListingInMemory(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "staged.dump.part")
	if err := os.WriteFile(dump, []byte(strings.Repeat("d", minimumArchiveBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	docker := "#!/bin/sh\n[ \"$1\" = run ] || exit 0\nprintf '; Archive created\\n'\n" +
		"exec /usr/bin/awk 'BEGIN{for(i=1;i<=400000;i++) printf \"%d; 1259 %d TABLE public t%d alice\\n\", i, i, i}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(docker), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := (PostgreSQLArchiveValidator{Executor: OSBinaryExecutor{}}).Validate(context.Background(), dump); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<20 {
		t.Fatalf("validating a listing of about 17 MB allocated %d bytes", allocated)
	}
}

func TestEveryTargetCredentialHasThePasswordUntilTheConfigIsReleased(t *testing.T) {
	cfg := targetRestoreConfig(t)
	shared := cfg
	for use := 1; use <= 3; use++ {
		credential, err := PrepareTargetCredential(CredentialTransport{TempRoot: t.TempDir()}, cfg)
		if err != nil {
			t.Fatalf("use %d: %v", use, err)
		}
		if data := mustReadFile(t, credential.HostPath()); !strings.HasSuffix(string(data), ":"+replacementSecret+"\n") {
			t.Fatalf("use %d lost the password", use)
		}
		_ = credential.Cleanup()
	}
	cfg.Release()
	if _, err := PrepareTargetCredential(CredentialTransport{TempRoot: t.TempDir()}, cfg); err == nil {
		t.Fatal("released configuration still writes a credential")
	}
	// Copies share the bytes: they must be zero, not merely unreachable.
	credential, err := PrepareTargetCredential(CredentialTransport{TempRoot: t.TempDir()}, shared)
	if err == nil {
		defer credential.Cleanup()
		if strings.Contains(string(mustReadFile(t, credential.HostPath())), replacementSecret) {
			t.Fatal("password bytes survive Release")
		}
	}
}

type spaceExecutor struct {
	size, root, df string
	specs          []ProcessSpec
}

func (e *spaceExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	e.specs = append(e.specs, spec)
	output := e.df
	switch {
	case spec.Args[0] == "info":
		output = e.root
	case slices.Contains(spec.Args, "psql"):
		output = e.size
	}
	if output == "" {
		return ProcessResult{Outcome: ProcessFailed}
	}
	_, _ = io.WriteString(stdout, output)
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestDatabaseSpaceCheckAddsUpWhatEachFileSystemNeeds(t *testing.T) {
	const gib = 1 << 20 // df reports KiB
	df := func(backupDevice string, backupFree int, dataDevice string, dataFree int) string {
		return fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted on\n%s %d 0 %d 0%% /backups\n%s %d 0 %d 0%% /probe\n", backupDevice, 500*gib, backupFree*gib, dataDevice, 500*gib, dataFree*gib)
	}
	// A 10 GiB database: three backups are 30 GiB, the new data directory 11 GiB.
	for _, tt := range []struct {
		name string
		df   string
		want []string
	}{
		{"one file system fits", df("/dev/sda1", 41, "/dev/sda1", 41), nil},
		{"one file system short", df("/dev/sda1", 40, "/dev/sda1", 40), []string{"41.0 GiB free", "40.0 GiB", "/opt/alice/backups", "/var/lib/docker"}},
		{"two file systems fit", df("/dev/sda1", 30, "/dev/sdb1", 11), nil},
		{"backups short", df("/dev/sda1", 29, "/dev/sdb1", 100), []string{"/opt/alice/backups needs 30.0 GiB free", "29.0 GiB"}},
		{"data short", df("/dev/sda1", 100, "/dev/sdb1", 10), []string{"/var/lib/docker needs 11.0 GiB free", "10.0 GiB"}},
		{"not measurable", "", []string{"could not be measured"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			credential := replacementCredential(t)
			defer credential.Cleanup()
			executor := &spaceExecutor{size: fmt.Sprintf("%d\n", int64(10)<<30), root: "/var/lib/docker\n", df: tt.df}
			_, err := DatabaseSpaceCheck{Executor: executor}.Check(context.Background(), testProcessConfig(""), credential, "/opt/alice/backups")
			if tt.want == nil {
				if err != nil {
					t.Fatalf("Check() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Check() accepted too little space")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("message %q lacks %q", err, want)
				}
			}
		})
	}
}

type spaceFunc func() error

func (f spaceFunc) Check(context.Context, ResolvedConfig, CredentialFile, string) (int64, error) {
	return 0, f()
}

func TestBackupActionStopsBeforeTheDumpWhenSpaceIsShort(t *testing.T) {
	destination := filepath.Join(secureTempDir(t), "backups")
	action := testBackupAction(t, []byte("custom\x00dump"))
	action.Space = spaceFunc(func() error { return errors.New("needs 31.0 GiB free") })
	plan, err := action.Preflight(context.Background(), BackupRequest{Destination: destination, SourceRoots: []string{secureTempDir(t)}})
	if err != nil {
		t.Fatal(err)
	}
	result := action.Run(context.Background(), plan)
	if result.Outcome != BackupPreconditionFailed || result.FailureCode.String() != "backup-disk-space" || result.Detail != "needs 31.0 GiB free" || result.DumpPath != "" {
		t.Fatalf("result = %#v", result)
	}
	if executor := action.Executor.(*backupFakeExecutor); executor.calls != 0 {
		t.Fatalf("docker ran %d times after the refusal", executor.calls)
	}
	if entries, err := os.ReadDir(destination); err != nil || len(entries) != 0 {
		t.Fatalf("destination = %v, %v", entries, err)
	}
}

func TestValidatedBackupResultKeepsTheSourceEndpoint(t *testing.T) {
	action := testBackupAction(t, []byte("custom\x00dump"))
	plan, err := action.Preflight(context.Background(), BackupRequest{Destination: filepath.Join(secureTempDir(t), "backups"), SourceRoots: []string{secureTempDir(t)}})
	if err != nil {
		t.Fatal(err)
	}
	if result := action.Run(context.Background(), plan); result.SourceHost != "127.0.0.1" || result.SourcePort != 5432 {
		t.Fatalf("result endpoint = %q:%d", result.SourceHost, result.SourcePort)
	}
}

func TestFailedMigrationStartsPM2OnlyWhenTheOldPostgreSQLAnswers(t *testing.T) {
	source := BackupRef{SourceHost: "127.0.0.1", SourcePort: 5435}
	for _, tt := range []struct {
		name      string
		container handoffContainer
		events    string
		recovered int
		code      string
	}{
		{"answers", handoffContainer{}, "stop,container-recover,wait 127.0.0.1:5435,pm2-recover", 1, ""},
		{"never answers", handoffContainer{waitErr: errors.New("timeout")}, "stop,container-recover,wait 127.0.0.1:5435", 0, LegacyPostgreSQLNotReadyCode},
		{"does not start", handoffContainer{recoveryErr: errors.New("port is allocated")}, "stop,container-recover", 0, LegacyPostgreSQLNotReadyCode},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events := []string{}
			container := tt.container
			container.events = &events
			quiescer := &handoffQuiescer{events: &events, stopped: acknowledgedQuiescence()}
			coordinator := PreInstallMigrationCoordinator{Final: &handoffFinal{}, Legacy: &handoffBackup{}, PM2: quiescer, Container: &container}
			lease, err := coordinator.Begin(context.Background(), source, strings.Repeat("a", 64), DispositionStop)
			if err != nil {
				t.Fatal(err)
			}
			events = events[1:] // quiesce
			recovery, _ := coordinator.CompleteFailure(lease)
			if got := strings.Join(events, ","); got != tt.events || quiescer.recoverCalls != tt.recovered || recovery.Code != tt.code {
				t.Fatalf("events = %q, recoveries = %d, code = %q", got, quiescer.recoverCalls, recovery.Code)
			}
		})
	}
}

type readinessExecutor struct {
	ready, calls int
	spec         ProcessSpec
}

func (e *readinessExecutor) Run(_ context.Context, spec ProcessSpec, _ io.Writer) ProcessResult {
	e.calls++
	e.spec = spec
	if e.ready == 0 || e.calls < e.ready {
		return ProcessResult{Outcome: ProcessFailed}
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestWaitAcceptingPollsOverTCPUpToItsLimit(t *testing.T) {
	executor := &readinessExecutor{ready: 3}
	controller := DockerLegacyContainerController{Executor: executor, PollInterval: time.Millisecond}
	if err := controller.WaitAccepting(context.Background(), "127.0.0.1", 5435); err != nil || executor.calls != 3 {
		t.Fatalf("WaitAccepting() = %v after %d calls", err, executor.calls)
	}
	if joined := strings.Join(executor.spec.Args, " "); !strings.Contains(joined, "--network host") || !strings.Contains(joined, "pg_isready --host=127.0.0.1 --port=5435") {
		t.Fatalf("probe = %q", joined)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	controller.Executor = &readinessExecutor{}
	if err := controller.WaitAccepting(ctx, "127.0.0.1", 5435); err == nil {
		t.Fatal("WaitAccepting() succeeded without an answer")
	}
}
