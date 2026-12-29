package compose_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
)

type stderrStreamingRunner struct {
	lines []string
	err   error
}

func (r stderrStreamingRunner) Stream(
	_ context.Context,
	_, onStderr func(string),
	_ string,
	_ ...string,
) error {
	for _, line := range r.lines {
		onStderr(line)
	}
	return r.err
}

// ---------------------------------------------------------------------------
// composeArgs helper
// ---------------------------------------------------------------------------

func TestComposeArgs_OneFile(t *testing.T) {
	got := compose.ComposeArgs([]string{"docker-compose.yml"})
	want := []string{"-f", "docker-compose.yml"}
	if len(got) != len(want) {
		t.Fatalf("ComposeArgs() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ComposeArgs()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestComposeArgs_TwoFiles(t *testing.T) {
	got := compose.ComposeArgs([]string{"docker-compose.yml", "docker-compose.gpu.yml"})
	want := []string{"-f", "docker-compose.yml", "-f", "docker-compose.gpu.yml"}
	if len(got) != len(want) {
		t.Fatalf("ComposeArgs() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ComposeArgs()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestComposeArgs_Empty(t *testing.T) {
	got := compose.ComposeArgs(nil)
	if len(got) != 0 {
		t.Errorf("ComposeArgs(nil) = %v, want empty", got)
	}
}

// ---------------------------------------------------------------------------
// CLICompose — Version
// ---------------------------------------------------------------------------

func TestCLICompose_Version_V2Plugin(t *testing.T) {
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Stdout: []byte("2.24.0\n")},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	ver, err := c.Version(context.Background())
	if err != nil {
		t.Fatalf("Version() error = %v, want nil", err)
	}
	if !ver.V2Plugin {
		t.Error("V2Plugin = false, want true")
	}
	if ver.Raw != "2.24.0" {
		t.Errorf("Raw = %q, want %q", ver.Raw, "2.24.0")
	}
}

func TestCLICompose_Version_ErrorOnCommandFail(t *testing.T) {
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Err: errors.New("docker: not found")},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	_, err := c.Version(context.Background())
	if err == nil {
		t.Fatal("Version() expected error, got nil")
	}
}

func TestCLICompose_Version_EmptyOutputError(t *testing.T) {
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Stdout: []byte("")},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	_, err := c.Version(context.Background())
	if err == nil {
		t.Fatal("Version() expected error for empty output, got nil")
	}
}

// ---------------------------------------------------------------------------
// CLICompose — Pull (streaming)
// ---------------------------------------------------------------------------

func TestCLICompose_Pull_StreamsProgress(t *testing.T) {
	lines := []string{
		"[+] Pulling 2 objects (2/2)",
		" ✔ backend Pulled",
		" ✔ websocket Pulled",
	}
	streamer := &platform.FakeStreamingCommandRunner{Lines: lines}
	c := compose.NewCLICompose(nil, streamer)

	ch := make(chan compose.PullProgressMsg, 10)
	err := c.Pull(context.Background(), []string{"docker-compose.yml"}, ".env", nil, ch)
	if err != nil {
		t.Fatalf("Pull() error = %v, want nil", err)
	}

	close(ch)
	var msgs []compose.PullProgressMsg
	for m := range ch {
		msgs = append(msgs, m)
	}
	if len(msgs) != 3 {
		t.Errorf("Pull() sent %d messages, want 3", len(msgs))
	}
}

func TestCLICompose_Pull_ErrorPropagated(t *testing.T) {
	wantErr := errors.New("network error")
	streamer := &platform.FakeStreamingCommandRunner{Err: wantErr}
	c := compose.NewCLICompose(nil, streamer)

	ch := make(chan compose.PullProgressMsg, 10)
	err := c.Pull(context.Background(), []string{"docker-compose.yml"}, ".env", nil, ch)
	if !errors.Is(err, wantErr) {
		t.Errorf("Pull() error = %v, want %v", err, wantErr)
	}
}

// ---------------------------------------------------------------------------
// CLICompose — Up (streaming)
// ---------------------------------------------------------------------------

func TestCLICompose_Up_StreamsProgress(t *testing.T) {
	lines := []string{
		"[+] Running 2/2",
		" ✔ Container backend  Started",
		" ✔ Container websocket  Started",
	}
	streamer := &platform.FakeStreamingCommandRunner{Lines: lines}
	c := compose.NewCLICompose(nil, streamer)

	ch := make(chan compose.UpProgressMsg, 10)
	err := c.Up(context.Background(), []string{"docker-compose.yml"}, ".env", nil, ch)
	if err != nil {
		t.Fatalf("Up() error = %v, want nil", err)
	}

	close(ch)
	var msgs []compose.UpProgressMsg
	for m := range ch {
		msgs = append(msgs, m)
	}
	if len(msgs) != 3 {
		t.Errorf("Up() sent %d messages, want 3", len(msgs))
	}
}

func TestCLICompose_Up_ErrorPropagated(t *testing.T) {
	wantErr := errors.New("up failed")
	streamer := &platform.FakeStreamingCommandRunner{Err: wantErr}
	c := compose.NewCLICompose(nil, streamer)

	ch := make(chan compose.UpProgressMsg, 10)
	err := c.Up(context.Background(), []string{"docker-compose.yml"}, ".env", nil, ch)
	if !errors.Is(err, wantErr) {
		t.Errorf("Up() error = %v, want %v", err, wantErr)
	}
}

func TestCLICompose_Up_CapturesBoundedStderrTail(t *testing.T) {
	wantErr := errors.New("up failed")
	lines := make([]string, 25)
	for i := range lines {
		lines[i] = fmt.Sprintf("stderr-line-%02d", i+1)
	}
	c := compose.NewCLICompose(nil, stderrStreamingRunner{lines: lines, err: wantErr})

	err := c.Up(context.Background(), []string{"docker-compose.yml"}, ".env", nil, make(chan compose.UpProgressMsg, 1))
	if !errors.Is(err, wantErr) {
		t.Fatalf("Up() error = %v, want wrapped %v", err, wantErr)
	}
	if strings.Contains(err.Error(), "stderr-line-05") || !strings.Contains(err.Error(), "stderr-line-06") || !strings.Contains(err.Error(), "stderr-line-25") {
		t.Fatalf("Up() stderr tail = %q, want only final 20 lines", err)
	}
}

func TestCLICompose_Restart_Success(t *testing.T) {
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Stdout: []byte("")},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	err := c.Restart(context.Background(), []string{"docker-compose.yml"}, ".env")
	if err != nil {
		t.Errorf("Restart() error = %v, want nil", err)
	}
}

