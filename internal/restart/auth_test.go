package restart

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
)

const oldCompose = "services:\n  backend:\n    image: backend\n  websocket:\n    image: websocket\n"

type authWatcher struct {
	*compose.FakeComposeRunner
	dir  string
	seen bool
}

func (w *authWatcher) Restart(ctx context.Context, files []string, env string) error {
	_, backend := os.Stat(filepath.Join(w.dir, "backend-auth.conf"))
	_, socket := os.Stat(filepath.Join(w.dir, "websocket-auth.conf"))
	w.seen = backend == nil && socket == nil
	return w.FakeComposeRunner.Restart(ctx, files, env)
}

func TestRun_OldInstallationGetsAuthValuesAndSaysHowToApplyThem(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/.env", "WORKSPACE=test\n")
	mustWrite(t, dir+"/docker-compose.yml", oldCompose)
	runner := &authWatcher{FakeComposeRunner: &compose.FakeComposeRunner{}, dir: dir}
	deps := Dependencies{Compose: runner, GPU: &platform.FakeGPUDetector{}}

	var out bytes.Buffer
	if err := Run(context.Background(), Config{WorkspaceDir: dir}, deps, &out); err != nil {
		t.Fatal(err)
	}
	if !runner.seen {
		t.Fatal("files missing at restart")
	}
	if files := runner.RestartCalls[0].Files; len(files) != 2 || files[1] != dir+"/docker-compose.override.yml" {
		t.Fatalf("compose files = %v", files)
	}
	backend, err := os.ReadFile(dir + "/backend-auth.conf")
	if err != nil || !strings.Contains(string(backend), "ALICE_MEDIA_AUTH=warn\n") {
		t.Fatal("a restart must create the values in warn")
	}
	if !strings.Contains(out.String(), "alice-installer update") {
		t.Fatalf("output = %q, want the way to apply the values", out.String())
	}
	for _, line := range strings.Split(string(backend), "\n") {
		key, value, _ := strings.Cut(line, "=")
		if (key == "JWT_SECRET" || key == "ALICE_SERVICE_TOKEN") && strings.Contains(out.String(), value) {
			t.Errorf("output contains %s", key)
		}
	}

	// Nothing new on the next restart, so nothing to say.
	out.Reset()
	if err := Run(context.Background(), Config{WorkspaceDir: dir}, deps, &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("second restart output = %q", out.String())
	}
}

func TestRun_UnusableAuthValuesStopBeforeRestart(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/.env", "WORKSPACE=test\n")
	mustWrite(t, dir+"/docker-compose.yml", oldCompose)
	if err := os.WriteFile(dir+"/backend-auth.conf", []byte("JWT_SECRET=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &compose.FakeComposeRunner{}
	err := Run(context.Background(), Config{WorkspaceDir: dir}, Dependencies{Compose: runner, GPU: &platform.FakeGPUDetector{}}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Fatalf("err = %v", err)
	}
	if len(runner.CallOrder) != 0 {
		t.Fatalf("compose was called: %v", runner.CallOrder)
	}
}
