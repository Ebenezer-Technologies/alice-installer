package migration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

type ContainerDisposition uint8

const (
	DispositionStop ContainerDisposition = iota
	DispositionRemove
)

const (
	DispositionStoppedCode          = "legacy-container-stopped"
	DispositionRemovedCode          = "legacy-container-removed-volumes-preserved"
	DispositionRestartedCode        = "legacy-container-restart-verified"
	DispositionRecoveryUnprovenCode = "legacy-container-recovery-unproven"
)

type ContainerDispositionResult struct {
	Code     string
	Verified bool
}

type LegacyContainerController interface {
	Apply(context.Context, string, ContainerDisposition) (ContainerDispositionResult, error)
	Recover(context.Context, string) (ContainerDispositionResult, error)
	WaitAccepting(context.Context, string, int) error
	DisableRestart(context.Context, string) (string, error)
}

// DisableRestart keeps the old container down after a reboot and returns the
// policy it had, for whoever goes back.
func (c DockerLegacyContainerController) DisableRestart(ctx context.Context, id string) (string, error) {
	if !fullContainerID.MatchString(id) || c.Executor == nil {
		return "", ErrProcessPrecondition
	}
	var output boundedOutput
	spec := ProcessSpec{Name: "docker", Args: []string{"inspect", "--format", "{{.HostConfig.RestartPolicy.Name}} {{.HostConfig.RestartPolicy.MaximumRetryCount}}", id}, Timeout: 30 * time.Second}
	policy := ""
	if c.Executor.Run(ctx, spec, &output).Outcome == ProcessSucceeded {
		switch fields := strings.Fields(output.buffer.String()); {
		case len(fields) == 1:
			policy = "no"
		case len(fields) == 2 && fields[0] == "on-failure" && fields[1] != "0":
			policy = fields[0] + ":" + fields[1]
		case len(fields) == 2:
			policy = fields[0]
		}
	}
	if c.run(ctx, "update", "--restart=no", id).Outcome != ProcessSucceeded {
		return policy, errors.New("legacy container restart policy was not changed")
	}
	return policy, nil
}

// WaitAccepting returns once PostgreSQL accepts connections over TCP at
// host:port, or when ctx ends.
func (c DockerLegacyContainerController) WaitAccepting(ctx context.Context, host string, port int) error {
	if c.Executor == nil || host == "" || port < 1 || port > 65535 {
		return ErrProcessPrecondition
	}
	interval := c.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	spec := ProcessSpec{Name: "docker", Args: []string{"run", "--rm", "--pull=never", "--network", "host", string(PostgreSQLClientImage),
		"pg_isready", "--host=" + host, fmt.Sprintf("--port=%d", port), "--timeout=3"}, Timeout: 30 * time.Second}
	for {
		if c.Executor.Run(ctx, spec, io.Discard).Outcome == ProcessSucceeded {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

type DockerLegacyContainerController struct {
	Executor     BinaryExecutor
	PollInterval time.Duration
}

func (c DockerLegacyContainerController) Apply(ctx context.Context, id string, disposition ContainerDisposition) (ContainerDispositionResult, error) {
	if !fullContainerID.MatchString(id) || c.Executor == nil || disposition > DispositionRemove {
		return ContainerDispositionResult{}, ErrProcessPrecondition
	}
	if result := c.run(ctx, "stop", id); result.Outcome != ProcessSucceeded {
		if result.StderrCode == SudoDockerPermissionCode {
			return ContainerDispositionResult{Code: result.StderrCode}, ErrSudoDockerPermission
		}
		return ContainerDispositionResult{Code: result.StderrCode}, errors.New("legacy container disposition failed")
	}
	if disposition == DispositionRemove {
		if result := c.run(ctx, "rm", id); result.Outcome != ProcessSucceeded {
			if result.StderrCode == SudoDockerPermissionCode {
				return ContainerDispositionResult{Code: DispositionStoppedCode, Verified: true}, ErrSudoDockerPermission
			}
			return ContainerDispositionResult{Code: DispositionStoppedCode, Verified: true}, errors.New("legacy container disposition failed")
		}
		return ContainerDispositionResult{Code: DispositionRemovedCode, Verified: true}, nil
	}
	return ContainerDispositionResult{Code: DispositionStoppedCode, Verified: true}, nil
}

func (c DockerLegacyContainerController) Recover(ctx context.Context, id string) (ContainerDispositionResult, error) {
	if !fullContainerID.MatchString(id) || c.Executor == nil {
		return ContainerDispositionResult{Code: DispositionRecoveryUnprovenCode}, ErrProcessPrecondition
	}
	if result := c.run(ctx, "start", id); result.Outcome != ProcessSucceeded {
		return ContainerDispositionResult{Code: DispositionRecoveryUnprovenCode}, errors.New("legacy container recovery failed")
	}
	var running bytes.Buffer
	result := c.Executor.Run(ctx, ProcessSpec{Name: "docker", Args: []string{"inspect", "--format", "{{.State.Running}}", id}, Timeout: 30 * time.Second}, &running)
	if result.Outcome != ProcessSucceeded || strings.TrimSpace(running.String()) != "true" {
		return ContainerDispositionResult{Code: DispositionRecoveryUnprovenCode}, errors.New("legacy container recovery failed")
	}
	return ContainerDispositionResult{Code: DispositionRestartedCode, Verified: true}, nil
}

func (c DockerLegacyContainerController) run(ctx context.Context, args ...string) ProcessResult {
	return c.Executor.Run(ctx, ProcessSpec{Name: "docker", Args: append([]string(nil), args...), Timeout: 30 * time.Second}, io.Discard)
}