func TestCLICompose_Restart_ErrorPropagated(t *testing.T) {
	wantErr := errors.New("restart failed")
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Err: wantErr},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	err := c.Restart(context.Background(), []string{"docker-compose.yml"}, ".env")
	if !errors.Is(err, wantErr) {
		t.Errorf("Restart() error = %v, want %v", err, wantErr)
	}
}

// ---------------------------------------------------------------------------
// CLICompose — Down
// ---------------------------------------------------------------------------

func TestCLICompose_Down_Success(t *testing.T) {
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Stdout: []byte("")},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	err := c.Down(context.Background(), []string{"docker-compose.yml"}, ".env")
	if err != nil {
		t.Errorf("Down() error = %v, want nil", err)
	}
}

func TestCLICompose_Down_ErrorPropagated(t *testing.T) {
	wantErr := errors.New("down failed")
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Err: wantErr},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	err := c.Down(context.Background(), []string{"docker-compose.yml"}, ".env")
	if !errors.Is(err, wantErr) {
		t.Errorf("Down() error = %v, want %v", err, wantErr)
	}
}

// ---------------------------------------------------------------------------
// CLICompose — HealthStatus
// ---------------------------------------------------------------------------

func TestCLICompose_HealthStatus_ParsesJSONLines(t *testing.T) {
	// docker compose ps --format json returns one JSON object per line
	psOutput := `{"Service":"backend","Name":"alice_backend","Health":"healthy"}
{"Service":"websocket","Health":"starting"}
`
	runner := &psAndInspect{ps: psOutput, services: "backend\nwebsocket\n"}
	c := compose.NewCLICompose(runner, nil)

	statuses, err := c.HealthStatus(context.Background(), []string{"docker-compose.yml"}, ".env")
	if err != nil {
		t.Fatalf("HealthStatus() error = %v, want nil", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("HealthStatus() returned %d entries, want 2", len(statuses))
	}
	if statuses[0].Service != "backend" {
		t.Errorf("statuses[0].Service = %q, want backend", statuses[0].Service)
	}
	if statuses[0].Container != "alice_backend" {
		t.Errorf("statuses[0].Container = %q, want alice_backend", statuses[0].Container)
	}
	if statuses[0].Status != "healthy" {
		t.Errorf("statuses[0].Status = %q, want healthy", statuses[0].Status)
	}
	if statuses[1].Status != "starting" {
		t.Errorf("statuses[1].Status = %q, want starting", statuses[1].Status)
	}
}

func TestCLICompose_HealthStatus_ParsesStateField(t *testing.T) {
	tests := []struct {
		name      string
		psOutput  string
		wantState string
	}{
		{
			name:      "State present in JSON → parsed correctly",
			psOutput:  `{"Service":"backend","State":"running","Health":"healthy"}` + "\n",
			wantState: "running",
		},
		{
			name:      "State absent in JSON → defaults to empty string",
			psOutput:  `{"Service":"backend","Health":"healthy"}` + "\n",
			wantState: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &psAndInspect{ps: tt.psOutput, services: "backend\n"}
			c := compose.NewCLICompose(runner, nil)
			statuses, err := c.HealthStatus(context.Background(), []string{"docker-compose.yml"}, ".env")
			if err != nil {
				t.Fatalf("HealthStatus() error = %v, want nil", err)
			}
			if len(statuses) != 1 {
				t.Fatalf("HealthStatus() returned %d entries, want 1", len(statuses))
			}
			if statuses[0].State != tt.wantState {
				t.Errorf("statuses[0].State = %q, want %q", statuses[0].State, tt.wantState)
			}
		})
	}
}

