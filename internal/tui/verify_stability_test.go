package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/theme"
)

type crashLooping struct {
	compose.FakeComposeRunner
	restarts int
}

func (c *crashLooping) HealthStatus(context.Context, []string, string) ([]compose.ServiceHealth, error) {
	c.restarts++
	return []compose.ServiceHealth{{Service: "backend", Container: "alice_backend", State: "running", Status: "healthy", Restarts: c.restarts}}, nil
}

func TestVerifyModelWaitsTheSharedDefault(t *testing.T) {
	if got := buildVerifyModelDefault().timeout; got != compose.DefaultVerifyTimeout {
		t.Fatalf("timeout = %s, want %s", got, compose.DefaultVerifyTimeout)
	}
}

func buildVerifyModelDefault() VerifyModel {
	return NewVerifyModel(theme.Default(), &compose.FakeComposeRunner{}, nil, "", nil)
}

func TestVerifyModelRestartLoopEndsInFailure(t *testing.T) {
	m := buildVerifyModel(&compose.FakeComposeRunner{Healths: []compose.ServiceHealth{{Service: "backend"}}}, time.Minute)
	m.compose = &crashLooping{}
	for range 100 {
		updated, cmd := m.Update(HealthTickMsg{})
		m = updated
		if m.done {
			t.Fatal("reported healthy")
		}
		if m.elapsed >= m.timeout {
			_, cmd = m.Update(HealthTickMsg{})
			failure, ok := cmd().(InstallFailureMsg)
			if !ok || failure.Stage != "verify" {
				t.Fatalf("message = %#v", failure)
			}
			for _, want := range []string{"backend restarted during the check", "sudo docker logs alice_backend"} {
				if !strings.Contains(failure.Err.Error(), want) {
					t.Errorf("error %q lacks %q", failure.Err, want)
				}
			}
			return
		}
	}
	t.Fatal("never timed out")
}
