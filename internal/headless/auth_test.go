package headless_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/envgen"
	"github.com/jcaltamar/alice-installer/internal/headless"
)

type authWatcher struct {
	compose.ComposeRunner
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
	return w.ComposeRunner.Pull(ctx, files, env, services, ch)
}

func (w *authWatcher) Up(ctx context.Context, files []string, env string, services []string, ch chan<- compose.UpProgressMsg) error {
	w.look()
	return w.ComposeRunner.Up(ctx, files, env, services, ch)
}

func TestHeadlessRun_CreatesAuthValuesBeforeUp(t *testing.T) {
	for _, tt := range []struct {
		name, installed, wantMedia string
	}{
		{name: "new installation", wantMedia: "enforce"},
		{name: "installer run again over an installation", installed: "services: {}\n", wantMedia: "warn"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps, cfg := happyDeps(t)
			dir := deps.WorkspaceDir
			if tt.installed != "" {
				if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(tt.installed), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			runner := &authWatcher{ComposeRunner: deps.Compose, dir: dir}
			deps.Compose = runner

			var out bytes.Buffer
			if err := headless.Run(context.Background(), cfg, deps, &out); err != nil {
				t.Fatal(err)
			}
			if len(runner.seen) != 2 || !runner.seen[0] || !runner.seen[1] {
				t.Fatalf("files present at pull and up = %v", runner.seen)
			}
			backend, err := os.ReadFile(filepath.Join(dir, "backend-auth.conf"))
			if err != nil || !strings.Contains(string(backend), "ALICE_MEDIA_AUTH="+tt.wantMedia+"\n") {
				t.Fatalf("media mode is not %s", tt.wantMedia)
			}
			for _, name := range []string{"backend-auth.conf", "websocket-auth.conf"} {
				if !strings.Contains(out.String(), "[env-write] wrote "+filepath.Join(dir, name)+"\n") {
					t.Errorf("output does not report %s", name)
				}
			}
			for _, line := range strings.Split(string(backend), "\n") {
				key, value, _ := strings.Cut(line, "=")
				if (key == "JWT_SECRET" || key == "ALICE_SERVICE_TOKEN") && strings.Contains(out.String(), value) {
					t.Errorf("output contains %s", key)
				}
			}
		})
	}
}

func TestHeadlessRun_UnusableAuthValuesStopBeforeAnyChange(t *testing.T) {
	deps, cfg := happyDeps(t)
	dir := deps.WorkspaceDir
	if err := os.WriteFile(filepath.Join(dir, "backend-auth.conf"), []byte("JWT_SECRET=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &authWatcher{ComposeRunner: deps.Compose, dir: dir}
	deps.Compose = runner

	err := headless.Run(context.Background(), cfg, deps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Fatalf("err = %v", err)
	}
	if len(runner.seen) != 0 {
		t.Fatal("compose was called")
	}
	if len(deps.Writer.(*envgen.FakeWriter).Written) != 0 {
		t.Fatal(".env was written")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("workspace entries = %d, want only the file that was there", len(entries))
	}
}
