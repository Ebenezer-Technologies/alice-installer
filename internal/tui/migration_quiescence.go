package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jcaltamar/alice-installer/internal/installation"
	"github.com/jcaltamar/alice-installer/internal/migration"
	"github.com/jcaltamar/alice-installer/internal/runlog"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

// MigrationHandoff owns the PM2 lease outside the TUI policy layer.
type MigrationHandoff interface {
	Begin(context.Context, migration.BackupRef, string, migration.ContainerDisposition) (*migration.PreInstallMigrationLease, error)
	CompleteSuccess(*migration.PreInstallMigrationLease) error
	CompleteFailure(*migration.PreInstallMigrationLease) (installation.PM2Recovery, error)
}

type MigrationQuiescenceCompletedMsg struct {
	Lease *migration.PreInstallMigrationLease
	Err   error
}

type MigrationRecoveryCompletedMsg struct {
	Recovery     installation.PM2Recovery
	Err          error
	StackStopErr error
}

type MigrationSuccessCompletedMsg struct {
	Retirement migration.Retirement
	Success    InstallSuccessMsg
	Err        error
}

// MigrationAbandonedMsg is the explicit terminal signal for a migration that
// cannot continue through the ordinary installer state machine.
type MigrationAbandonedMsg struct{}

func (m Model) authorizeMigrationQuiescence() (Model, tea.Cmd) {
	if m.deps.MigrationAuthRefresher == nil {
		return m.beginMigrationQuiescence()
	}
	m.state = StateMigrationAuthRefresh
	m.quiescenceAuthPending = true
	return m, m.deps.MigrationAuthRefresher.Refresh()
}

func (m Model) beginMigrationQuiescence() (Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.quiescenceCancel = cancel
	m.state = StateMigrationQuiescence
	handoff, runner := m.deps.MigrationHandoff, m.deps.Compose
	backup := migration.BackupRef{DumpPath: m.backupResult.DumpPath, ManifestPath: m.backupResult.ManifestPath, SHA256: m.backupResult.SHA256, Size: m.backupResult.Size, SourceHost: m.backupResult.SourceHost, SourcePort: m.backupResult.SourcePort, Environment: m.migrationEnv}
	return m, func() (msg tea.Msg) {
		defer func() {
			if recover() != nil {
				msg = MigrationQuiescenceCompletedMsg{Err: errors.New("migration quiescence failed")}
			}
		}()
		// Checked before anything is stopped: after a later failure the migration
		// is not offered again. An inspection error leaves the conflict to "up".
		if stopped, err := runner.StoppedLegacyServices(ctx); err == nil && len(stopped) > 0 {
			return MigrationQuiescenceCompletedMsg{Err: stoppedLegacyError(stopped)}
		}
		lease, err := handoff.Begin(ctx, backup, m.backupPlan.ContainerID(), m.containerDisposition)
		return MigrationQuiescenceCompletedMsg{Lease: lease, Err: err}
	}
}

func (m Model) beginMigrationRecovery() (Model, tea.Cmd) {
	if !m.hasLiveMigrationLease() {
		m.state = StateMigrationResult
		return m, nil
	}
	if m.restoreCancel != nil {
		m.restoreCancel()
		m.restoreCancel = nil
	}
	if m.quiescenceCancel != nil {
		m.quiescenceCancel()
		m.quiescenceCancel = nil
	}
	m.state = StateMigrationAuthRefresh
	m.migrationRecoveryAuthPending = true
	m.log(runlog.Event{Event: "migration-auth-refresh", Stage: "recovery-authorization", Status: "requested"})
	if m.deps.MigrationAuthRefresher == nil {
		return m, func() tea.Msg {
			return MigrationAuthorizationRefreshCompletedMsg{Err: errors.New("migration authorization refresher is unavailable")}
		}
	}
	return m, m.deps.MigrationAuthRefresher.Refresh()
}

func (m Model) beginAuthorizedMigrationRecovery() (Model, tea.Cmd) {
	if !m.hasLiveMigrationLease() {
		m.state = StateMigrationResult
		return m, nil
	}
	m.state = StateMigrationRecovery
	m.log(runlog.Event{Event: "recovery-start", Stage: "recovery", Status: "started"})
	handoff, lease := m.deps.MigrationHandoff, m.migrationLease
	runner, files, envFile := m.deps.Compose, m.composeFiles, m.envPath
	m.recoveryRan, m.recoveryTargets = true, lease.PM2Targets()
	return m, func() (msg tea.Msg) {
		defer func() {
			if recover() != nil {
				msg = MigrationRecoveryCompletedMsg{Err: errors.New("migration recovery failed")}
			}
		}()
		// The new stack holds the ports the old system needs to start again.
		var stopErr error
		if len(files) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			stopErr = runner.StopNewStack(ctx, files, envFile)
			cancel()
		}
		recovery, err := handoff.CompleteFailure(lease)
		return MigrationRecoveryCompletedMsg{Recovery: recovery, Err: err, StackStopErr: stopErr}
	}
}

