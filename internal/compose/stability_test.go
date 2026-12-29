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

func TestStabilityStartsTheWindowAgainAfterARestart(t *testing.T) {
	var stability compose.Stability
	// The old websocket exits until the backend answers, then stays up.
	stability.Observe(backendHealth("running", "healthy", 0))
	for _, poll := range [][]compose.ServiceHealth{
		backendHealth("restarting", "", 2),
		backendHealth("running", "healthy", 3),
		backendHealth("running", "healthy", 4),
	} {
		if stability.Observe(poll) || stability.Settling() {
			t.Fatal("a poll with a new restart counted towards the window")
		}
	}
	for poll := 1; poll <= compose.StablePolls; poll++ {
		if got := stability.Observe(backendHealth("running", "healthy", 4)); got != (poll == compose.StablePolls) {
			t.Fatalf("calm poll %d: healthy = %v", poll, got)
		}
	}
}

// Docker restarts after 100 ms and doubles the pause up to 60 s while runs are short.
func TestStabilityNeverAcceptsARestartLoop(t *testing.T) {
	for _, up := range []time.Duration{time.Second, 2 * time.Second} {
		for offset := time.Duration(0); offset < 3*time.Second; offset += 250 * time.Millisecond {
			var stability compose.Stability
			var last []compose.ServiceHealth
			at := func(now time.Duration) []compose.ServiceHealth {
				start, pause, restarts := time.Duration(0), 100*time.Millisecond, 0
				for {
					if now < start+up {
						return backendHealth("running", "", restarts)
					}
					if now < start+up+pause {
						return backendHealth("restarting", "", restarts)
					}
					start, pause, restarts = start+up+pause, min(2*pause, time.Minute), restarts+1
				}
			}
			for now := offset; now < 10*time.Minute; now += 3 * time.Second {
				last = at(now)
				if stability.Observe(last) {
					t.Fatalf("up %s, offset %s: healthy at %s", up, offset, now)
				}
			}
			got := stability.Failures(last)
			if !strings.Contains(got, "restarted during the check (restarts: ") || !strings.Contains(got, "sudo docker logs alice_backend") {
				t.Fatalf("up %s, offset %s: failures = %q", up, offset, got)
			}
		}
	}
}

func TestStabilityCountsTheRestartsOfTheWholeCheck(t *testing.T) {
	var stability compose.Stability
	for _, restarts := range []int{2, 3, 7} {
		stability.Observe(backendHealth("running", "healthy", restarts))
	}
	want := "backend restarted during the check (restarts: 5) (log: sudo docker logs alice_backend)"
	if got := stability.Failures(backendHealth("running", "healthy", 7)); got != want {
		t.Fatalf("failures = %q, want %q", got, want)
	}
}

func TestWaitStableDefaultsToFiveMinutes(t *testing.T) {
	if compose.DefaultVerifyTimeout != 5*time.Minute {
		t.Fatalf("default = %s", compose.DefaultVerifyTimeout)
	}
	runner := &slowStart{polls: 5}
	if _, err := compose.WaitStable(context.Background(), runner, nil, "", time.Millisecond, 0, func(string) {}); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// slowStart is starting for some polls, then healthy.
type slowStart struct {
	compose.FakeComposeRunner
	polls int
}

func (s *slowStart) HealthStatus(context.Context, []string, string) ([]compose.ServiceHealth, error) {
	if s.polls > 0 {
		s.polls--
		return backendHealth("running", "starting", 0), nil
	}
	return backendHealth("running", "healthy", 0), nil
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
	services    string // of the current compose files
	inspectErr  error
	calls       [][]string
}

func (r *psAndInspect) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	r.calls = append(r.calls, args)
	if args[0] == "inspect" {
		return []byte(r.inspect), nil, r.inspectErr
	}
	if slices.Contains(args, "config") {
		return []byte(r.services), nil, nil
	}
	return []byte(r.ps), nil, nil
}

func TestCLIComposeHealthStatusSeesExitedAndRestarted(t *testing.T) {
	runner := &psAndInspect{
		services: "backend\nweb\n",
		ps: `{"Service":"backend","Name":"alice_backend","State":"exited"}
{"Service":"web","Name":"alice_web","State":"running"}
{"Service":"backend","Name":"alice-backend-run-1","State":"exited","Labels":"a=b,com.docker.compose.oneoff=True"}
{"Service":"removed","Name":"alice_removed","State":"exited"}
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
	wantConfig := []string{"compose", "-f", "c.yml", "--env-file", "vars", "config", "--services"}
	if !slices.Equal(runner.calls[1], wantConfig) {
		t.Errorf("config args = %v", runner.calls[1])
	}
	if !slices.Equal(runner.calls[2], []string{"inspect", "--format", "{{.Name}} {{.RestartCount}}", "alice_backend", "alice_web"}) {
		t.Errorf("inspect args = %v", runner.calls[2])
	}

	runner.inspectErr = errors.New("no such object")
	if _, err := compose.NewCLICompose(runner, nil).HealthStatus(context.Background(), []string{"c.yml"}, "vars"); err == nil {
		t.Fatal("expected the inspect error")
	}
}
