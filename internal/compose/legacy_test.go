package compose_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/compose"
)

// legacyHost answers "container ls", "inspect" and "config" for one redis and one rtsp container.
type legacyHost struct {
	project, status, network, redisImage string
}

func (h legacyHost) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	redisID, rtspID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var out strings.Builder
	switch {
	case slices.Contains(args, "config"):
		return []byte(`{"name":"alice-guardian","services":{"redis":{},"rtsp":{},"backend":{},"custom":{}}}`), nil, nil
	case slices.Contains(args, "ls"):
		if !slices.Contains(args, "--all") && h.status != "running" {
			return nil, nil, nil
		}
		fmt.Fprintf(&out, "{\"ID\":%q,\"Names\":\"alice_redis\",\"Image\":%q,\"Labels\":\"com.docker.compose.service=redis\"}\n", redisID, h.redisImage)
		fmt.Fprintf(&out, "{\"ID\":%q,\"Names\":\"alice_rtsp\",\"Image\":\"bluenviron/mediamtx:latest-ffmpeg\",\"Labels\":\"com.docker.compose.service=rtsp\"}\n", rtspID)
	case slices.Contains(args, "inspect"):
		for _, row := range []struct{ id, service, image string }{{redisID, "redis", h.redisImage}, {rtspID, "rtsp", "bluenviron/mediamtx:latest-ffmpeg"}} {
			if !slices.Contains(args, row.id) {
				continue
			}
			fmt.Fprintf(&out, "{\"ID\":%q,\"Name\":\"/alice_%s\",\"Config\":{\"Image\":%q,\"Labels\":{\"com.docker.compose.service\":%q,\"com.docker.compose.project\":%q}},\"HostConfig\":{\"NetworkMode\":%q},\"State\":{\"Running\":%t,\"Status\":%q}}\n",
				row.id, row.service, row.image, row.service, h.project, h.network, h.status == "running", h.status)
		}
	}
	return []byte(out.String()), nil, nil
}

func TestCLIComposeLegacyElsewhereAndStopped(t *testing.T) {
	legacy := legacyHost{project: "old", status: "running", network: "host", redisImage: "redis:7-alpine"}
	with := func(change func(*legacyHost)) legacyHost {
		host := legacy
		change(&host)
		return host
	}
	for _, tt := range []struct {
		name                string
		host                legacyHost
		kept, rest, stopped []string
		wantErr             bool
	}{
		{name: "another project runs both", host: legacy, kept: []string{"redis", "rtsp"}, rest: []string{"backend", "custom"}},
		{name: "another project runs only rtsp", host: with(func(h *legacyHost) { h.redisImage = "redis:6" }), kept: []string{"rtsp"}, rest: []string{"backend", "custom", "redis"}},
		{name: "our own containers", host: with(func(h *legacyHost) { h.project = "alice-guardian" })},
		{name: "stopped", host: with(func(h *legacyHost) { h.status = "exited" }), stopped: []string{"redis", "rtsp"}},
		{name: "restarting is not running", host: with(func(h *legacyHost) { h.status = "restarting" }), stopped: []string{"redis", "rtsp"}},
		{name: "not on the host network", host: with(func(h *legacyHost) { h.network = "bridge" }), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runner := compose.NewCLICompose(tt.host, nil)
			kept, rest, err := runner.LegacyElsewhere(context.Background(), []string{"docker-compose.yml"}, ".env")
			if (err != nil) != tt.wantErr || !slices.Equal(kept, tt.kept) || !slices.Equal(rest, tt.rest) {
				t.Errorf("LegacyElsewhere() = %v, %v, %v", kept, rest, err)
			}
			stopped, err := runner.StoppedLegacyServices(context.Background())
			if (err != nil) != tt.wantErr || !slices.Equal(stopped, tt.stopped) {
				t.Errorf("StoppedLegacyServices() = %v, %v", stopped, err)
			}
		})
	}
}
