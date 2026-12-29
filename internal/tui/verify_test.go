package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/theme"
)

// buildVerifyModel returns a VerifyModel with FakeComposeRunner.
func buildVerifyModel(runner *compose.FakeComposeRunner, timeout time.Duration) VerifyModel {
	services := make([]string, 0, len(runner.Healths))
	for _, health := range runner.Healths {
		services = append(services, health.Service)
	}
	m := NewVerifyModel(
		theme.Default(),
		runner,
		[]string{"docker-compose.yml"},
		"/tmp/.env",
		services,
	)
	m.timeout = timeout
	return m
}

// tickWindow sends as many ticks as a service needs to count as healthy.
func tickWindow(m VerifyModel) (VerifyModel, tea.Cmd) {
	var cmd tea.Cmd
	for range compose.StablePolls {
		m, cmd = m.Update(HealthTickMsg{})
	}
	return m, cmd
}

func TestVerifyModelMissingSelectedServiceDoesNotSucceed(t *testing.T) {
	runner := &compose.FakeComposeRunner{Healths: []compose.ServiceHealth{{Service: compose.BackendService, Status: "healthy", State: "running"}}}
	m := NewVerifyModel(theme.Default(), runner, []string{"docker-compose.yml"}, "/tmp/.env", []string{compose.BackendService, compose.WebService})

	if _, ok := m.poll().(InstallSuccessMsg); ok {
		t.Fatal("healthy subset must not succeed while selected web service is absent")
	}
}

// TestVerifyModelInitReturnsCmd verifies Init() returns a Cmd.
func TestVerifyModelInitReturnsCmd(t *testing.T) {
	runner := &compose.FakeComposeRunner{
		Healths: []compose.ServiceHealth{
			{Service: "backend", Status: "starting"},
		},
	}
	m := buildVerifyModel(runner, 3*time.Minute)
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("VerifyModel.Init() should return a non-nil Cmd")
	}
}

// TestVerifyModelFirstTickPopulatesServicesNotDone verifies first tick populates services
// but does not set done when not all healthy.
func TestVerifyModelFirstTickPopulatesServicesNotDone(t *testing.T) {
	runner := &compose.FakeComposeRunner{
		Healths: []compose.ServiceHealth{
			{Service: "backend", Status: "starting", State: "running"},
			{Service: "web", Status: "healthy", State: "running"},
		},
	}
	m := buildVerifyModel(runner, 3*time.Minute)
	// Send a HealthTickMsg to trigger a poll.
	m, cmd := m.Update(HealthTickMsg{})
	_ = cmd
	if len(m.services) == 0 {
		t.Error("services should be populated after first tick")
	}
	if m.done {
		t.Error("should not be done if not all services are healthy")
	}
}

// TestVerifyModelAllHealthyEmitsInstallSuccessMsg verifies that when all services are
// healthy, InstallSuccessMsg is emitted.
func TestVerifyModelAllHealthyEmitsInstallSuccessMsg(t *testing.T) {
	runner := &compose.FakeComposeRunner{
		Healths: []compose.ServiceHealth{
			{Service: "backend", Status: "healthy", State: "running"},
			{Service: "web", Status: "healthy", State: "running"},
		},
	}
	m := buildVerifyModel(runner, 3*time.Minute)
	m, cmd := tickWindow(m)
	if !m.done {
		t.Error("all healthy → model should be done")
	}
	if cmd == nil {
		t.Fatal("should emit a Cmd on success")
	}
	msg := cmd()
	if _, ok := msg.(InstallSuccessMsg); !ok {
		t.Errorf("all healthy → Cmd should produce InstallSuccessMsg, got %T", msg)
	}
}

// TestVerifyModelTimeoutEmitsInstallFailureMsg verifies timeout path.
func TestVerifyModelTimeoutEmitsInstallFailureMsg(t *testing.T) {
	runner := &compose.FakeComposeRunner{
		Healths: []compose.ServiceHealth{
			{Service: "backend", Status: "starting"},
		},
	}
	m := buildVerifyModel(runner, 50*time.Millisecond)
	// Set elapsed past the timeout.
	m.elapsed = 100 * time.Millisecond
	m, cmd := m.Update(HealthTickMsg{})
	if cmd == nil {
		t.Fatal("timeout should emit a Cmd")
	}
	msg := cmd()
	fail, ok := msg.(InstallFailureMsg)
	if !ok {
		t.Fatalf("timeout → Cmd should produce InstallFailureMsg, got %T", msg)
	}
	if fail.Stage != "verify" {
		t.Errorf("InstallFailureMsg.Stage = %q, want verify", fail.Stage)
	}
}

// A manual refresh must not count as a poll: it would shorten the stability window.
func TestVerifyModelRKeyRefreshesWithoutShorteningTheWindow(t *testing.T) {
	runner := &compose.FakeComposeRunner{
		Healths: []compose.ServiceHealth{
			{Service: "backend", Status: "healthy", State: "running"},
		},
	}
	m := buildVerifyModel(runner, 3*time.Minute)
	for range 2 * compose.StablePolls {
		updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
		m = updated
		if cmd != nil || m.done {
			t.Fatal("'r' started another poll or finished the check")
		}
	}
	if len(m.services) != 1 {
		t.Fatal("'r' should refresh the list of services")
	}
}