func TestCLICompose_HealthStatusRejectsMixedMalformedJSONEvidence(t *testing.T) {
	valid := `{"Service":"postgresql-master","Name":"alice_postgresql-master","State":"running"}`
	for _, invalid := range []string{"not-json", `{"Service":1}`, valid + " trailing"} {
		t.Run(invalid, func(t *testing.T) {
			runner := &platform.FakeCommandRunner{Outputs: map[string]platform.FakeCmdOutput{
				"docker": {Stdout: []byte(valid + "\n" + invalid + "\n")},
			}}
			statuses, err := compose.NewCLICompose(runner, nil).HealthStatus(context.Background(), []string{"docker-compose.yml"}, ".env")
			if err == nil || statuses != nil {
				t.Fatalf("mixed malformed evidence = %v, %v; want rejection without partial records", statuses, err)
			}
		})
	}
}

func TestCLICompose_HealthStatus_ErrorPropagated(t *testing.T) {
	wantErr := errors.New("ps failed")
	runner := &platform.FakeCommandRunner{
		Outputs: map[string]platform.FakeCmdOutput{
			"docker": {Err: wantErr},
		},
	}
	c := compose.NewCLICompose(runner, nil)

	_, err := c.HealthStatus(context.Background(), []string{"docker-compose.yml"}, ".env")
	if !errors.Is(err, wantErr) {
		t.Errorf("HealthStatus() error = %v, want %v", err, wantErr)
	}
}

// ---------------------------------------------------------------------------
// FakeComposeRunner
// ---------------------------------------------------------------------------

