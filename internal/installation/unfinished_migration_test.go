package installation

import (
	"context"
	"os"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func TestAnUnfinishedMigrationIsOfferedAgain(t *testing.T) {
	dir := t.TempDir()
	paths := workspace.RequiredArtifactPaths(dir)
	for _, path := range []string{paths.EnvFile, paths.BaseFile} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacy := ProbeResult{Presence: PresencePresent}
	detect := func(legacy ProbeResult) State {
		return Classify(WorkspaceProbe{WorkspaceDir: dir}.Probe(context.Background()), legacy).State
	}
	if got := detect(legacy); got != StateConflict {
		t.Fatalf("finished workspace beside the old system = %v", got)
	}
	if err := os.WriteFile(workspace.MigrationMarkerPath(dir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detect(legacy); got != StateLegacyPM2 {
		t.Fatalf("unfinished migration = %v", got)
	}
	if got := detect(ProbeResult{Presence: PresenceAbsent}); got != StateCurrent {
		t.Fatalf("without an old system = %v", got)
	}
}
