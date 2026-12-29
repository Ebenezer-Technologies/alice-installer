package headless_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/headless"
)

type crashLooping struct {
	compose.ComposeRunner
	restarts int
}

func (c *crashLooping) HealthStatus(context.Context, []string, string) ([]compose.ServiceHealth, error) {
	c.restarts++
	return []compose.ServiceHealth{{Service: "backend", Container: "alice_backend", State: "running", Status: "healthy", Restarts: c.restarts}}, nil
}

func TestHeadlessRun_RestartLoopIsNotHealthy(t *testing.T) {
	deps, cfg := happyDeps(t)
	deps.Compose = &crashLooping{ComposeRunner: deps.Compose}
	cfg.VerifyTimeout, cfg.VerifyPollInterval = 20*time.Millisecond, time.Millisecond

	var out bytes.Buffer
	err := headless.Run(context.Background(), cfg, deps, &out)
	if err == nil || !strings.Contains(err.Error(), "backend restarted during the check") || !strings.Contains(err.Error(), "sudo docker logs alice_backend") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out.String(), "services healthy") {
		t.Fatal("output says the services are healthy")
	}
}