func TestCLICompose_ServiceControlUsesBackendOnlyDirectArgv(t *testing.T) {
	tests := []struct {
		name string
		call func(*compose.CLICompose) error
		want []string
	}{
		{"stop", func(c *compose.CLICompose) error {
			return c.StopService(context.Background(), []string{"base.yml", "site.yml"}, ".env", compose.BackendService)
		}, []string{"compose", "-f", "base.yml", "-f", "site.yml", "--env-file", ".env", "stop", "backend"}},
		{"start", func(c *compose.CLICompose) error {
			return c.StartService(context.Background(), []string{"base.yml", "site.yml"}, ".env", compose.BackendService)
		}, []string{"compose", "-f", "base.yml", "-f", "site.yml", "--env-file", ".env", "start", "backend"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &platform.FakeCommandRunner{}
			if err := tt.call(compose.NewCLICompose(runner, nil)); err != nil {
				t.Fatalf("service control error = %v", err)
			}
			if runner.LastName != "docker" || !equalArgs(runner.LastArgs, tt.want) {
				t.Fatalf("command = %q %v, want docker %v", runner.LastName, runner.LastArgs, tt.want)
			}
		})
	}
}

type recordingRunner struct {
	ids   string
	calls []string
}

func (r *recordingRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	r.calls = append(r.calls, strings.Join(args, " "))
	if slices.Contains(args, "ps") {
		return []byte(r.ids), nil, nil
	}
	return nil, nil, nil
}

func TestCLICompose_StopNewStackKeepsThePortHoldersOffAndRemovesNothing(t *testing.T) {
	for _, tt := range []struct {
		ids    string
		update []string
	}{{"aaa\nbbb\n", []string{"update --restart=no aaa bbb"}}, {"", nil}} {
		runner := &recordingRunner{ids: tt.ids}
		if err := compose.NewCLICompose(runner, nil).StopNewStack(context.Background(), []string{"base.yml"}, ".env"); err != nil {
			t.Fatal(err)
		}
		want := append([]string{
			"compose -f base.yml --env-file .env stop backend websocket web postgresql-master",
			"compose -f base.yml --env-file .env ps --all --quiet backend websocket web postgresql-master",
		}, tt.update...)
		if !slices.Equal(runner.calls, want) {
			t.Fatalf("calls = %q, want %q", runner.calls, want)
		}
	}
}

