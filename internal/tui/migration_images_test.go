package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/assets"
	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/installation"
	"github.com/jcaltamar/alice-installer/internal/migration"
)

// pullingCompose records what was pulled while the rendered files still exist.
type pullingCompose struct {
	compose.FakeComposeRunner
	order    *[]string
	rendered string
}

func (c *pullingCompose) Pull(ctx context.Context, files []string, envFile string, services []string, progress chan<- compose.PullProgressMsg) error {
	*c.order = append(*c.order, "pull "+strings.Join(services, " "))
	for _, path := range []string{files[0], envFile, filepath.Join(filepath.Dir(files[0]), "backend-auth.conf"), filepath.Join(filepath.Dir(files[0]), "websocket-auth.conf")} {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		return err
	}
	c.rendered = string(data)
	return c.FakeComposeRunner.Pull(ctx, files, envFile, services, progress)
}

type orderedBackup struct {
	fakeLegacyBackupAction
	order *[]string
}

func (b *orderedBackup) Run(ctx context.Context, plan migration.BackupPlan) migration.BackupResult {
	*b.order = append(*b.order, "backup")
	return b.fakeLegacyBackupAction.Run(ctx, plan)
}

func confirmBackup(t *testing.T, runner *pullingCompose) (Model, *orderedBackup, *fakeMigrationHandoff) {
	t.Helper()
	deps := buildTestDeps()
	deps.Compose = runner
	deps.Assets = TemplateAssets{BaselineYAML: assets.DockerComposeYAML, EnvExample: assets.EnvExample}
	deps.RequiredTCPPorts = map[string]int{"POSTGRES_PORT": 5432}
	backup := &orderedBackup{order: runner.order, fakeLegacyBackupAction: fakeLegacyBackupAction{result: migration.BackupResult{Outcome: migration.BackupValidated, DumpPath: "/safe/a.dump", SourceHost: "127.0.0.1", SourcePort: 5435}}}
	handoff := &fakeMigrationHandoff{}
	deps.LegacyBackupAction, deps.MigrationHandoff = backup, handoff
	deps.LegacyRestoreAction = &fakeLegacyRestoreAction{}
	m := NewModel(deps)
	m.state = StateBackupConfirm
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	return runBatchFirst(t, updated.(Model), cmd), backup, handoff
}

// runBatchFirst delivers the work of a batch and skips its progress readers.
func runBatchFirst(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		msg = batch[0]()
	}
	updated, next := m.Update(msg)
	m = updated.(Model)
	if m.state == StateBackupRunning && next != nil {
		return runBatchFirst(t, m, next)
	}
	return m
}

func TestMigrationPullsTheNewImagesBeforeTheBackup(t *testing.T) {
	order := &[]string{}
	runner := &pullingCompose{order: order, FakeComposeRunner: compose.FakeComposeRunner{LegacyPorts: map[int]string{6379: compose.RedisService, 8554: compose.RTSPService}}}
	m, _, handoff := confirmBackup(t, runner)
	want := []string{"pull postgresql-master backend websocket web", "backup"}
	if !slices.Equal(*order, want) || m.state != StateMigrationConfirm || handoff.beginCalls != 0 {
		t.Fatalf("order = %v, state = %v", *order, m.state)
	}
	if !slices.Contains(runner.CallOrder, "check-images") {
		t.Fatalf("pulled images were not checked: %v", runner.CallOrder)
	}
	if !strings.Contains(runner.rendered, "BACKEND_IMAGE=jcaltamare/aliceguardian:backend\n") {
		t.Fatalf("pull used other images: %q", runner.rendered)
	}
}

