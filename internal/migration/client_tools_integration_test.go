//go:build integration

package migration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/assets"
	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/envgen"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/secrets"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

const (
	// Stands in for the Bitnami image, which is no longer published: same pg_dump 11.
	migfixSourceImage = "postgres:11"
	migfixTargetImage = "timescale/timescaledb:latest-pg15"
)

// joinedExecutor runs the argv built by the installer inside the network of one
// test server, so that no server publishes or listens on a host port.
type joinedExecutor struct{ server string }

func (e joinedExecutor) Run(ctx context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	args := slices.Clone(spec.Args)
	for i := range args {
		switch {
		case args[i] == "host" && i > 0 && args[i-1] == "--network":
			args[i] = "container:" + e.server
		case args[i] == "/opt/bitnami/postgresql/bin/pg_dump":
			args[i] = "pg_dump"
		case args[i] == string(PostgreSQL11Image):
			args[i] = migfixSourceImage
		}
	}
	spec.Args = args
	return OSBinaryExecutor{}.Run(ctx, spec, stdout)
}

// TestMigrationRecoveryAndImagesIntegration checks the readiness probe and the
// image check against real Docker.
func TestMigrationRecoveryAndImagesIntegration(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ALICE_MIGRATION_INTEGRATION") != "1" {
		t.Skip("requires Linux and ALICE_MIGRATION_INTEGRATION=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	start := func(name, script string) {
		t.Cleanup(func() { integrationCleanup("rm", "--force", "--volumes", name) })
		if err := exec.CommandContext(ctx, "docker", "run", "--detach", "--name", name, "--network", "none", "--env", "POSTGRES_HOST_AUTH_METHOD=trust", "--entrypoint", "sh", string(PostgreSQLClientImage), "-c", script).Run(); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
	}
	id := integrationFixtureID(t)
	slow, never := "alice-migfix-slow-"+id, "alice-migfix-never-"+id
	start(never, "sleep 600")
	start(slow, "sleep 8; exec docker-entrypoint.sh postgres")
	began := time.Now()
	if err := (DockerLegacyContainerController{Executor: joinedExecutor{slow}}).WaitAccepting(ctx, "127.0.0.1", 5432); err != nil {
		t.Fatalf("WaitAccepting() error = %v", err)
	}
	if waited := time.Since(began); waited < 7*time.Second {
		t.Fatalf("answered after %s, before PostgreSQL started", waited)
	}
	short, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := (DockerLegacyContainerController{Executor: joinedExecutor{never}}).WaitAccepting(short, "127.0.0.1", 5432); err == nil {
		t.Fatal("a server that never started was accepted")
	}

	directory := t.TempDir()
	if _, err := workspace.EnsureAuthFiles(directory, true); err != nil {
		t.Fatal(err)
	}
	templater := envgen.Templater{}
	rendered, err := templater.Render(assets.EnvExample, envgen.Input{Workspace: "migfix", Arch: platform.ArchAMD64})
	if err != nil {
		t.Fatal(err)
	}
	composeFile, envFile := filepath.Join(directory, "docker-compose.yml"), filepath.Join(directory, "target")
	absent := strings.Replace(string(assets.DockerComposeYAML), "timescale/timescaledb:latest-pg15", "alice-migfix.invalid/absent:1", 1)
	for path, data := range map[string][]byte{composeFile: []byte(absent), envFile: rendered} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runner := compose.NewCLICompose(&platform.OSCommandRunner{}, &platform.OSStreamingCommandRunner{})
	progress := make(chan compose.PullProgressMsg, 1024)
	if err := runner.Pull(ctx, []string{composeFile}, envFile, []string{compose.PostgreSQLService}, progress); err == nil {
		t.Fatal("pull of an image no registry serves succeeded")
	}
	missing, err := runner.MissingImages(ctx, []string{composeFile}, envFile, []string{compose.PostgreSQLService})
	if err != nil || len(missing) != 1 || missing[0] != "alice-migfix.invalid/absent:1" {
		t.Fatalf("MissingImages() = %v, %v", missing, err)
	}
}

// absentImageExecutor asks Docker for an image no registry can serve.
type absentImageExecutor struct{}

