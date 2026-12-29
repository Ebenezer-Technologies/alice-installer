package migration

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func TestBuildTargetBackupDumpWritesTheArchiveToStdout(t *testing.T) {
	credential := replacementCredential(t)
	defer credential.Cleanup()
	spec, err := BuildTargetBackupDump(workspace.TargetDatabaseConfig{Host: "127.0.0.1", Port: 5432, User: "alice", Database: "alice"}, credential, "operation-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range spec.Args {
		// pg_dump takes "-" as a file name: nothing would reach stdout.
		if strings.HasPrefix(arg, "--file") || arg == "-f" {
			t.Fatalf("dump argv redirects the archive: %q", spec.Args)
		}
	}
}

func TestArchiveValidatorRejectsImplausiblySmallArchives(t *testing.T) {
	for name, size := range map[string]int{"empty": 0, "stub": 11, "below minimum": 255} {
		t.Run(name, func(t *testing.T) {
			dump := filepath.Join(t.TempDir(), "staged.dump.part")
			if err := os.WriteFile(dump, []byte(strings.Repeat("x", size)), 0o600); err != nil {
				t.Fatal(err)
			}
			executor := &validationFakeExecutor{listing: "; Archive created\n1; 0 0 TABLE public alice\n"}
			if err := (PostgreSQLArchiveValidator{Executor: executor}).Validate(context.Background(), dump); err == nil {
				t.Fatalf("Validate() accepted a %d byte archive", size)
			}
		})
	}
}

func TestTargetRollbackCreatorAcceptsDestinationWithTrailingSlash(t *testing.T) {
	destination := t.TempDir() + string(filepath.Separator)
	creator := TargetRollbackBackupCreator{
		Validator:   &recordingArchiveValidator{},
		OperationID: func() (string, error) { return "operation-slash", nil },
		Stage: func(_ context.Context, _ workspace.TargetDatabaseConfig, destination, _ string) (string, error) {
			path := filepath.Join(destination, ".target-rollback-operation-slash.part")
			return path, os.WriteFile(path, []byte("target archive"), 0o600)
		},
	}
	backup, err := creator.CreateValidated(context.Background(), workspace.TargetDatabaseConfig{}, destination)
	if err != nil {
		t.Fatalf("CreateValidated() error = %v", err)
	}
	if _, err := os.Stat(backup.ref.DumpPath); err != nil {
		t.Fatal(err)
	}
}

// clientExecutor scripts the Docker commands that obtain and check the client image.
type clientExecutor struct {
	present, pullable bool
	version           string
	calls             []string
}

func (e *clientExecutor) Run(_ context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	failed := ProcessResult{Outcome: ProcessFailed}
	switch {
	case spec.Args[0] == "image":
		e.calls = append(e.calls, "inspect")
		if !e.present {
			return failed
		}
	case spec.Args[0] == "pull":
		e.calls = append(e.calls, "pull")
		if !e.pullable {
			return failed
		}
		e.present = true
	case slices.Contains(spec.Args, "--version"):
		e.calls = append(e.calls, "check")
		_, _ = io.WriteString(stdout, e.version)
	case slices.Contains(spec.Args, "--list"):
		e.calls = append(e.calls, "list")
		_, _ = io.WriteString(stdout, "; Archive created\n1; 0 0 TABLE public alice\n")
	}
	return ProcessResult{Outcome: ProcessSucceeded}
}

func TestBackupActionObtainsTheClientImageBeforeTouchingAnything(t *testing.T) {
	const version = "pg_restore (PostgreSQL) 16.4\n"
	for _, tt := range []struct {
		name   string
		client clientExecutor
		calls  []string
		ok     bool
	}{
		{"already local", clientExecutor{present: true, version: version}, []string{"inspect", "check", "list"}, true},
		{"pulled", clientExecutor{pullable: true, version: version}, []string{"inspect", "pull", "check", "list"}, true},
		{"cannot be obtained", clientExecutor{version: version}, []string{"inspect", "pull"}, false},
		{"wrong client", clientExecutor{present: true, version: "pg_restore (PostgreSQL) 11.22\n"}, []string{"inspect", "check"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			destination := filepath.Join(secureTempDir(t), "backups")
			action := testBackupAction(t, []byte(strings.Repeat("d", 512)))
			client := tt.client
			action.Validator = PostgreSQLArchiveValidator{Executor: &client}
			plan, err := action.Preflight(context.Background(), BackupRequest{Destination: destination, SourceRoots: []string{secureTempDir(t)}})
			if err != nil {
				t.Fatal(err)
			}
			result := action.Run(context.Background(), plan)
			// Named cleanup of the list helper is not part of the sequence under test.
			calls := slices.DeleteFunc(client.calls, func(call string) bool { return call == "" })
			if !slices.Equal(calls, tt.calls) {
				t.Fatalf("docker calls = %v, want %v", calls, tt.calls)
			}
			if tt.ok {
				if result.Outcome != BackupValidated {
					t.Fatalf("result = %#v", result)
				}
				return
			}
			if result.Outcome != BackupPreconditionFailed || result.FailureCode != BackupFailureHelperPrecondition || result.Remediation != BackupRemediationHelperImage {
				t.Fatalf("result = %#v", result)
			}
			if _, err := os.Stat(destination); !os.IsNotExist(err) {
				t.Fatalf("destination was touched: %v", err)
			}
		})
	}
}
