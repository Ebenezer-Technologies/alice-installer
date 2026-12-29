package tui

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/installation"
	"github.com/jcaltamar/alice-installer/internal/migration"
	"github.com/jcaltamar/alice-installer/internal/theme"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func TestGoingBackByTheSuccessScreenOffersTheMigrationAgain(t *testing.T) {
	dir := t.TempDir()
	paths := workspace.RequiredArtifactPaths(dir)
	for _, path := range []string{paths.EnvFile, paths.BaseFile} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	offered := func() bool {
		detection := installation.Classify(
			installation.WorkspaceProbe{WorkspaceDir: dir}.Probe(context.Background()),
			installation.ProbeResult{Presence: installation.PresencePresent},
		)
		return NewContextMenuModel(theme.Default(), detection).hasAction(ContextActionMigration)
	}
	if offered() {
		t.Fatal("offered to a migrated client that works")
	}

	note, _ := Model{deps: Dependencies{WorkspaceDir: dir}}.retirementLines(migration.Retirement{RestartPolicy: "always"})
	rest := note
	for _, step := range []string{
		"sudo docker stop alice_backend alice_websocket\n",
		"sudo docker stop alice_web alice_postgresql-master\n",
		"sudo docker update --restart=no alice_backend alice_web\n",
		"sudo docker update --restart=no alice_postgresql-master\n",
		"sudo docker update --restart=always postgres_postgresql-master_1\n",
		"sudo docker start postgres_postgresql-master_1\n",
		"sudo pm2 list\n",
		"sudo pm2 start <id>",
		"sudo pm2 save\n",
		"touch " + workspace.MigrationMarkerPath(dir) + "\n",
	} {
		_, after, found := strings.Cut(rest, step)
		if !found {
			t.Fatalf("step %q is missing or out of order in:\n%s", step, note)
		}
		rest = after
	}
	// The terminal cuts longer lines; the path is the operator's.
	for _, line := range strings.Split(note, "\n") {
		if !strings.Contains(line, dir) && len(line) > 78 {
			t.Errorf("line of %d columns: %q", len(line), line)
		}
	}

	if err := os.WriteFile(workspace.MigrationMarkerPath(dir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !offered() {
		t.Fatal("not offered after going back")
	}
}
