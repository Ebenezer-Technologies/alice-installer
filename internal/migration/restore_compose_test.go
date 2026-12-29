package migration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
)

type containerState struct{ state, health string }

var (
	starting = containerState{"running", "starting"}
	healthy  = containerState{"running", "healthy"}
	exited   = containerState{"exited", ""}
)

// composeHost answers like docker: "ps" lists stopped containers only with --all.
type composeHost struct {
	backend, postgres containerState
	afterStart        []containerState // one per poll; the last one stays
	started           bool
	stopIgnored       bool
	leftover          string
}

func (h *composeHost) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	switch {
	case args[0] == "inspect":
		return []byte("/alice_backend 0\n/alice_postgresql-master 0\n"), nil, nil
	case slices.Contains(args, "config"):
		return []byte("backend\npostgresql-master\n"), nil, nil
	case slices.Contains(args, "stop"):
		if !h.stopIgnored {
			h.backend, h.started = exited, false
		}
	case slices.Contains(args, "start"):
		h.started = true
	case slices.Contains(args, "ps"):
		if h.started && len(h.afterStart) > 0 {
			h.backend = h.afterStart[0]
			if len(h.afterStart) > 1 {
				h.afterStart = h.afterStart[1:]
			}
		}
		var out strings.Builder
		for _, row := range []struct {
			service, name string
			containerState
		}{{"postgresql-master", "alice_postgresql-master", h.postgres}, {"backend", "alice_backend", h.backend}} {
			if slices.Contains(args, "--all") || row.state != "exited" {
				fmt.Fprintf(&out, "{\"Service\":%q,\"Name\":%q,\"State\":%q,\"Health\":%q}\n", row.service, row.name, row.state, row.health)
			}
		}
		if slices.Contains(args, "--all") {
			out.WriteString(h.leftover)
		}
		return []byte(out.String()), nil, nil
	}
	return nil, nil, nil
}

// restoreOnHost runs the restore with the production compose probes over host.
func restoreOnHost(t *testing.T, host *composeHost, fail string) (RestoreResult, *coordinatorFakes) {
	t.Helper()
	production, err := NewProductionRestoreCoordinator(ProductionRestoreDependencies{
		Compose:        compose.NewCLICompose(host, nil),
		OperationID:    func() (string, error) { return "operation", nil },
		DockerExecutor: OSBinaryExecutor{},
	})
	if err != nil {
		t.Fatal(err)
	}
	health := production.Health.(ComposeBackendProbe)
	health.PollInterval, health.Timeout = time.Millisecond, 20*time.Millisecond
	f := newCoordinatorFakes()
	f.fail = fail
	production.Waiter, production.EnvReader, production.Legacy, production.Target = f, f, f, f
	production.PostgreSQL, production.Replacement, production.Health = f, f, health
	return production.Run(context.Background(), supportedRequest()), f
}

func TestRestoreOnComposeHost(t *testing.T) {
	leftover := "{\"Service\":\"postgresql-master\",\"Name\":\"0a1b_alice_postgresql-master\",\"State\":\"exited\"}\n"
	for _, tt := range []struct {
		name         string
		host         composeHost
		fail, code   string
		replacements int
	}{
		{name: "the backend is starting at first", host: composeHost{afterStart: []containerState{starting, starting, healthy}}, code: "restore-succeeded", replacements: 1},
		// From here on the migrated data must stay: a stopped backend is not listed, so nothing proves it stopped.
		{name: "the backend exits after the start", host: composeHost{afterStart: []containerState{exited}}, code: "restore-rollback-stop", replacements: 1},
		{name: "the backend never gets healthy", host: composeHost{afterStart: []containerState{starting}}, code: "restore-rollback-stop", replacements: 1},
		{name: "the backend keeps restarting", host: composeHost{afterStart: []containerState{{"restarting", ""}}}, code: "restore-rollback-stop", replacements: 1},
		{name: "the backend cannot be stopped", host: composeHost{afterStart: []containerState{starting}, stopIgnored: true}, code: "restore-rollback-stop", replacements: 1},
		{name: "a stopped leftover of the database", host: composeHost{afterStart: []containerState{healthy}, leftover: leftover}, code: "restore-succeeded", replacements: 1},
		{name: "the database is stopped", host: composeHost{postgres: exited}, code: "restore-postgres-identity"},
		{name: "recovery before the replacement waits too", host: composeHost{afterStart: []containerState{starting, healthy}}, fail: "env", code: "restore-credentials"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := tt.host
			host.backend = healthy
			if host.postgres.state == "" {
				host.postgres = healthy
			}
			result, f := restoreOnHost(t, &host, tt.fail)
			if result.Code != tt.code || f.replacements != tt.replacements || slices.Contains(f.sources, true) {
				t.Fatalf("code = %q, replacements = %d, from the rollback backup = %v", result.Code, f.replacements, f.sources)
			}
		})
	}
}

type deadlineRecorder struct {
	*coordinatorFakes
	left []time.Duration
}

func (r *deadlineRecorder) WaitHealthy(ctx context.Context, files []string, envFile string) error {
	if deadline, ok := ctx.Deadline(); ok {
		r.left = append(r.left, time.Until(deadline))
	}
	return r.coordinatorFakes.WaitHealthy(ctx, files, envFile)
}

// The 30 s of a rollback step cannot hold a health wait.
func TestRestoreHealthWaitsAreNotCutByTheRollbackTimeout(t *testing.T) {
	for fail, waits := range map[string]int{"env": 1, "health": 1} {
		f := newCoordinatorFakes()
		f.fail = fail
		health := &deadlineRecorder{coordinatorFakes: f}
		RestoreCoordinator{Waiter: f, EnvReader: f, Legacy: f, Target: f, Services: f, PostgreSQL: f, PostgreSQLIdentity: f, Replacement: f, Health: health, BackendStopped: f}.Run(context.Background(), supportedRequest())
		if len(health.left) != waits {
			t.Fatalf("%s: waits with a deadline = %d, want %d", fail, len(health.left), waits)
		}
		for _, left := range health.left {
			if left < compose.DefaultVerifyTimeout {
				t.Errorf("%s: health wait has %s left", fail, left)
			}
		}
	}
}
