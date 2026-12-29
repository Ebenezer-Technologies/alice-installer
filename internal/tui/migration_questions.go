package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/migration"
)

// portsTakenError names the chosen ports that are busy once the old system stopped.
type portsTakenError []string

func (e portsTakenError) Error() string {
	return "A port chosen before the stop is now taken: " + strings.Join(e, ", ") + ".\nFree it and run the installer again."
}

// beginMigrationQuestions asks everything while the old system still runs: once
// it is stopped nothing waits for the operator.
func (m Model) beginMigrationQuestions() (Model, tea.Cmd) {
	m.migrationPlanning = true
	m.applyMigrationPortPolicy()
	m.state = StatePreflight
	return m, m.preflight.Init()
}

// takenPorts checks the chosen ports again; a conflict found now recovers.
func (m Model) takenPorts() portsTakenError {
	scan := m.portscan
	scan.required, scan.udp = map[string]int{}, map[string]int{}
	for key, port := range m.confirmedPorts {
		if _, udp := m.deps.RequiredUDPPorts[key]; udp {
			scan.udp[key] = port
		} else {
			scan.required[key] = port
		}
	}
	var taken portsTakenError
	for _, conflict := range scan.scanAll().Conflicts {
		taken = append(taken, fmt.Sprintf("%s %d", conflict.Key, conflict.Requested))
	}
	return taken
}

// retirementLines tells what the success screen must say about the old system.
func (m Model) retirementLines(done migration.Retirement) (note, warning string) {
	if policy := done.RestartPolicy; policy != "" && policy != "no" && m.containerDisposition != migration.DispositionRemove {
		note = fmt.Sprintf("The old PostgreSQL had restart policy %q. To go back:\n  sudo docker update --restart=%s %s\n  then start its PM2 processes and run: sudo pm2 save", policy, policy, migration.LegacyPostgreSQLMasterName)
	}
	if len(done.Pending) > 0 {
		warning = "Left to do by hand, or the old system may come back after a reboot:\n  " + strings.Join(done.Pending, "\n  ")
	}
	return note, warning
}
