package tui

import (
	"os"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/migration"
	"github.com/jcaltamar/alice-installer/internal/ports"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func chooseDisposition(t *testing.T, deps Dependencies) Model {
	t.Helper()
	m := NewModel(deps)
	m.state = StateMigrationDisposition
	m.backupResult = migration.BackupResult{DumpPath: "/opt/alice/backups/first.dump", SourceHost: "127.0.0.1", SourcePort: 5435}
	updated, _ := m.Update(MigrationDispositionSelectedMsg{Disposition: migration.DispositionStop})
	return updated.(Model)
}

// answerQuestions gives the last answer asked before the stop.
func answerQuestions(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	if m.state != StatePreflight || !m.migrationPlanning {
		t.Fatalf("questions must come first: state = %v", m.state)
	}
	updated, cmd := m.Update(PortsConfirmedMsg{})
	return updated.(Model), cmd
}

func TestEverythingIsAskedBeforeAnythingIsStopped(t *testing.T) {
	deps := buildTestDeps()
	handoff := &fakeMigrationHandoff{}
	deps.MigrationHandoff = handoff
	deps.RequiredTCPPorts = map[string]int{"WEB_PORT": 8080, "BACKEND_PORT": 9090, "WEBSOCKET_PORT": 4550, "POSTGRES_PORT": 5435}
	// The old system still holds its ports: that is not a question for the operator.
	deps.Ports = &ports.FakePortScanner{OccupiedTCPPorts: []int{8080, 9090, 4550, 5435}}
	m := chooseDisposition(t, deps)
	if m.state != StatePreflight || handoff.beginCalls != 0 {
		t.Fatalf("state = %v, begins = %d", m.state, handoff.beginCalls)
	}
	for _, step := range []struct {
		msg  tea.Msg
		want State
	}{
		{PreflightPassedMsg{}, StateWorkspaceInput},
		{WorkspaceEnteredMsg{Value: "site"}, StateOptionalPackages},
		{OptionalPackagesConfirmedMsg{}, StatePortScan},
	} {
		updated, _ := m.Update(step.msg)
		m = updated.(Model)
		if m.state != step.want || handoff.beginCalls != 0 {
			t.Fatalf("%T: state = %v, begins = %d", step.msg, m.state, handoff.beginCalls)
		}
	}
	scan := m.portscan.scanAll()
	if len(scan.Conflicts) != 0 {
		t.Fatalf("conflicts with the old system = %v", scan.Conflicts)
	}
	updated, cmd := m.Update(PortsConfirmedMsg{FinalPorts: scan.FreePlan})
	m = updated.(Model)
	if m.state != StateMigrationQuiescence {
		t.Fatalf("after the last question state = %v", m.state)
	}
	deps.Ports.(*ports.FakePortScanner).OccupiedTCPPorts = nil // the stop freed them
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.state != StateEnvWrite || m.workspaceName != "site" || handoff.beginCalls != 1 {
		t.Fatalf("after the stop state = %v, workspace = %q", m.state, m.workspaceName)
	}
}

func TestAPortTakenAfterTheStopRecoversWithoutAsking(t *testing.T) {
	deps := buildTestDeps()
	deps.MigrationHandoff = &fakeMigrationHandoff{}
	scanner := &ports.FakePortScanner{}
	deps.Ports = scanner
	m := chooseDisposition(t, deps)
	updated, cmd := m.Update(PortsConfirmedMsg{FinalPorts: map[string]int{"WEB_PORT": 8080}})
	m = updated.(Model)
	scanner.OccupiedTCPPorts = []int{8080}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.state != StateMigrationAuthRefresh || m.originalFailure == nil || !strings.Contains(m.originalFailure.Err.Error(), "8080") {
		t.Fatalf("state = %v, failure = %+v", m.state, m.originalFailure)
	}
	m.state = StateMigrationResult
	m.migrationRecoveryCode = "pm2-recovery-verified"
	if view := m.View(); !strings.Contains(view, "WEB_PORT 8080") || !strings.Contains(view, "stage=migration-port-check") {
		t.Fatalf("view = %q", view)
	}
}

func TestTheSuccessScreenSaysHowToGoBackAndWhatIsLeft(t *testing.T) {
	m := NewModel(buildTestDeps())
	m.state = StateMigrationSuccess
	updated, _ := m.Update(MigrationSuccessCompletedMsg{Retirement: migration.Retirement{RestartPolicy: "always", Pending: []string{"sudo pm2 save"}}})
	m = updated.(Model)
	view := m.View()
	for _, want := range []string{"Installation complete", "sudo pm2 save", "sudo docker update --restart=always postgres_postgresql-master_1"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestMigrationDeployHoldsTheBackendBackAndReplacesLeftovers(t *testing.T) {
	runner := &compose.FakeComposeRunner{}
	deps := buildTestDeps()
	deps.Compose, deps.MigrationHandoff = runner, &fakeMigrationHandoff{}
	m := NewModel(deps)
	m.migrationPending, m.migrationLease = true, &migration.PreInstallMigrationLease{}
	m.composeServices = []string{compose.PostgreSQLService, compose.BackendService, compose.WebService}
	updated, _ := m.Update(DeployStartedMsg{})
	m = updated.(Model)
	if result := m.deploy.runDeploy(); result != (DeployCompleteMsg{}) {
		t.Fatalf("deploy = %#v", result)
	}
	if want := []string{"remove-stopped", "up", "create:backend"}; !slices.Equal(runner.CallOrder, want) {
		t.Fatalf("order = %v, want %v", runner.CallOrder, want)
	}
	if got := runner.UpCalls[0].Services; !slices.Equal(got, []string{compose.PostgreSQLService, compose.WebService}) {
		t.Fatalf("started = %v", got)
	}
}

func TestTheWorkspaceStaysMarkedUntilTheMigrationEndsWell(t *testing.T) {
	dir := t.TempDir()
	deps := buildTestDeps()
	deps.MigrationHandoff = &fakeMigrationHandoff{}
	deps.WorkspaceDir = dir
	m := NewModel(deps)
	m.migrationPending, m.migrationLease = true, &migration.PreInstallMigrationLease{}
	updated, _ := m.Update(PortsConfirmedMsg{FinalPorts: map[string]int{"POSTGRES_PORT": 5432}})
	m = updated.(Model)
	m.envwrite.Init()()
	if _, err := os.Stat(workspace.MigrationMarkerPath(dir)); err != nil {
		t.Fatalf("marker while migrating: %v", err)
	}
	m.completeMigrationSuccess(InstallSuccessMsg{})()
	if _, err := os.Stat(workspace.MigrationMarkerPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("marker after success: %v", err)
	}
}
