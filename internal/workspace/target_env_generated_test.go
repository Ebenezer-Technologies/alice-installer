package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/assets"
	"github.com/jcaltamar/alice-installer/internal/envgen"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/secrets"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

func readTarget(t *testing.T, content []byte) (workspace.TargetDatabaseConfig, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return (workspace.TargetEnvFileReader{}).ReadTargetDatabase(context.Background(), path)
}

func TestTargetEnvReaderAcceptsWhatTheInstallerGenerates(t *testing.T) {
	templater := envgen.Templater{PasswordGen: secrets.CryptoRandGenerator{}}
	for attempt := range 200 {
		rendered, err := templater.Render(assets.EnvExample, envgen.Input{Workspace: "site-1", Arch: platform.ArchAMD64, Ports: envgen.PortsConfig{PostgresPort: 5432}, GeneratePassword: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readTarget(t, rendered); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
}

func TestTargetEnvReaderAcceptsEqualsSignsInValues(t *testing.T) {
	cfg, err := readTarget(t, []byte("POSTGRES_HOST=127.0.0.1\nPOSTGRES_PORT=5432\nPOSTGRES_USER=alice\nPOSTGRES_PASSWORD=abc==\nPOSTGRES_DATABASE=alice\nTELEGRAM_API=path?token=1\n"))
	if err != nil || cfg.User != "alice" {
		t.Fatalf("config=%v err=%v", cfg, err)
	}
}
