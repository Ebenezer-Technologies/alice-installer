package update

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func TestRunLeavesOutServicesAnotherProjectRuns(t *testing.T) {
	rest := []string{"backend", "web"}
	for _, tt := range []struct {
		name     string
		runner   compose.FakeComposeRunner
		services []string
		want     string
	}{
		{name: "another project runs redis", runner: compose.FakeComposeRunner{Kept: []string{"redis"}, Rest: rest}, services: rest,
			want: "[update] redis is run by another Compose project: alice_redis is left as it is and is NOT updated"},
		{name: "nothing to leave out"},
		{name: "the check fails", runner: compose.FakeComposeRunner{LegacyErr: errors.New("boom")},
			want: "[update] could not check for redis and rtsp of another project: boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runner := tt.runner
			runner.Healths = []compose.ServiceHealth{{Service: "backend", Status: "healthy", State: "running"}}
			var out bytes.Buffer
			dir := t.TempDir()
			paths := workspace.RequiredArtifactPaths(dir)
			mustWrite(t, paths.EnvFile, "WORKSPACE=test\n")
			mustWrite(t, paths.BaseFile, "services: {}\n")
			err := Run(context.Background(),
				Config{WorkspaceDir: dir, VerifyPollInterval: time.Millisecond},
				Dependencies{Compose: &runner, GPU: &platform.FakeGPUDetector{}}, &out)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if !slices.Equal(runner.PullCalls[0].Services, tt.services) || !slices.Equal(runner.UpCalls[0].Services, tt.services) {
				t.Errorf("pull = %v, up = %v, want %v", runner.PullCalls[0].Services, runner.UpCalls[0].Services, tt.services)
			}
			if tt.want != "" && !strings.Contains(out.String(), tt.want) {
				t.Errorf("output lacks %q:\n%s", tt.want, out.String())
			}
			if tt.want == "" && strings.Contains(out.String(), "[update]") {
				t.Errorf("unexpected line:\n%s", out.String())
			}
		})
	}
}
