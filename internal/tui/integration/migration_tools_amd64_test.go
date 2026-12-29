//go:build integration

package integration

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// TestMigrationClientTools runs the migration's real PostgreSQL commands in the
// package CI covers; the test lives next to the unexported code it drives.
func TestMigrationClientTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("Docker CLI is unavailable")
	}
	cmd := exec.Command("go", "test", "-tags=integration", "-count=1", "-run", "^TestMigration(ClientTools|RecoveryAndImages|Reboot)Integration$", "./internal/migration/")
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "ALICE_MIGRATION_INTEGRATION=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("migration client tools: %v\n%s", err, out)
	}
}