func (absentImageExecutor) Run(ctx context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	args := slices.Clone(spec.Args)
	for i := range args {
		if args[i] == string(PostgreSQLClientImage) {
			args[i] = "alice-migfix.invalid/absent:1"
		}
	}
	spec.Args = args
	return OSBinaryExecutor{}.Run(ctx, spec, stdout)
}

// TestMigrationClientToolsIntegration runs the commands the installer builds
// against a real PostgreSQL 11 source and a real TimescaleDB 15 target.
func TestMigrationClientToolsIntegration(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ALICE_MIGRATION_INTEGRATION") != "1" {
		t.Skip("requires Linux and ALICE_MIGRATION_INTEGRATION=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	templater := envgen.Templater{PasswordGen: secrets.CryptoRandGenerator{}}
	rendered, err := templater.Render(assets.EnvExample, envgen.Input{Workspace: "migfix", Arch: platform.ArchAMD64, Ports: envgen.PortsConfig{PostgresPort: 5432}, GeneratePassword: true})
	if err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(envPath, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	password := ""
	for _, line := range strings.Split(string(rendered), "\n") {
		if value, found := strings.CutPrefix(line, "POSTGRES_PASSWORD="); found {
			password = value
		}
	}
	cfg, err := (workspace.TargetEnvFileReader{}).ReadTargetDatabase(ctx, envPath)
	if err != nil {
		t.Fatalf("generated target configuration rejected: %v", err)
	}

	id := integrationFixtureID(t)
	source, target := "alice-migfix-src-"+id, "alice-migfix-dst-"+id
	start := func(name, user, database, image string, extra ...string) {
		t.Cleanup(func() { integrationCleanup("rm", "--force", "--volumes", name) })
		// The password travels in the environment only, never in argv.
		args := []string{"run", "--detach", "--name", name, "--network", "none",
			"--env", "POSTGRES_USER=" + user, "--env", "POSTGRES_DB=" + database, "--env", "POSTGRES_PASSWORD"}
		cmd := exec.CommandContext(ctx, "docker", append(append(args, extra...), image)...)
		cmd.Env = append(os.Environ(), "POSTGRES_PASSWORD="+password)
		if err := cmd.Run(); err != nil {
			t.Fatalf("start %s: %v", image, err)
		}
		// TCP only: the temporary server of the first start answers on the unix socket.
		for exec.CommandContext(ctx, "docker", "exec", name, "pg_isready", "--host=127.0.0.1", "--username="+user).Run() != nil {
			if ctx.Err() != nil {
				t.Fatalf("%s did not become ready", image)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	start(source, "guardian", "legacy_app", migfixSourceImage)
	// Password on the loopback too: "trust" would hide a lost password.
	start(target, cfg.User, cfg.Database, migfixTargetImage, "--env", "POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256")
	query := func(server, user, database, sql string) string {
		var out, errOut bytes.Buffer
		cmd := exec.CommandContext(ctx, "docker", "exec", server, "psql", "--username="+user, "--dbname="+database, "--set=ON_ERROR_STOP=1", "--tuples-only", "--no-align", "--command="+sql)
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			t.Fatalf("psql %q: %s", sql, errOut.String())
		}
		return strings.TrimSpace(out.String())
	}
	query(source, "guardian", "legacy_app", "CREATE TABLE people (id serial PRIMARY KEY, name text NOT NULL); INSERT INTO people (name) VALUES ('a'), ('b'), ('c');")
	// Thousands of archive entries; batches keep each transaction within the lock table.
	for first := 1; first <= 1000; first += 200 {
		query(source, "guardian", "legacy_app", fmt.Sprintf("DO $$ BEGIN FOR i IN %d..%d LOOP EXECUTE format('CREATE TABLE bulk_%%s (id serial PRIMARY KEY, name text UNIQUE, at timestamptz DEFAULT now()); CREATE INDEX ON bulk_%%s (at)', i, i); END LOOP; END $$;", first, first+199))
	}
	query(target, cfg.User, cfg.Database, "CREATE TABLE fresh_install (id integer); INSERT INTO fresh_install VALUES (7);")

	validator := PostgreSQLArchiveValidator{Executor: joinedExecutor{target}, Timeout: 2 * time.Minute}

	if err := validator.Prepare(ctx); err != nil {
		t.Fatalf("client image check: %v", err)
	}
	if err := (PostgreSQLArchiveValidator{Executor: absentImageExecutor{}}).Prepare(ctx); err == nil {
		t.Fatal("an image that cannot be pulled was accepted")
	}

	// Legacy backup, exactly as built for the client.
	legacyConfig := ResolvedConfig{Environment: EnvironmentProduction, Dialect: DialectPostgreSQL, Database: "legacy_app", Username: "guardian", Host: "127.0.0.1", Port: 5432, password: newSecret(password)}
	credential, err := (CredentialTransport{TempRoot: t.TempDir()}).Prepare(legacyConfig)
	if err != nil {
		t.Fatal(err)
	}
	run, err := BuildHelperDump(HelperDumpRequest{GOOS: "linux", Container: ContainerIdentity{ID: strings.Repeat("a", 64), Image: PostgreSQL11Image}, Config: legacyConfig, Credential: credential})
	if err != nil {
		t.Fatal(err)
	}
	legacyDump := filepath.Join(t.TempDir(), "legacy.dump")
	file, err := os.OpenFile(legacyDump, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := (DatabaseSpaceCheck{Executor: joinedExecutor{source}}).Check(ctx, legacyConfig, credential, t.TempDir()); err != nil {
		t.Fatalf("space check: %v", err)
	}
	result := RunHelper(ctx, joinedExecutor{source}, run, credential, file)
	if err := file.Close(); err != nil || result.Outcome != ProcessSucceeded {
		t.Fatalf("legacy dump = %#v, %v", result, err)
	}
	if err := validator.Validate(ctx, legacyDump); err != nil {
		t.Errorf("legacy archive validation: %v", err)
	}

	reachability := PostgreSQLReachabilityAdapter{Executor: joinedExecutor{target}, Prepare: func(_ context.Context, cfg workspace.TargetDatabaseConfig) (CredentialFile, error) {
		return PrepareTargetCredential(CredentialTransport{TempRoot: t.TempDir()}, cfg)
	}}
	if err := reachability.Reachable(ctx, cfg); err != nil {
		t.Fatalf("target reachability: %v", err)
	}

	// Rollback backup of the fresh target, into a destination written with a slash.
	rollbackAdapter := TargetRollbackBackupAdapter{Executor: joinedExecutor{target}, Credentials: CredentialTransport{TempRoot: t.TempDir()}}
	creator := TargetRollbackBackupCreator{Validator: validator, OperationID: func() (string, error) { return "migfix-" + id, nil }, Stage: rollbackAdapter.stage}
	rollback, err := creator.CreateValidated(ctx, cfg, t.TempDir()+"/")
	if err != nil {
		t.Fatalf("target rollback backup: %v", err)
	}

	replacement := TargetReplacementAdapter{Executor: joinedExecutor{target}, Prepare: reachability.Prepare, Timeout: 2 * time.Minute}
	evidence, _, err := replacement.Replace(ctx, cfg, ValidatedBackup{ref: BackupRef{DumpPath: legacyDump}})
	if err != nil || !databaseValid(evidence) {
		t.Fatalf("restore of the legacy archive: %#v, %v", evidence, err)
	}
	if got := query(target, cfg.User, cfg.Database, "SELECT count(*) FROM pg_indexes WHERE tablename LIKE 'bulk\\_%'"); got != "3000" {
		t.Fatalf("restored indexes = %q", got)
	}
	if got := query(target, cfg.User, cfg.Database, "SELECT string_agg(name, ',' ORDER BY id) FROM people"); got != "a,b,c" {
		t.Fatalf("restored rows = %q", got)
	}
	if _, _, err := replacement.Replace(ctx, cfg, rollback); err != nil {
		t.Fatalf("restore of the rollback archive: %v", err)
	}
	if got := query(target, cfg.User, cfg.Database, "SELECT id FROM fresh_install"); got != "7" {
		t.Fatalf("rolled back rows = %q", got)
	}
}
