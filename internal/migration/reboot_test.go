package migration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/installation"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func TestSuccessKeepsTheOldSystemOffAfterAReboot(t *testing.T) {
	const restart = "sudo docker update --restart=no postgres_postgresql-master_1"
	const remove = "sudo docker rm postgres_postgresql-master_1"
	for _, tt := range []struct {
		name        string
		disposition ContainerDisposition
		disableErr  error
		saveErr     error
		applyErr    error
		noop        bool
		events      string
		pending     []string
	}{
		{name: "stop", events: "disable-restart,pm2-save"},
		{name: "remove", disposition: DispositionRemove, events: "disable-restart,pm2-save,remove"},
		{name: "nothing was stopped in PM2", noop: true, events: "disable-restart"},
		{name: "restart policy fails", disableErr: errors.New("x"), events: "disable-restart,pm2-save", pending: []string{restart}},
		{name: "save fails", saveErr: errors.New("x"), events: "disable-restart,pm2-save", pending: []string{"sudo pm2 save"}},
		{name: "all fail", disposition: DispositionRemove, disableErr: errors.New("x"), saveErr: errors.New("x"), applyErr: errors.New("x"), events: "disable-restart,pm2-save,remove", pending: []string{restart, "sudo pm2 save", remove}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events := []string{}
			container := &handoffContainer{disableErr: tt.disableErr}
			coordinator := finalCoordinator(&events, &handoffFinal{}, container)
			quiescer := coordinator.PM2.(*handoffQuiescer)
			quiescer.saveErr = tt.saveErr
			if tt.noop {
				quiescer.stopped = installation.PM2Quiescence{NoopVerified: true}
			}
			lease, err := coordinator.Begin(context.Background(), BackupRef{}, strings.Repeat("a", 64), tt.disposition)
			if err != nil {
				t.Fatal(err)
			}
			events = events[:0]
			container.applyErr = tt.applyErr
			if err := coordinator.CompleteSuccess(lease); err != nil {
				t.Fatalf("a finished migration stays good, got %v", err)
			}
			if got := strings.Join(events, ","); got != tt.events || !slices.Equal(lease.Retirement.Pending, tt.pending) || lease.Retirement.RestartPolicy != "always" {
				t.Fatalf("events = %q, retirement = %+v", got, lease.Retirement)
			}
		})
	}
}

type policyExecutor struct {
	output string
	specs  []string
}

func (e *policyExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	e.specs = append(e.specs, strings.Join(spec.Args, " "))
	if spec.Args[0] == "inspect" {
		_, _ = io.WriteString(stdout, e.output)
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestDisableRestartReturnsThePolicyItReplaces(t *testing.T) {
	id := strings.Repeat("a", 64)
	for output, want := range map[string]string{"always 0\n": "always", "unless-stopped 0\n": "unless-stopped", "on-failure 5\n": "on-failure:5", " 0\n": "no"} {
		executor := &policyExecutor{output: output}
		policy, err := (DockerLegacyContainerController{Executor: executor}).DisableRestart(context.Background(), id)
		if err != nil || policy != want || !slices.Equal(executor.specs, []string{"inspect --format {{.HostConfig.RestartPolicy.Name}} {{.HostConfig.RestartPolicy.MaximumRetryCount}} " + id, "update --restart=no " + id}) {
			t.Fatalf("policy = %q, err = %v, argv = %q", policy, err, executor.specs)
		}
	}
}

func TestStepsThatMoveDataGetTimeWithItsSize(t *testing.T) {
	for _, tt := range []struct {
		bytes int64
		want  time.Duration
	}{{0, 30 * time.Minute}, {429 << 20, 30 * time.Minute}, {4 << 30, 8192 * time.Second}} {
		if got := timeoutFor(tt.bytes); got != tt.want {
			t.Errorf("timeoutFor(%d) = %s, want %s", tt.bytes, got, tt.want)
		}
	}
	credential := replacementCredential(t)
	defer credential.Cleanup()
	dump := filepath.Join(t.TempDir(), "big.dump")
	if err := os.WriteFile(dump, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(dump, 4<<30); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildTargetReplacement(TargetReplacementRequest{Config: workspace.TargetDatabaseConfig{Host: "127.0.0.1", Port: 5432, User: "alice", Database: "alice"}, Credential: credential, DumpPath: dump})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Specs()[ReplacementRestoreArchive].Timeout; got != 8192*time.Second {
		t.Fatalf("restore timeout = %s", got)
	}
}

type timeoutExecutor struct{ dump time.Duration }

func (e *timeoutExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	if slices.Contains(spec.Args, "--format=custom") {
		e.dump = spec.Timeout
		_, _ = io.WriteString(stdout, "dump")
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

type sizedSpace int64

func (s sizedSpace) Check(context.Context, ResolvedConfig, CredentialFile, string) (int64, error) {
	return int64(s), nil
}

func TestDumpsGetTimeWithTheSizeOfTheData(t *testing.T) {
	destination := filepath.Join(secureTempDir(t), "backups")
	action := testBackupAction(t, nil)
	executor := &timeoutExecutor{}
	action.Executor, action.Timeout, action.Space = executor, 30*time.Minute, sizedSpace(4<<30)
	plan, err := action.Preflight(context.Background(), BackupRequest{Destination: destination, SourceRoots: []string{secureTempDir(t)}})
	if err != nil {
		t.Fatal(err)
	}
	if result := action.Run(context.Background(), plan); result.Outcome != BackupValidated || executor.dump != 8192*time.Second {
		t.Fatalf("first dump timeout = %s, outcome = %v", executor.dump, result.Outcome)
	}
	action.Resolver = freshResolver{}
	final := FinalLegacyBackup{Action: action, Destination: filepath.Join(secureTempDir(t), "backups")}
	if _, err := final.Take(context.Background(), BackupRef{Environment: EnvironmentProduction, Size: 4 << 30}); err != nil || executor.dump != 8192*time.Second {
		t.Fatalf("final dump timeout = %s, err = %v", executor.dump, err)
	}
}
