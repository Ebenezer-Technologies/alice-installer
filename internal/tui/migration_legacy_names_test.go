package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
)

func TestMigrationStopsBeforeQuiescenceOnStoppedLegacyContainer(t *testing.T) {
	for _, tt := range []struct {
		name   string
		runner compose.FakeComposeRunner
		begins int
		want   []string
	}{
		{name: "nothing stopped", begins: 1},
		{name: "an inspection error changes nothing", runner: compose.FakeComposeRunner{LegacyErr: errors.New("boom")}, begins: 1},
		{name: "stopped redis and rtsp", runner: compose.FakeComposeRunner{Stopped: []string{"redis", "rtsp"}}, want: []string{
			"code=migration-quiescence-failed",
			"Recovery status: legacy-container-stopped",
			"Nothing was stopped, removed or renamed",
			"sudo docker start alice_redis",
			"sudo docker rm alice_redis",
			"sudo docker start alice_rtsp",
			"sudo docker rm alice_rtsp",
			"run the installer again",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps := buildTestDeps()
			handoff := &fakeMigrationHandoff{}
			deps.MigrationHandoff = handoff
			runner := tt.runner
			deps.Compose = &runner
			m, cmd := NewModel(deps).beginMigrationQuiescence()
			updated, _ := m.Update(cmd())
			m = updated.(Model)

			if handoff.beginCalls != tt.begins {
				t.Fatalf("quiescence began %d times, want %d", handoff.beginCalls, tt.begins)
			}
			if tt.begins == 1 {
				if m.state != StatePreflight {
					t.Fatalf("state = %v, want StatePreflight", m.state)
				}
				return
			}
			if m.state != StateMigrationResult || m.migrationPending || m.migrationLease != nil || len(runner.UpCalls) != 0 {
				t.Fatalf("state/pending/lease/up = %v/%t/%t/%d", m.state, m.migrationPending, m.migrationLease != nil, len(runner.UpCalls))
			}
			view := m.View()
			for _, want := range tt.want {
				if !strings.Contains(view, want) {
					t.Errorf("view lacks %q:\n%s", want, view)
				}
			}
		})
	}
}