func (m Model) completeMigrationSuccess(success InstallSuccessMsg) tea.Cmd {
	handoff, lease := m.deps.MigrationHandoff, m.migrationLease
	marker := workspace.MigrationMarkerPath(m.workspaceDir())
	return func() (msg tea.Msg) {
		defer func() {
			if recover() != nil {
				msg = MigrationSuccessCompletedMsg{Success: success, Err: errors.New("migration completion failed")}
			}
		}()
		err := handoff.CompleteSuccess(lease)
		if err == nil {
			if removeErr := os.Remove(marker); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				lease.Retirement.Pending = append(lease.Retirement.Pending, "rm "+marker)
			}
		}
		return MigrationSuccessCompletedMsg{Success: success, Err: err, Retirement: lease.Retirement}
	}
}

func (m Model) hasLiveMigrationLease() bool {
	return m.migrationPending && m.migrationLease != nil && m.deps.MigrationHandoff != nil
}

func boundedRecoveryCode(recovery installation.PM2Recovery, err error) string {
	if recovery.Code == migration.LegacyPostgreSQLNotReadyCode {
		return recovery.Code
	}
	if recovery.Code == migration.DispositionRecoveryUnprovenCode {
		return recovery.Code
	}
	if err != nil {
		return "pm2-recovery-unproven"
	}
	if recovery.Verified && recovery.Code == "pm2-recovery-verified" {
		return recovery.Code
	}
	return "pm2-recovery-unproven"
}

// finalBackupExplanation covers a failure between stopping PM2 and PostgreSQL.
func (m Model) finalBackupExplanation(failure migration.FinalBackupError) string {
	text := "The final copy of the old database could not be taken: " + failure.Detail + "."
	if failure.Code == migration.OtherClientsCode {
		text = "Other clients are connected to the old database and could write after the copy: " + failure.Detail + ".\nClose them and run the installer again."
	}
	text += "\nPostgreSQL was never stopped and nothing was removed."
	if !m.recoveryRan {
		text += " The old application was started again."
	}
	return text
}

// manualRecoverySteps are the commands that bring the legacy system back; the
// RUNBOOK lists the same ones.
func (m Model) manualRecoverySteps() string {
	var steps strings.Builder
	if m.newStackStopFailed {
		steps.WriteString("The new services could not be stopped and may still hold the old ports.\n")
	}
	steps.WriteString("If the old system does not answer, start it by hand:\n")
	if len(m.composeFiles) > 0 {
		steps.WriteString("sudo docker stop alice_backend alice_websocket alice_web alice_postgresql-master\n")
		steps.WriteString("sudo docker update --restart=no alice_backend alice_web alice_postgresql-master\n")
	}
	steps.WriteString("sudo docker start " + migration.LegacyPostgreSQLMasterName + "\n")
	if host := m.backupResult.SourceHost; host != "" {
		fmt.Fprintf(&steps, "Wait until this says it is accepting connections:\nsudo docker run --rm --network host %s \\\n  pg_isready -h %s -p %d\n", migration.PostgreSQLClientImage, host, m.backupResult.SourcePort)
	}
	if len(m.recoveryTargets) > 0 {
		steps.WriteString("sudo pm2 start")
		for _, target := range m.recoveryTargets {
			fmt.Fprintf(&steps, " %d", target.PMID)
		}
		steps.WriteString("\n")
	}
	if dump := m.backupResult.DumpPath; dump != "" {
		fmt.Fprintf(&steps, "Do not delete the backups in %s/. Legacy database: %s\n", filepath.Dir(dump), dump)
	}
	return steps.String()
}

// stoppedLegacyError lists legacy services whose stopped container holds the name.
type stoppedLegacyError []string

func (e stoppedLegacyError) Error() string {
	var message strings.Builder
	message.WriteString("Nothing was stopped, removed or renamed.\n")
	for _, service := range e {
		fmt.Fprintf(&message, "The stopped container alice_%[1]s holds the name the new %[1]s needs. To keep using it: sudo docker start alice_%[1]s. To have a new one created instead: sudo docker rm alice_%[1]s.\n", service)
	}
	message.WriteString("Then run the installer again.")
	return message.String()
}