func TestCLICompose_NextAttemptRemovesStoppedContainersAndCreatesWithoutStarting(t *testing.T) {
	runner := &recordingRunner{}
	c := compose.NewCLICompose(runner, nil)
	if err := c.RemoveStoppedNewStack(context.Background(), []string{"base.yml"}, ".env"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateService(context.Background(), []string{"base.yml"}, ".env", compose.BackendService); err != nil {
		t.Fatal(err)
	}
	want := []string{"compose -f base.yml --env-file .env rm --force backend websocket web postgresql-master", "compose -f base.yml --env-file .env up --no-start --no-deps backend"}
	if !slices.Equal(runner.calls, want) {
		t.Fatalf("calls = %q, want %q", runner.calls, want)
	}
}

type imageRunner struct {
	absent string
	calls  []string
}

func (r *imageRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	r.calls = append(r.calls, strings.Join(args, " "))
	if args[0] == "compose" {
		return []byte(`{"services":{"backend":{"image":"reg/backend:1"},"web":{"image":"reg/web:1"},"redis":{"image":"redis:7-alpine"}}}`), nil, nil
	}
	if args[len(args)-1] == r.absent {
		return nil, nil, errors.New("no such image")
	}
	return []byte("sha256:1\n"), nil, nil
}

func TestCLICompose_MissingImagesInspectsOnlyTheSelectedServices(t *testing.T) {
	runner := &imageRunner{absent: "reg/web:1"}
	missing, err := compose.NewCLICompose(runner, nil).MissingImages(context.Background(), []string{"base.yml"}, ".env", []string{"backend", "web"})
	if err != nil || len(missing) != 1 || missing[0] != "reg/web:1" {
		t.Fatalf("MissingImages() = %v, %v", missing, err)
	}
	if strings.Contains(strings.Join(runner.calls, "\n"), "redis:7-alpine") {
		t.Fatalf("inspected a service left out: %v", runner.calls)
	}
}

func TestCLICompose_ServiceControlRejectsUnsafeServicesWithoutExecution(t *testing.T) {
	for _, service := range []string{"", " ", "backend postgresql-master", "postgresql-master", "alice_backend", "down", "restart"} {
		t.Run(service, func(t *testing.T) {
			runner := &platform.FakeCommandRunner{}
			err := compose.NewCLICompose(runner, nil).StopService(context.Background(), []string{"compose.yml"}, ".env", service)
			if err == nil {
				t.Fatal("StopService() error = nil, want bounded rejection")
			}
			if runner.LastName != "" || len(runner.LastArgs) != 0 {
				t.Fatalf("unsafe service executed %q %v", runner.LastName, runner.LastArgs)
			}
		})
	}
}

func TestFakeComposeRunner_ImplementsInterface(t *testing.T) {
	var _ compose.ComposeRunner = &compose.FakeComposeRunner{}
	t.Log("FakeComposeRunner implements ComposeRunner")
}

type sequenceCommandRunner struct {
	outputs [][]byte
	args    [][]string
}

func (r *sequenceCommandRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	r.args = append(r.args, append([]string(nil), args...))
	output := r.outputs[len(r.args)-1]
	return output, nil, nil
}

func TestCLIComposeLegacyServicePortsRequiresExactHostNetworkEvidence(t *testing.T) {
	redisID, rtspID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	list := fmt.Sprintf("{\"ID\":%q,\"Names\":\"alice_redis\",\"Image\":\"redis:7-alpine\",\"Labels\":\"com.docker.compose.service=redis\"}\n{\"ID\":%q,\"Names\":\"alice_rtsp\",\"Image\":\"bluenviron/mediamtx:latest-ffmpeg\",\"Labels\":\"com.docker.compose.service=rtsp\"}\n", redisID, rtspID)
	inspect := fmt.Sprintf("{\"ID\":%q,\"Name\":\"/alice_redis\",\"Config\":{\"Image\":\"redis:7-alpine\",\"Labels\":{\"com.docker.compose.service\":\"redis\"}},\"HostConfig\":{\"NetworkMode\":\"host\"},\"State\":{\"Running\":true}}\n{\"ID\":%q,\"Name\":\"/alice_rtsp\",\"Config\":{\"Image\":\"bluenviron/mediamtx:latest-ffmpeg\",\"Labels\":{\"com.docker.compose.service\":\"rtsp\"}},\"HostConfig\":{\"NetworkMode\":\"host\"},\"State\":{\"Running\":true}}\n", redisID, rtspID)
	runner := &sequenceCommandRunner{outputs: [][]byte{[]byte(list), []byte(inspect)}}

	owners, err := compose.NewCLICompose(runner, nil).LegacyServicePorts(context.Background())
	if err != nil {
		t.Fatalf("LegacyServicePorts() error = %v", err)
	}
	if len(owners) != 7 || owners[6379] != compose.RedisService || owners[8554] != compose.RTSPService || owners[8189] != compose.RTSPService {
		t.Fatalf("legacy owners = %#v, want fixed host-network service ports", owners)
	}
	runner = &sequenceCommandRunner{outputs: [][]byte{[]byte(list), []byte(strings.Replace(inspect, `"Running":true`, `"Running":false`, 1))}}
	if owners, err = compose.NewCLICompose(runner, nil).LegacyServicePorts(context.Background()); err == nil || owners != nil {
		t.Fatalf("stopped inspect evidence = %#v, %v; want rejection", owners, err)
	}
}

func equalArgs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestFakeComposeRunner_PullSendsProgressAndReturnsErr(t *testing.T) {
	msgs := []compose.PullProgressMsg{
		{Service: "backend", Status: "Pulling"},
		{Service: "backend", Status: "Pulled"},
	}
	wantErr := errors.New("pull error")
	fake := &compose.FakeComposeRunner{
		PullProgressMsgs: msgs,
		PullErr:          wantErr,
	}

	ch := make(chan compose.PullProgressMsg, 10)
	err := fake.Pull(context.Background(), nil, "", nil, ch)
	if !errors.Is(err, wantErr) {
		t.Errorf("Pull() error = %v, want %v", err, wantErr)
	}
	close(ch)
	var got []compose.PullProgressMsg
	for m := range ch {
		got = append(got, m)
	}
	if len(got) != 2 {
		t.Errorf("Pull() sent %d messages, want 2", len(got))
	}
}

func TestCLIComposePullPublishesStderrProgressAndPreservesFailure(t *testing.T) {
	runErr := errors.New("exit status 1")
	streamer := stderrStreamingRunner{
		lines: []string{
			"7a2c55901189 Downloading 25MB / 100MB",
			"pull access denied for registry.example/alice/backend",
		},
		err: runErr,
	}
	runner := compose.NewCLICompose(nil, streamer)
	progress := make(chan compose.PullProgressMsg, 2)

	err := runner.Pull(context.Background(), []string{"compose.yml"}, ".env", nil, progress)
	if !errors.Is(err, runErr) {
		t.Fatalf("Pull() error = %v, want wrapped %v", err, runErr)
	}
	if !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("Pull() error = %q, want actionable stderr", err)
	}

	select {
	case got := <-progress:
		if got.Service != "layer 7a2c55901189" || got.Status != "Downloading" || got.Percent != 25 || !got.HasPercent {
			t.Fatalf("Pull() progress = %s, want parsed stderr progress", fmt.Sprintf("%+v", got))
		}
	default:
		t.Fatal("Pull() published no stderr progress")
	}
}

