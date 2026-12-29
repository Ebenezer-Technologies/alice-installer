package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/migration"
)

func TestTheFinalCopyIsTheOneRestored(t *testing.T) {
	deps := buildTestDeps()
	restore := &fakeLegacyRestoreAction{result: migration.RestoreResult{Outcome: migration.RestoreSucceeded}}
	deps.LegacyRestoreAction, deps.MigrationHandoff = restore, &fakeMigrationHandoff{}
	m := NewModel(deps)
	m.migrationEnv = migration.EnvironmentProduction
	m.backupResult = migration.BackupResult{DumpPath: "/opt/alice/backups/first.dump", SHA256: "first", Size: 1}
	handoff := deps.MigrationHandoff.(*fakeMigrationHandoff)
	m, cmd := m.beginMigrationQuiescence()
	cmd()
	if handoff.lastBackupRef.Environment != migration.EnvironmentProduction {
		t.Fatalf("reference = %+v", handoff.lastBackupRef)
	}
	updated, _ := m.Update(MigrationQuiescenceCompletedMsg{Lease: &migration.PreInstallMigrationLease{Final: migration.BackupRef{DumpPath: "/opt/alice/backups/final.dump", ManifestPath: "/opt/alice/backups/final.json", SHA256: "final", Size: 2}}})
	m = updated.(Model)
	if m.backupResult.DumpPath != "/opt/alice/backups/final.dump" || m.backupResult.ManifestPath != "/opt/alice/backups/final.json" || m.backupResult.SHA256 != "final" || m.backupResult.Size != 2 {
		t.Fatalf("backup to restore = %+v", m.backupResult)
	}
}

func TestFailedFinalCopySaysWhatHappened(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want []string
	}{
		{migration.FinalBackupError{Code: migration.FinalBackupFailedCode, Detail: "backup-dump"}, []string{"Recovery status: final-backup-failed", "stage=migration-final-backup", "backup-dump", "PostgreSQL was never stopped", "old application was started again"}},
		{migration.FinalBackupError{Code: migration.OtherClientsCode, Detail: "report (psql)"}, []string{"Recovery status: legacy-database-has-other-clients", "report (psql)", "Close them", "PostgreSQL was never stopped"}},
	} {
		m := NewModel(buildTestDeps())
		m.state = StateMigrationQuiescence
		updated, _ := m.Update(MigrationQuiescenceCompletedMsg{Err: tt.err})
		view := updated.(Model).View()
		for _, want := range tt.want {
			if !strings.Contains(view, want) {
				t.Errorf("view lacks %q:\n%s", want, view)
			}
		}
	}
}

func TestRemoveOptionKeepsTheContainerUntilSuccess(t *testing.T) {
	m := NewModel(buildTestDeps())
	m.containerDisposition = migration.DispositionRemove
	if view := m.migrationRemoveConfirmationView(); !strings.Contains(view, "only after the migration ends well") {
		t.Errorf("confirmation = %q", view)
	}
	if steps := m.manualRecoverySteps(); !strings.Contains(steps, "sudo docker start postgres_postgresql-master_1") {
		t.Errorf("steps = %q", steps)
	}
}

func TestContainerNotRemovedStillReportsSuccess(t *testing.T) {
	m := NewModel(buildTestDeps())
	m.state = StateMigrationSuccess
	updated, _ := m.Update(MigrationSuccessCompletedMsg{Err: migration.ErrLegacyContainerNotRemoved})
	m = updated.(Model)
	view := m.View()
	if m.state != StateResult || !strings.Contains(view, "Installation complete") || !strings.Contains(view, "sudo docker rm postgres_postgresql-master_1") {
		t.Fatalf("state = %v, view = %q", m.state, view)
	}
}

type countingValidator struct{ calls *int }

func (v countingValidator) Validate() tea.Cmd {
	return func() tea.Msg { *v.calls++; return MigrationAuthorizationCheckedMsg{} }
}

func TestSudoAuthorizationIsKeptAliveDuringTheLongSteps(t *testing.T) {
	sudoKeepAliveInterval = time.Millisecond
	t.Cleanup(func() { sudoKeepAliveInterval = time.Minute })
	for _, tt := range []struct {
		name            string
		state           State
		live            bool
		validates, goes bool
	}{
		{"pulling images", StateMigrationImages, false, true, true},
		{"first backup", StateBackupRunning, false, true, true},
		{"quiescence and final copy", StateMigrationQuiescence, false, true, true},
		{"deploy with services stopped", StateDeploy, true, true, true},
		{"restore", StateDatabaseRestore, true, true, true},
		{"recovery", StateMigrationRecovery, true, true, true},
		{"waiting for the operator", StateMigrationConfirm, false, false, true},
		{"ended", StateMigrationResult, false, false, false},
		{"done", StateResult, false, false, false},
		{"backup refused", StateBackupResult, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			deps := buildTestDeps()
			deps.MigrationAuthValidator = countingValidator{&calls}
			deps.MigrationHandoff = &fakeMigrationHandoff{}
			m := NewModel(deps)
			m.state = tt.state
			if tt.live {
				m.migrationPending, m.migrationLease = true, &migration.PreInstallMigrationLease{}
			}
			updated, cmd := m.Update(sudoKeepAliveMsg{})
			if (cmd != nil) != tt.goes || updated.(Model).state != tt.state {
				t.Fatalf("cmd = %v, state = %v", cmd != nil, updated.(Model).state)
			}
			if cmd == nil {
				return
			}
			if batch, ok := cmd().(tea.BatchMsg); ok {
				if msg := batch[0](); msg != nil {
					t.Fatalf("keep-alive result = %T, want none", msg)
				}
			}
			if (calls == 1) != tt.validates {
				t.Fatalf("validations = %d", calls)
			}
		})
	}
}

func TestSudoKeepAliveStartsWithTheFirstLongStep(t *testing.T) {
	sudoKeepAliveInterval = time.Millisecond
	t.Cleanup(func() { sudoKeepAliveInterval = time.Minute })
	deps := buildTestDeps()
	deps.LegacyBackupAction = &fakeLegacyBackupAction{preflightErr: errors.New("unused")}
	calls := 0
	deps.MigrationAuthValidator = countingValidator{&calls}
	m := NewModel(deps)
	m.state = StateBackupConfirm
	_, cmd := m.Update(BackupConfirmedMsg{})
	batch := cmd().(tea.BatchMsg)
	if _, ok := batch[len(batch)-1]().(sudoKeepAliveMsg); !ok {
		t.Fatal("no keep-alive tick was started")
	}
}