func boundedQuiescenceCode(err error) string {
	if errors.As(err, new(stoppedLegacyError)) {
		return "legacy-container-stopped"
	}
	var final migration.FinalBackupError
	if errors.As(err, &final) {
		return final.Code
	}
	var failure installation.QuiescenceError
	if errors.As(err, &failure) {
		switch failure.Code {
		case "pm2-observation-unavailable", "pm2-correlation-failed", "pm2-state-changed", "pm2-stop-failed", "pm2-stop-unproven", "pm2-final-state-unproven":
			return failure.Code
		}
	}
	if errors.Is(err, migration.ErrSudoDockerPermission) {
		return migration.SudoDockerPermissionCode
	}
	return "pm2-quiescence-unavailable"
}

func boundedQuiescenceDiagnostic(err error) *installation.PM2ObservationDiagnostic {
	var failure installation.QuiescenceError
	if !errors.As(err, &failure) || failure.Diagnostic == nil || failure.Code != "pm2-observation-unavailable" && failure.Code != "pm2-stop-unproven" {
		return nil
	}
	diagnostic := *failure.Diagnostic
	return &diagnostic
}

func (m Model) migrationQuiescenceView() string {
	return m.deps.Theme.TextMuted.Render("Stopping the legacy application, taking the final copy of its database and stopping PostgreSQL.\nWith a large database this takes long. Press Escape to cancel safely.\n")
}

func (m Model) migrationRecoveryView() string {
	return m.deps.Theme.TextMuted.Render("Completing the legacy recovery: PM2 starts once the old PostgreSQL accepts connections (up to " + migration.LegacyPostgreSQLReadyLimit.String() + "). Do not close the installer.\n")
}

func (m Model) migrationTerminalView() string {
	var message strings.Builder
	message.WriteString("Migration did not complete.\n")
	message.WriteString("The installer did not report installation success.\n")
	if m.originalFailure != nil {
		code := "install-failed"
		if m.originalFailure.Stage != "" {
			code = m.originalFailure.Stage + "-failed"
		}
		message.WriteString("Original failure: stage=" + m.originalFailure.Stage + " code=" + code + "\n")
	}
	if r := m.restoreResult; r.Outcome != migration.RestoreSucceeded {
		fmt.Fprintf(&message, "Original failure: stage=%s code=%s outcome=%s rollback=%s\n", restoreStageName(r.FailedStage), r.Code, restoreOutcomeName(r.Outcome), rollbackName(r.Rollback))
	}
	message.WriteString("Recovery status: " + m.migrationRecoveryCode + "\n")
	if m.migrationRecoveryCode == migration.LegacyPostgreSQLNotReadyCode {
		fmt.Fprintf(&message, "The old PostgreSQL did not accept connections at %s:%d (limit %s), so the old application was not started.\n", m.backupResult.SourceHost, m.backupResult.SourcePort, migration.LegacyPostgreSQLReadyLimit)
	}
	if m.recoveryRan {
		message.WriteString(m.manualRecoverySteps())
	}
	var stopped stoppedLegacyError
	var images imagesUnavailableError
	var taken portsTakenError
	if m.originalFailure != nil && (errors.As(m.originalFailure.Err, &stopped) || errors.As(m.originalFailure.Err, &images) || errors.As(m.originalFailure.Err, &taken)) {
		message.WriteString("\n" + m.originalFailure.Err.Error() + "\n\n")
	}
	var final migration.FinalBackupError
	if m.originalFailure != nil && errors.As(m.originalFailure.Err, &final) {
		message.WriteString("\n" + m.finalBackupExplanation(final) + "\n\n")
	}
	if m.deps.LogPath != "" {
		message.WriteString("Log: " + m.deps.LogPath + "\n")
	}
	if diagnostic := m.migrationDiagnostic; diagnostic != nil {
		stage, operation, command, cause := diagnostic.Stage, diagnostic.Operation, diagnostic.Command, diagnostic.Cause
		if diagnostic.StopProofTimedOut || diagnostic.StopProofCancelled {
			stage = "stop-proof"
			operation = "stopped-and-released"
			command = fmt.Sprintf("sudo -n pm2 stop %d", diagnostic.PMID)
			cause = diagnostic.String()
		} else if diagnostic.RecoveryProofTimedOut || diagnostic.RecoveryProofCancelled {
			stage = "recovery-proof"
			operation = "online-port-proc"
			command = fmt.Sprintf("sudo -n pm2 start %d", diagnostic.PMID)
			cause = diagnostic.String()
		}
		message.WriteString("\nDebug:\n")
		for _, field := range []struct{ label, value string }{{"Stage", stage}, {"Operation", operation}, {"Command", command}, {"Cause", cause}} {
			if field.value != "" {
				message.WriteString(field.label + ": " + field.value + "\n")
			}
		}
	}
	view := strings.TrimSuffix(message.String(), "\n")
	if m.width > 0 {
		view = lipgloss.NewStyle().Width(m.width).Render(view)
	}
	return m.deps.Theme.Danger.Render(view + "\n")
}
