//go:build integration

package migration

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
)

// daemon runs the installer's Docker commands against a private daemon, which
// can be restarted as a reboot would.
type daemon string

func (d daemon) args(args []string) []string {
	return append([]string{"exec", string(d), "docker"}, args...)
}

func (d daemon) Run(ctx context.Context, spec ProcessSpec, stdout io.Writer) ProcessResult {
	spec.Args = d.args(spec.Args)
	return OSBinaryExecutor{}.Run(ctx, spec, stdout)
}

type daemonCompose struct{ daemon }

func (d daemonCompose) Run(ctx context.Context, _ string, args ...string) ([]byte, []byte, error) {
	out, err := exec.CommandContext(ctx, "docker", d.args(args)...).Output()
	return out, nil, err
}

type daemonStreamer struct{ daemon }

func (d daemonStreamer) Stream(ctx context.Context, _, _ func(string), _ string, args ...string) error {
	return exec.CommandContext(ctx, "docker", d.args(args)...).Run()
}

// TestMigrationRebootIntegration checks what a restarted Docker brings back
// after a failed and after a successful migration.
func TestMigrationRebootIntegration(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("ALICE_MIGRATION_INTEGRATION") != "1" {
		t.Skip("requires Linux and ALICE_MIGRATION_INTEGRATION=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	image := os.Getenv("ALICE_MIGRATION_DIND_IMAGE")
	if image == "" {
		image = "docker:dind"
	}
	d := daemon("alice-migfix-dind-" + integrationFixtureID(t))
	host := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %s", args[0], out)
		}
	}
	inner := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", d.args(args)...).CombinedOutput()
		if err != nil {
			t.Fatalf("inner docker %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	ready := func() {
		t.Helper()
		for exec.CommandContext(ctx, "docker", d.args([]string{"info"})...).Run() != nil {
			if ctx.Err() != nil {
				t.Fatal("private daemon did not start")
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	reboot := func() {
		t.Helper()
		host("restart", "--time", "20", string(d))
		ready()
		time.Sleep(3 * time.Second)
	}
	running := func() string {
		t.Helper()
		names := strings.Fields(inner("ps", "--format", "{{.Names}}"))
		slices.Sort(names)
		return strings.Join(names, " ")
	}
	t.Cleanup(func() { integrationCleanup("rm", "--force", "--volumes", string(d)) })
	host("run", "--detach", "--privileged", "--network", "none", "--env", "DOCKER_TLS_CERTDIR=", "--name", string(d), image)
	ready()

	// The client image stands for every service: only the policies matter here.
	save := exec.CommandContext(ctx, "docker", "save", string(PostgreSQLClientImage))
	load := exec.CommandContext(ctx, "docker", "exec", "--interactive", string(d), "docker", "load")
	pipe, err := save.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	load.Stdin = pipe
	if err := load.Start(); err != nil {
		t.Fatal(err)
	}
	if err := save.Run(); err != nil {
		t.Fatal(err)
	}
	if err := load.Wait(); err != nil {
		t.Fatal(err)
	}

	directory := t.TempDir()
	file := filepath.Join(directory, "docker-compose.yml")
	yaml := "services:\n"
	for service, policy := range map[string]string{"backend": "always", "websocket": "unless-stopped", "web": "always", "postgresql-master": "always"} {
		yaml += "  " + service + ":\n    image: " + string(PostgreSQLClientImage) + "\n    container_name: alice_" + service + "\n    entrypoint: [\"sleep\", \"900\"]\n    init: true\n    network_mode: none\n    restart: " + policy + "\n"
	}
	envFile := filepath.Join(directory, "target")
	for path, data := range map[string]string{file: yaml, envFile: ""} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The daemon keeps its own tmpfs on /tmp, where "cp" cannot write.
	const inside = "/srv/alice"
	host("exec", string(d), "mkdir", "-p", inside)
	host("cp", directory+"/.", string(d)+":"+inside)
	file, envFile = inside+"/"+filepath.Base(file), inside+"/"+filepath.Base(envFile)
	files := []string{file}
	runner := compose.NewCLICompose(daemonCompose{d}, daemonStreamer{d})
	controller := DockerLegacyContainerController{Executor: d}
	up := func(services ...string) {
		t.Helper()
		if err := runner.Up(ctx, files, envFile, services, make(chan compose.UpProgressMsg, 256)); err != nil {
			t.Fatal(err)
		}
	}
	inner("run", "--detach", "--name", LegacyPostgreSQLMasterName, "--restart", "always", "--network", "none", "--init", "--entrypoint", "sleep", string(PostgreSQLClientImage), "900")
	legacy := inner("inspect", "--format", "{{.Id}}", LegacyPostgreSQLMasterName)
	const newStack = "alice_backend alice_postgresql-master alice_web alice_websocket"

	// The fault: what was only stopped comes back with the daemon.
	inner("stop", "--time", "1", legacy)
	up("backend", "websocket", "web", "postgresql-master")
	inner("compose", "-f", file, "stop", "--timeout", "1")
	reboot()
	if got := running(); !strings.Contains(got, LegacyPostgreSQLMasterName) || !strings.Contains(got, "alice_backend") {
		t.Fatalf("premise: running after a restart = %q", got)
	}

	// A failed migration: after the recovery only the old system comes back.
	if err := runner.StopNewStack(ctx, files, envFile); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Recover(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	reboot()
	if got := running(); got != LegacyPostgreSQLMasterName {
		t.Fatalf("after a recovery and a restart = %q", got)
	}

	// The next attempt starts from that state, with the backend held back.
	if _, err := controller.Apply(ctx, legacy, DispositionStop); err != nil {
		t.Fatal(err)
	}
	if err := runner.RemoveStoppedNewStack(ctx, files, envFile); err != nil {
		t.Fatal(err)
	}
	up("websocket", "web", "postgresql-master")
	if err := runner.CreateService(ctx, files, envFile, compose.BackendService); err != nil {
		t.Fatal(err)
	}
	if state := inner("inspect", "--format", "{{.State.Status}}", "alice_backend"); state != "created" {
		t.Fatalf("backend before the restore = %q", state)
	}
	// The restore's own two calls.
	if err := runner.StopService(ctx, files, envFile, compose.BackendService); err != nil {
		t.Fatal(err)
	}
	if err := runner.StartService(ctx, files, envFile, compose.BackendService); err != nil {
		t.Fatal(err)
	}

	// A successful migration: only the new system comes back.
	policy, err := controller.DisableRestart(ctx, legacy)
	if err != nil || policy != "always" {
		t.Fatalf("DisableRestart() = %q, %v", policy, err)
	}
	reboot()
	if got := running(); got != newStack {
		t.Fatalf("after a successful migration and a restart = %q", got)
	}
}
