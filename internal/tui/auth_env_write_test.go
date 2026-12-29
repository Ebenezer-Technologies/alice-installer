package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/assets"
)

func assertMediaAuth(t *testing.T, dir, want string) {
	t.Helper()
	for _, name := range []string{"backend-auth.conf", "websocket-auth.conf"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "ALICE_MEDIA_AUTH="+want+"\n") {
			t.Fatalf("%s: media mode is not %s", name, want)
		}
	}
}

// The pull and deploy screens start only after EnvWrittenMsg.
func TestEnvWriteCreatesAuthValuesBeforeItFinishes(t *testing.T) {
	for _, tt := range []struct {
		name, installed, want string
	}{
		{name: "new installation", want: "enforce"},
		{name: "installer run again over an installation", installed: "services: {}\n", want: "warn"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.installed != "" {
				if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(tt.installed), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if msg, ok := buildEnvWriteModelWithRealAssets(dir).Init()().(EnvWrittenMsg); !ok {
				t.Fatalf("message = %T", msg)
			}
			assertMediaAuth(t, dir, tt.want)
		})
	}
}

func TestEnvWriteStopsOnUnusableAuthValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backend-auth.conf"), []byte("JWT_SECRET=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg, ok := buildEnvWriteModelWithRealAssets(dir).Init()().(InstallFailureMsg)
	if !ok || msg.Stage != "env-write" || !strings.Contains(msg.Err.Error(), "JWT_SECRET") {
		t.Fatalf("message = %#v", msg)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("workspace entries = %d, want only the file that was there", len(entries))
	}
}

func TestModelEnvWriteUsesWarnForALegacyMigration(t *testing.T) {
	for _, tt := range []struct {
		name      string
		migrating bool
		want      string
	}{
		{name: "new installation", want: "enforce"},
		{name: "legacy migration", migrating: true, want: "warn"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			deps := buildTestDeps()
			deps.WorkspaceDir = dir
			deps.Assets = TemplateAssets{BaselineYAML: assets.DockerComposeYAML, EnvExample: assets.EnvExample}
			m := NewModel(deps)
			m.migrationPending = tt.migrating
			m.workspaceName = "test"
			_, cmd := m.Update(PortsConfirmedMsg{FinalPorts: map[string]int{}})
			if cmd == nil {
				t.Fatal("no command")
			}
			msg := cmd()
			if _, ok := msg.(EnvWrittenMsg); !ok {
				t.Fatalf("message = %#v", msg)
			}
			assertMediaAuth(t, dir, tt.want)
		})
	}
}
