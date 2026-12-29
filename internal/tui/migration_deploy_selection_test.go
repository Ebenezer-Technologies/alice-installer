package tui

import (
	"slices"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/migration"
	"github.com/jcaltamar/alice-installer/internal/ports"
)

func TestMigrationOccupiedLegacyPortsSelectComposeServices(t *testing.T) {
	allServices := compose.AllServices()
	tests := []struct {
		name        string
		occupiedTCP []int
		occupiedUDP []int
		legacyPorts map[int]string
		want        []string
	}{
		{name: "no occupied legacy ports keeps all services", want: allServices},
		{name: "proven legacy redis excludes only redis", occupiedTCP: []int{6379}, legacyPorts: map[int]string{6379: compose.RedisService}, want: []string{compose.PostgreSQLService, compose.BackendService, compose.WebsocketService, compose.WebService, compose.RTSPService}},
		{name: "proven legacy RTSP excludes only RTSP", occupiedTCP: []int{8554}, legacyPorts: map[int]string{8554: compose.RTSPService}, want: []string{compose.PostgreSQLService, compose.BackendService, compose.WebsocketService, compose.WebService, compose.RedisService}},
		{name: "proven MediaMTX excludes RTSP for occupied UDP", occupiedUDP: []int{8189}, legacyPorts: map[int]string{8189: compose.RTSPService}, want: []string{compose.PostgreSQLService, compose.BackendService, compose.WebsocketService, compose.WebService, compose.RedisService}},
		{name: "proven redis and RTSP exclude both", occupiedTCP: []int{6379, 8554}, legacyPorts: map[int]string{6379: compose.RedisService, 8554: compose.RTSPService}, want: []string{compose.PostgreSQLService, compose.BackendService, compose.WebsocketService, compose.WebService}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &compose.FakeComposeRunner{LegacyPorts: tt.legacyPorts}
			deps := buildTestDeps()
			deps.Compose = runner
			deps.MigrationHandoff = &fakeMigrationHandoff{}
			deps.WorkspaceDir = t.TempDir()
			deps.RequiredTCPPorts = map[string]int{"REDIS_PORT": 6379, ports.RTSPPortKey: 8554}
			deps.RequiredUDPPorts = map[string]int{ports.WebRTCICEPortKey: 8189}
			deps.Ports = &ports.FakePortScanner{OccupiedTCPPorts: tt.occupiedTCP, OccupiedUDPPorts: tt.occupiedUDP}

			m := NewModel(deps)
			m.state = StatePortScan
			m.migrationPending = true
			m.migrationLease = &migration.PreInstallMigrationLease{}
			m.applyMigrationPortPolicy()

			scan := m.portscan.scanAll()
			if len(scan.Conflicts) != 0 {
				t.Fatalf("migration scan conflicts = %v, want none", scan.Conflicts)
			}
			portscan, cmd := m.portscan.Update(scan)
			m.portscan = portscan
			completion := drainCmd(cmd)
			confirmed, ok := completion.(PortsConfirmedMsg)
			if !ok {
				t.Fatalf("scan completion message = %T, want PortsConfirmedMsg", completion)
			}
			m, _ = sendMsg(m, confirmed)
			m, _ = sendMsg(m, EnvWrittenMsg{Path: deps.WorkspaceDir + "/.env"})

			m, _ = sendMsg(m, DeployStartedMsg{})
			if result := m.deploy.runDeploy(); result != (DeployCompleteMsg{}) {
				t.Fatalf("deploy result = %#v, want DeployCompleteMsg", result)
			}

			// Pulled before anything was stopped: nothing is asked of the registry now.
			if len(runner.PullCalls) != 0 {
				t.Fatalf("pull calls = %#v, want none", runner.PullCalls)
			}
			// The backend is only created: the restore starts it.
			started := slices.DeleteFunc(slices.Clone(tt.want), func(service string) bool { return service == compose.BackendService })
			if len(runner.UpCalls) != 1 || !slices.Equal(runner.UpCalls[0].Services, started) || !slices.Contains(runner.CallOrder, "create:"+compose.BackendService) {
				t.Fatalf("up services = %#v, want %v", runner.UpCalls, started)
			}

		})
	}
}

func TestMigrationOccupiedLegacyPortWithoutProvenanceConflicts(t *testing.T) {
	for _, tt := range []struct {
		key  string
		port int
	}{{"REDIS_PORT", 6379}, {ports.RTSPPortKey, 8554}} {
		deps := buildTestDeps()
		deps.MigrationHandoff = &fakeMigrationHandoff{}
		deps.RequiredTCPPorts = map[string]int{tt.key: tt.port}
		deps.Ports = &ports.FakePortScanner{OccupiedTCPPorts: []int{tt.port}}
		m := NewModel(deps)
		m.migrationPending = true
		m.migrationLease = &migration.PreInstallMigrationLease{}
		m.applyMigrationPortPolicy()

		result := m.portscan.scanAll()
		if len(result.Conflicts) != 1 || result.Conflicts[0].Key != tt.key || len(result.ExcludedServices) != 0 {
			t.Fatalf("unproven occupied %s scan = %#v, want actionable conflict", tt.key, result)
		}
	}
}

func TestNormalInstallOccupiedLegacyPortStillConflicts(t *testing.T) {
	deps := buildTestDeps()
	deps.RequiredTCPPorts = map[string]int{"REDIS_PORT": 6379}
	deps.Ports = &ports.FakePortScanner{OccupiedTCPPorts: []int{6379}}
	m := NewModel(deps)

	result := m.portscan.scanAll()
	if len(result.Conflicts) != 1 || result.Conflicts[0].Key != "REDIS_PORT" || len(result.ExcludedServices) != 0 {
		t.Fatalf("normal install scan = %#v, want strict Redis conflict without exclusions", result)
	}
}

func TestMigrationUnrelatedOccupiedPortStillConflicts(t *testing.T) {
	deps := buildTestDeps()
	deps.MigrationHandoff = &fakeMigrationHandoff{}
	deps.RequiredTCPPorts = map[string]int{"BACKEND_PORT": 9090, "REDIS_PORT": 6379}
	deps.Ports = &ports.FakePortScanner{OccupiedTCPPorts: []int{9090}}
	m := NewModel(deps)
	m.migrationPending = true
	m.migrationLease = &migration.PreInstallMigrationLease{}
	m.applyMigrationPortPolicy()

	result := m.portscan.scanAll()
	if len(result.Conflicts) != 1 || result.Conflicts[0].Key != "BACKEND_PORT" {
		t.Fatalf("conflicts = %v, want occupied BACKEND_PORT", result.Conflicts)
	}
}
