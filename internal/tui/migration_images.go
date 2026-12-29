package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/envgen"
	"github.com/jcaltamar/alice-installer/internal/runlog"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

// MigrationImagesReadyMsg ends the download of the new services' images.
type MigrationImagesReadyMsg struct{ Err error }

type imagesUnavailableError struct{ cause error }

func (e imagesUnavailableError) Error() string {
	return "Nothing was stopped, removed or renamed. The legacy system keeps running.\nThe images of the new services could not be obtained:\n" +
		e.cause.Error() + "\nCheck the connection and the registry, then run the installer again."
}

// beginMigrationImages pulls before the backup, so that a slow download neither
// extends the outage nor ages the backup.
func (m Model) beginMigrationImages() (Model, tea.Cmd) {
	m.state = StateMigrationImages
	m.pull = NewPullModel(m.deps.Theme, m.deps.Compose, nil, "", nil)
	m.log(runlog.Event{Event: "migration-images", Stage: "images", Status: "started"})
	deps, progress := m.deps, m.pull.progressCh
	run := func() tea.Msg {
		defer close(progress)
		return MigrationImagesReadyMsg{Err: pullMigrationImages(context.Background(), deps, progress)}
	}
	return m, tea.Batch(run, m.pull.drainNext(), keepSudoAlive())
}

// pullMigrationImages pulls and checks the images of the services the migration
// will deploy, from a throwaway copy of the files it will write later.
func pullMigrationImages(ctx context.Context, deps Dependencies, progress chan<- compose.PullProgressMsg) error {
	legacy, err := deps.Compose.LegacyServicePorts(ctx)
	if err != nil {
		return err
	}
	// The running legacy redis and rtsp are kept, as the port scan will decide.
	var kept []string
	for _, service := range legacy {
		kept = append(kept, service)
	}
	services := selectedComposeServices(kept)
	directory, err := os.MkdirTemp("", "alice-images-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	if _, err := workspace.EnsureAuthFiles(directory, true); err != nil {
		return err
	}
	rendered, err := deps.Envgen.Render(deps.Assets.EnvExample, envgen.Input{Workspace: "alice", Arch: deps.Arch.Detect(), Ports: portsConfigFromMap(deps.RequiredTCPPorts)})
	if err != nil {
		return err
	}
	composeFile, envFile := filepath.Join(directory, "docker-compose.yml"), filepath.Join(directory, ".env")
	if err := os.WriteFile(composeFile, deps.Assets.BaselineYAML, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(envFile, rendered, 0o600); err != nil {
		return err
	}
	files := []string{composeFile}
	if err := deps.Compose.Pull(ctx, files, envFile, services, progress); err != nil {
		return err
	}
	missing, err := deps.Compose.MissingImages(ctx, files, envFile, services)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("not available after the download: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (m Model) migrationImagesView() string {
	return m.deps.Theme.TextMuted.Render("Downloading the images of the new services before the backup.\nNothing has been stopped. On a slow connection this takes long; Ctrl+C quits safely.\n\n") + m.pull.View()
}