// TestVerifyModelViewContainsTitle verifies the View renders a title.
func TestVerifyModelViewContainsTitle(t *testing.T) {
	runner := &compose.FakeComposeRunner{}
	m := buildVerifyModel(runner, 3*time.Minute)
	view := m.View()
	if view == "" {
		t.Error("View() should not be empty")
	}
}

// TestVerifyModel_IsReadyRule covers the State-aware acceptance rule in poll().
func TestVerifyModel_IsReadyRule(t *testing.T) {
	tests := []struct {
		name        string
		healths     []compose.ServiceHealth
		wantSuccess bool // true → InstallSuccessMsg expected; false → HealthReportMsg expected
	}{
		{
			name: "no-healthcheck+running → InstallSuccessMsg (new rule)",
			healths: []compose.ServiceHealth{
				{Service: "rtsp", Status: "", State: "running"},
				{Service: "web", Status: "none", State: "running"},
			},
			wantSuccess: true,
		},
		{
			name: "crash-loop restarting → HealthReportMsg (not success)",
			healths: []compose.ServiceHealth{
				{Service: "websocket", Status: "", State: "restarting"},
			},
			wantSuccess: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &compose.FakeComposeRunner{Healths: tt.healths}
			m := buildVerifyModel(runner, 3*time.Minute)
			m, cmd := tickWindow(m)
			if tt.wantSuccess {
				if cmd == nil {
					t.Fatal("expected a Cmd on success, got nil")
				}
				msg := cmd()
				if _, ok := msg.(InstallSuccessMsg); !ok {
					t.Errorf("expected InstallSuccessMsg, got %T", msg)
				}
			} else {
				// Not all ready → HealthReportMsg (next tick scheduled), done==false.
				if m.done {
					t.Error("should not be done when not all services are ready")
				}
			}
		})
	}
}

func tick(m VerifyModel, n int) (VerifyModel, tea.Cmd) {
	var cmd tea.Cmd
	for range n {
		m, cmd = m.Update(HealthTickMsg{})
	}
	return m, cmd
}

// Excluded legacy services must neither fail nor complete the stability window.
func TestVerifyModelStabilityWindowIgnoresExcludedServices(t *testing.T) {
	ready := func(name string) compose.ServiceHealth {
		return compose.ServiceHealth{Service: name, Status: "healthy", State: "running"}
	}
	runner := &compose.FakeComposeRunner{Healths: []compose.ServiceHealth{
		{Service: compose.RedisService, State: "exited"},
		{Service: compose.RTSPService, State: "restarting"},
		ready(compose.BackendService),
		ready(compose.WebService),
	}}
	m := NewVerifyModel(theme.Default(), runner, nil, "", []string{compose.BackendService, compose.WebService})

	m, _ = tick(m, compose.StablePolls-1)
	if m.done {
		t.Fatal("done before a whole window")
	}
	m, cmd := tick(m, 1)
	if !m.done || cmd == nil {
		t.Fatal("selected services stable for a whole window: want done")
	}
	msg, ok := cmd().(InstallSuccessMsg)
	if !ok || len(msg.Services) != 2 || msg.Services[0].Service != compose.BackendService || msg.Services[1].Service != compose.WebService {
		t.Fatalf("success message = %#v, want backend and web only", msg)
	}
}

func TestVerifyModelHealthyExcludedServiceDoesNotCompleteTheCheck(t *testing.T) {
	runner := &compose.FakeComposeRunner{Healths: []compose.ServiceHealth{
		{Service: compose.RedisService, Status: "healthy", State: "running"},
	}}
	m := NewVerifyModel(theme.Default(), runner, nil, "", []string{compose.BackendService})

	m, _ = tick(m, 2*compose.StablePolls)
	if m.done {
		t.Fatal("an excluded service completed the check")
	}
	m.elapsed = m.timeout
	_, cmd := tick(m, 1)
	if fail, ok := cmd().(InstallFailureMsg); !ok || !strings.Contains(fail.Err.Error(), "backend is not listed") {
		t.Fatalf("timeout message = %#v, want it to name the missing backend", fail)
	}
}

func TestVerifyModelMissingSelectedServiceRestartsTheWindow(t *testing.T) {
	backend := compose.ServiceHealth{Service: compose.BackendService, Status: "healthy", State: "running"}
	web := compose.ServiceHealth{Service: compose.WebService, Status: "healthy", State: "running"}
	runner := &compose.FakeComposeRunner{Healths: []compose.ServiceHealth{backend}}
	m := NewVerifyModel(theme.Default(), runner, nil, "", []string{compose.BackendService, compose.WebService})

	m, _ = tick(m, 2*compose.StablePolls)
	if m.done {
		t.Fatal("done with a selected service missing")
	}
	runner.Healths = []compose.ServiceHealth{backend, web}
	m, _ = tick(m, compose.StablePolls-1)
	if m.done {
		t.Fatal("polls with web missing counted towards the window")
	}
	if m, _ = tick(m, 1); !m.done {
		t.Fatal("a whole window with both services: want done")
	}
}
