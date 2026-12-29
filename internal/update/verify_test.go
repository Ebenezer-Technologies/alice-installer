package update

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

// crashLooping looks healthy at every poll but has restarted once more each time.
type crashLooping struct {
	*compose.FakeComposeRunner
	restarts int
}

func (c *crashLooping) HealthStatus(context.Context, []string, string) ([]compose.ServiceHealth, error) {
	c.restarts++
	return []compose.ServiceHealth{{Service: "backend", Container: "alice_backend", State: "running", Restarts: c.restarts}}, nil
}

func TestRun_VerifiesTheServices(t *testing.T) {
	healthy := []compose.ServiceHealth{{Service: "backend", Container: "alice_backend", State: "running", Status: "healthy"}}
	exited := []compose.ServiceHealth{{Service: "backend", Container: "alice_backend", State: "exited"}}
	for _, tt := range []struct {
		name, want string
		runner     compose.ComposeRunner
	}{
		{name: "healthy", runner: &compose.FakeComposeRunner{Healths: healthy}},
		{name: "exited", runner: &compose.FakeComposeRunner{Healths: exited}, want: "backend is exited"},
		{name: "restart loop", runner: &crashLooping{FakeComposeRunner: &compose.FakeComposeRunner{}}, want: "backend restarted during the check"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := workspace.RequiredArtifactPaths(dir)
			mustWrite(t, paths.EnvFile, "WORKSPACE=test\n")
			mustWrite(t, paths.BaseFile, "services: {}\n")
			var out bytes.Buffer
			err := Run(context.Background(), Config{WorkspaceDir: dir, VerifyTimeout: 20 * time.Millisecond, VerifyPollInterval: time.Millisecond},
				Dependencies{Compose: tt.runner, GPU: &platform.FakeGPUDetector{}}, &out)
			if tt.want == "" {
				if err != nil || !strings.Contains(out.String(), "[verify] all 1 services healthy\n") {
					t.Fatalf("err = %v, output = %q", err, out.String())
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), "verify: ") || !strings.Contains(err.Error(), tt.want) ||
				!strings.Contains(err.Error(), "sudo docker logs alice_backend") {
				t.Fatalf("err = %v, want %q and the way to see the log", err, tt.want)
			}
		})
	}
}
