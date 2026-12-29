package update

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
)

const oldCompose = "services:\n  backend:\n    image: backend\n  websocket:\n    image: websocket\n"

// authWatcher records whether the private files existed at each compose call.
type authWatcher struct {
	*compose.FakeComposeRunner
	dir  string
	seen []bool
}

func (w *authWatcher) look() {
	_, backend := os.Stat(filepath.Join(w.dir, "backend-auth.conf"))
	_, socket := os.Stat(filepath.Join(w.dir, "websocket-auth.conf"))
	w.seen = append(w.seen, backend == nil && socket == nil)
}

func (w *authWatcher) Pull(ctx context.Context, files []string, env string, services []string, ch chan<- compose.PullProgressMsg) error {
	w.look()
	return w.FakeComposeRunner.Pull(ctx, files, env, services, ch)
}

func (w *authWatcher) Up(ctx context.Context, files []string, env string, services []string, ch chan<- compose.UpProgressMsg) error {
	w.look()
	return w.FakeComposeRunner.Up(ctx, files, env, services, ch)
}

func TestRun_OldInstallationGetsAuthValuesBeforeUp(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/.env", "WORKSPACE=test\n")
	mustWrite(t, dir+"/docker-compose.yml", oldCompose)
	runner := &authWatcher{FakeComposeRunner: &compose.FakeComposeRunner{Healths: healthy}, dir: dir}

	var out bytes.Buffer
	if err := Run(context.Background(), Config{WorkspaceDir: dir, VerifyPollInterval: time.Millisecond}, Dependencies{Compose: runner, GPU: &platform.FakeGPUDetector{}}, &out); err != nil {
		t.Fatal(err)
	}
	if len(runner.seen) != 2 || !runner.seen[0] || !runner.seen[1] {
		t.Fatalf("files present at pull and up = %v", runner.seen)
	}
	override := dir + "/docker-compose.override.yml"
	for _, call := range []compose.Call{runner.PullCalls[0], runner.UpCalls[0]} {
		if len(call.Files) != 2 || call.Files[1] != override {
			t.Fatalf("compose files = %v, want the override last", call.Files)
		}
	}
	if got, _ := os.ReadFile(dir + "/docker-compose.yml"); string(got) != oldCompose {
		t.Fatal("the installed compose file changed")
	}
	backend, err := os.ReadFile(dir + "/backend-auth.conf")
	if err != nil || !strings.Contains(string(backend), "ALICE_MEDIA_AUTH=warn\n") {
		t.Fatal("an update must create the values in warn")
	}
	for _, name := range []string{"backend-auth.conf", "websocket-auth.conf", "docker-compose.override.yml"} {
		if !strings.Contains(out.String(), "[auth] wrote "+filepath.Join(dir, name)+"\n") {
			t.Errorf("output does not report %s", name)
		}
	}
	for _, line := range strings.Split(string(backend), "\n") {
		key, value, _ := strings.Cut(line, "=")
		if (key == "JWT_SECRET" || key == "ALICE_SERVICE_TOKEN") && strings.Contains(out.String(), value) {
			t.Errorf("output contains %s", key)
		}
	}
}

func TestRun_UnusableAuthValuesStopBeforeContainers(t *testing.T) {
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
