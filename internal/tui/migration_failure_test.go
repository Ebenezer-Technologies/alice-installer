package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/installation"
	"github.com/jcaltamar/alice-installer/internal/migration"
)

type orderedHandoff struct {
	fakeMigrationHandoff
	order *[]string
}

func (h *orderedHandoff) CompleteFailure(lease *migration.PreInstallMigrationLease) (installation.PM2Recovery, error) {
	*h.order = append(*h.order, "recover-legacy")
	return h.fakeMigrationHandoff.CompleteFailure(lease)
}

type orderedCompose struct {
	compose.FakeComposeRunner
	order *[]string
	err   error
}

func (c *orderedCompose) StopNewStack(context.Context, []string, string) error {
	*c.order = append(*c.order, "stop-new-stack")
	return c.err
}

func failedRestoreModel(composeFiles []string, stopErr error) (Model, *[]string) {
	order := &[]string{}
	deps := buildTestDeps()
	deps.Compose = &orderedCompose{order: order, err: stopErr}
	deps.MigrationHandoff = &orderedHandoff{order: order, fakeMigrationHandoff: fakeMigrationHandoff{recoveryErr: errors.New("port in use")}}
	m := NewModel(deps)
	m.state, m.migrationPending = StateDatabaseRestore, true
	m.migrationLease = &migration.PreInstallMigrationLease{}
	m.composeFiles, m.envPath = composeFiles, "/workspace/target"
	m.backupResult = migration.BackupResult{DumpPath: "/opt/alice/backups/legacy.dump"}
	return m, order
}

func recoverAfter(t *testing.T, m Model) Model {
	t.Helper()
	updated, _ := m.Update(RestoreCompletedMsg{Result: migration.RestoreResult{Outcome: migration.RestoreFailedBeforeCutover, FailedStage: migration.StageTargetBackup, Code: "restore-target-backup"}})
	m = updated.(Model)
	updated, cmd := m.Update(MigrationAuthorizationRefreshCompletedMsg{})
	m = updated.(Model)
	updated, _ = m.Update(cmd())
	return updated.(Model)
}

func TestFailedMigrationStopsTheNewStackBeforeRestartingTheOldSystem(t *testing.T) {
	m, order := failedRestoreModel([]string{"/workspace/docker-compose.yml"}, nil)
	m = recoverAfter(t, m)
	if want := []string{"stop-new-stack", "recover-legacy"}; !slices.Equal(*order, want) {
		t.Fatalf("order = %v, want %v", *order, want)
	}
	m.recoveryTargets = []migration.PM2Target{{PMID: 4}, {PMID: 5}}
	view := m.View()
	for _, want := range []string{
		"sudo pm2 start 4 5",
		"stage=target-backup code=restore-target-backup",
		"sudo docker stop alice_backend alice_websocket alice_web alice_postgresql-master",
		"sudo docker update --restart=no alice_backend alice_web alice_postgresql-master",
		"sudo docker start postgres_postgresql-master_1",
		"/opt/alice/backups/legacy.dump",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "could not be stopped") {
		t.Errorf("view reports a stop failure:\n%s", view)
	}
}

func TestFailedMigrationBeforeTheNewStackLeavesComposeAlone(t *testing.T) {
	m, order := failedRestoreModel(nil, nil)
	m = recoverAfter(t, m)
	if want := []string{"recover-legacy"}; !slices.Equal(*order, want) {
		t.Fatalf("order = %v, want %v", *order, want)
	}
	if view := m.View(); strings.Contains(view, "alice_postgresql-master") || !strings.Contains(view, "sudo docker start postgres_postgresql-master_1") {
		t.Fatalf("view = %q", view)
	}
}

func TestFailedMigrationSaysWhenTheNewStackCouldNotBeStopped(t *testing.T) {
	m, order := failedRestoreModel([]string{"/workspace/docker-compose.yml"}, errors.New("compose failed"))
	m = recoverAfter(t, m)
	if want := []string{"stop-new-stack", "recover-legacy"}; !slices.Equal(*order, want) {
		t.Fatalf("order = %v, want %v", *order, want)
	}
	if view := m.View(); !strings.Contains(view, "could not be stopped") {
		t.Fatalf("view = %q", view)
	}
}
