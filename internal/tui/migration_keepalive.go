package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

var sudoKeepAliveInterval = time.Minute

type sudoKeepAliveMsg struct{}

func keepSudoAlive() tea.Cmd {
	return tea.Tick(sudoKeepAliveInterval, func(time.Time) tea.Msg { return sudoKeepAliveMsg{} })
}

// renewSudo keeps the ticket while a Docker step can outlast it or the old
// services are stopped. "sudo -n" renews a ticket without asking for anything.
func (m Model) renewSudo() (Model, tea.Cmd) {
	switch m.state {
	case StateMigrationResult, StateResult, StateBackupResult, StateMigrationCancelled, StateMigrationBlocked, StateContextMenu:
		return m, nil
	}
	long := m.migrationPlanning || m.state == StateMigrationImages || m.state == StateBackupRunning || m.state == StateMigrationQuiescence || m.hasLiveMigrationLease()
	if !long || m.deps.MigrationAuthValidator == nil {
		return m, keepSudoAlive()
	}
	validate := m.deps.MigrationAuthValidator.Validate()
	// Its answer is dropped: the step that needs sudo reports the failure.
	return m, tea.Batch(func() tea.Msg { validate(); return nil }, keepSudoAlive())
}
