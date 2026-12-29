package compose_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
)

func backendHealth(state, health string, restarts int) []compose.ServiceHealth {
	return []compose.ServiceHealth{
		{Service: "backend", Container: "alice_backend", State: state, Status: health, Restarts: restarts},
		{Service: "web", Container: "alice_web", State: "running"},
	}
}

func TestStabilityNeedsAWholeWindow(t *testing.T) {
	var stability compose.Stability
	// A count that does not grow during the check is not a failure.
	for poll := 1; poll <= compose.StablePolls; poll++ {
		got := stability.Observe(backendHealth("running", "healthy", 2))
		if want := poll == compose.StablePolls; got != want {
			t.Fatalf("poll %d: healthy = %v, want %v", poll, got, want)
		}
		if settling := stability.Settling(); settling != (poll < compose.StablePolls) {
			t.Fatalf("poll %d: settling = %v", poll, settling)
		}
	}
}

func TestStabilityRejects(t *testing.T) {
	for _, tt := range []struct {
		name, state, health, want string
		restarts                  int
	}{
		{name: "restarting", state: "restarting", want: "backend is restarting"},
		{name: "exited", state: "exited", want: "backend is exited"},
		{name: "starting", state: "running", health: "starting", want: "backend is starting"},
		{name: "unhealthy", state: "running", health: "unhealthy", want: "backend is unhealthy"},
		{name: "restarted during the check", state: "running", health: "healthy", restarts: 1, want: "backend restarted during the check"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stability compose.Stability
			stability.Observe(backendHealth("running", "healthy", 0))
			bad := backendHealth(tt.state, tt.health, tt.restarts)
			for range 2 * compose.StablePolls {
				if stability.Observe(bad) {
					t.Fatal("reported healthy")
				}
			}
			got := stability.Failures(bad)
			if !strings.Contains(got, tt.want) || !strings.Contains(got, "sudo docker logs alice_backend") || strings.Contains(got, "web") {
				t.Fatalf("failures = %q", got)
			}
		})
	}
	var stability compose.Stability
	for range 2 * compose.StablePolls {
		if stability.Observe(nil) {
			t.Fatal("no services reported healthy")
		}
	}
}

func TestWaitStable(t *testing.T) {
	wait := func(runner compose.ComposeRunner) (int, error) {
		// The timeout is shorter than the window: a window under way still finishes.
		return compose.WaitStable(context.Background(), runner, nil, "", time.Millisecond, time.Nanosecond, func(string) {})
	}
	if n, err := wait(&compose.FakeComposeRunner{Healths: backendHealth("running", "healthy", 0)}); err != nil || n != 2 {
		t.Fatalf("healthy: n = %d, err = %v", n, err)
	}
	_, err := wait(&compose.FakeComposeRunner{Healths: backendHealth("exited", "", 0)})
	if err == nil || !strings.Contains(err.Error(), "backend is exited") || !strings.Contains(err.Error(), "sudo docker logs alice_backend") {
		t.Fatalf("exited: err = %v", err)
	}
	_, err = wait(&compose.FakeComposeRunner{HealthErr: errors.New("daemon gone")})
	if err == nil || !strings.Contains(err.Error(), "daemon gone") {
		t.Fatalf("health error: err = %v", err)
	}
}

type psAndInspect struct {
	ps, inspect string
	inspectErr  error
	calls       [][]string
}

func (r *psAndInspect) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	r.calls = append(r.calls, args)
	if args[0] == "inspect" {
		return []byte(r.inspect), nil, r.inspectErr
	}
	return []byte(r.ps), nil, nil
}

func TestCLIComposeHealthStatusSeesExitedAndRestarted(t *testing.T) {
	runner := &psAndInspect{
		ps: `{"Service":"backend","Name":"alice_backend","State":"exited"}
{"Service":"web","Name":"alice_web","State":"running"}
{"Service":"backend","Name":"alice-backend-run-1","State":"exited","Labels":"a=b,com.docker.compose.oneoff=True"}
`,
		inspect: "/alice_backend 7\n/alice_web 0\n",
	}
	got, err := compose.NewCLICompose(runner, nil).HealthStatus(context.Background(), []string{"c.yml"}, "vars")
	if err != nil {
		t.Fatal(err)
	}
	want := []compose.ServiceHealth{
		{Service: "backend", Container: "alice_backend", State: "exited", Restarts: 7},
		{Service: "web", Container: "alice_web", State: "running"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("statuses = %+v", got)
	}
	if !slices.Contains(runner.calls[0], "--all") {
		t.Errorf("ps args = %v, want --all so that exited containers are listed", runner.calls[0])
	}
	if !slices.Equal(runner.calls[1], []string{"inspect", "--format", "{{.Name}} {{.RestartCount}}", "alice_backend", "alice_web"}) {
		t.Errorf("inspect args = %v", runner.calls[1])
	}

	runner.inspectErr = errors.New("no such object")
	if _, err := compose.NewCLICompose(runner, nil).HealthStatus(context.Background(), []string{"c.yml"}, "vars"); err == nil {
		t.Fatal("expected the inspect error")
	}
}