func TestFakeComposeRunner_UpSendsProgressAndReturnsErr(t *testing.T) {
	msgs := []compose.UpProgressMsg{
		{Service: "backend", Status: "Started"},
	}
	fake := &compose.FakeComposeRunner{
		UpProgressMsgs: msgs,
		UpErr:          nil,
	}

	ch := make(chan compose.UpProgressMsg, 10)
	err := fake.Up(context.Background(), nil, "", nil, ch)
	if err != nil {
		t.Fatalf("Up() unexpected error: %v", err)
	}
	close(ch)
	var got []compose.UpProgressMsg
	for m := range ch {
		got = append(got, m)
	}
	if len(got) != 1 {
		t.Errorf("Up() sent %d messages, want 1", len(got))
	}
}

func TestFakeComposeRunner_HealthStatusReturnsConfigured(t *testing.T) {
	want := []compose.ServiceHealth{
		{Service: "backend", Status: "healthy"},
		{Service: "websocket", Status: "unhealthy"},
	}
	fake := &compose.FakeComposeRunner{Healths: want}

	got, err := fake.HealthStatus(context.Background(), nil, "")
	if err != nil {
		t.Fatalf("HealthStatus() unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("HealthStatus() returned %d entries, want 2", len(got))
	}
	if got[0].Status != "healthy" {
		t.Errorf("got[0].Status = %q, want healthy", got[0].Status)
	}
	if got[1].Status != "unhealthy" {
		t.Errorf("got[1].Status = %q, want unhealthy", got[1].Status)
	}
}

func TestFakeComposeRunner_RestartRecordsCallAndReturnsErr(t *testing.T) {
	wantErr := errors.New("restart error")
	fake := &compose.FakeComposeRunner{RestartErr: wantErr}

	err := fake.Restart(context.Background(), []string{"docker-compose.yml"}, ".env")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Restart() error = %v, want %v", err, wantErr)
	}
	if len(fake.RestartCalls) != 1 {
		t.Fatalf("RestartCalls len = %d, want 1", len(fake.RestartCalls))
	}
	if fake.RestartCalls[0].EnvFile != ".env" {
		t.Fatalf("RestartCalls[0].EnvFile = %q, want .env", fake.RestartCalls[0].EnvFile)
	}
	if len(fake.CallOrder) == 0 || fake.CallOrder[0] != "restart" {
		t.Fatalf("CallOrder = %v, want [restart]", fake.CallOrder)
	}
}