func TestMigrationStopsWithNothingTouchedWhenAnImageCannotBeObtained(t *testing.T) {
	for name, runner := range map[string]*pullingCompose{
		"pull fails":      {FakeComposeRunner: compose.FakeComposeRunner{PullErr: errors.New("manifest unknown")}},
		"image is absent": {FakeComposeRunner: compose.FakeComposeRunner{Missing: []string{"registry/absent:1"}}},
	} {
		t.Run(name, func(t *testing.T) {
			runner.order = &[]string{}
			m, _, handoff := confirmBackup(t, runner)
			if slices.Contains(*runner.order, "backup") || handoff.beginCalls != 0 || m.state != StateMigrationResult {
				t.Fatalf("order = %v, begins = %d, state = %v", *runner.order, handoff.beginCalls, m.state)
			}
			view := m.View()
			for _, want := range []string{"Nothing was stopped, removed or renamed.", "images of the new services", "stage=migration-images"} {
				if !strings.Contains(view, want) {
					t.Errorf("view lacks %q:\n%s", want, view)
				}
			}
		})
	}
}

func TestMigrationDoesNotPullAgainOnceTheOldSystemIsStopped(t *testing.T) {
	for _, msg := range []tea.Msg{EnvWrittenMsg{Path: "/workspace/target"}, PullStartedMsg{}} {
		runner := &compose.FakeComposeRunner{}
		deps := buildTestDeps()
		deps.Compose, deps.MigrationHandoff = runner, &fakeMigrationHandoff{}
		m := NewModel(deps)
		m.state, m.migrationPending = StateEnvWrite, true
		m.migrationLease = &migration.PreInstallMigrationLease{}
		updated, _ := m.Update(msg)
		if got := updated.(Model).state; got != StateMigrationAuthCheck || len(runner.PullCalls) != 0 {
			t.Fatalf("%T: state = %v, pulls = %d", msg, got, len(runner.PullCalls))
		}
	}
}

func TestMigrationHandsOverTheSourceEndpointAndSaysWhyPM2WasNotStarted(t *testing.T) {
	runner := &pullingCompose{order: &[]string{}}
	m, _, handoff := confirmBackup(t, runner)
	m, cmd := m.beginMigrationQuiescence()
	m = runBatchFirst(t, m, cmd)
	if handoff.lastBackupRef.SourceHost != "127.0.0.1" || handoff.lastBackupRef.SourcePort != 5435 {
		t.Fatalf("backup reference = %+v", handoff.lastBackupRef)
	}
	m.state, m.recoveryRan = StateMigrationRecovery, true
	updated, _ := m.Update(MigrationRecoveryCompletedMsg{Recovery: installation.PM2Recovery{Code: migration.LegacyPostgreSQLNotReadyCode}, Err: errors.New("timeout")})
	view := updated.(Model).View()
	for _, want := range []string{"Recovery status: legacy-postgres-not-ready", "did not accept connections at 127.0.0.1:5435", "old application was not started", "pg_isready"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestBackupResultShowsWhatIsMissing(t *testing.T) {
	m := NewModel(buildTestDeps())
	m.state = StateBackupResult
	m.backupResult = migration.BackupResult{Outcome: migration.BackupPreconditionFailed, Detail: "needs 31.0 GiB free"}
	if view := m.View(); !strings.Contains(view, "needs 31.0 GiB free") || !strings.Contains(view, "Nothing was stopped") {
		t.Fatalf("view = %q", view)
	}
}

func TestKeysDoNotRestartARunningRecovery(t *testing.T) {
	for _, key := range []tea.KeyMsg{{Type: tea.KeyCtrlC}, {Type: tea.KeyEsc}, {Type: tea.KeyRunes, Runes: []rune("q")}} {
		deps := buildTestDeps()
		deps.MigrationHandoff = &fakeMigrationHandoff{}
		m := NewModel(deps)
		m.state, m.migrationPending = StateMigrationRecovery, true
		m.migrationLease = &migration.PreInstallMigrationLease{}
		updated, cmd := m.Update(key)
		if got := updated.(Model).state; got != StateMigrationRecovery || cmd != nil {
			t.Fatalf("%q: state = %v, cmd = %v", key.String(), got, cmd != nil)
		}
	}
}
