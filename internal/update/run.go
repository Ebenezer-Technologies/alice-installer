package update

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

type Config struct {
	WorkspaceDir string
	// VerifyTimeout and VerifyPollInterval: zero means the production defaults.
	VerifyTimeout      time.Duration
	VerifyPollInterval time.Duration
}

type Dependencies struct {
	Compose compose.ComposeRunner
	GPU     platform.GPUDetector
}

func Run(ctx context.Context, cfg Config, deps Dependencies, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	if deps.Compose == nil {
		return fmt.Errorf("update: compose runner is required")
	}
	if deps.GPU == nil {
		return fmt.Errorf("update: gpu detector is required")
	}

	resolved, err := workspace.ResolveArtifacts(cfg.WorkspaceDir)
	if err != nil {
		return err
	}
	files, created, err := workspace.PrepareAuth(workspace.ComposeFiles(ctx, deps.GPU, resolved), resolved)
	if err != nil {
		return err
	}
	for _, path := range created {
		fmt.Fprintf(out, "[auth] wrote %s\n", path)
	}

	services := servicesToUpdate(ctx, deps, files, resolved.EnvFile, out)
	if err := runPull(ctx, deps, files, resolved.EnvFile, services, out); err != nil {
		return err
	}
	if err := runDeploy(ctx, deps, files, resolved.EnvFile, services, out); err != nil {
		return err
	}
	if err := runVerify(ctx, cfg, deps, files, resolved.EnvFile, out); err != nil {
		return err
	}
	return nil
}

// servicesToUpdate leaves out the redis and rtsp that a legacy project still runs;
// nil means every service.
func servicesToUpdate(ctx context.Context, deps Dependencies, files []string, envFile string, out io.Writer) []string {
	kept, rest, err := deps.Compose.LegacyElsewhere(ctx, files, envFile)
	if err != nil {
		// A name that is really taken still fails in "up".
		fmt.Fprintf(out, "[update] could not check for redis and rtsp of another project: %v\n", err)
		return nil
	}
	for _, service := range kept {
		fmt.Fprintf(out, "[update] %s is run by another Compose project: alice_%s is left as it is and is NOT updated\n", service, service)
	}
	return rest
}

func runPull(ctx context.Context, deps Dependencies, files []string, envFile string, services []string, out io.Writer) error {
	progress := make(chan compose.PullProgressMsg, 64)
	done := make(chan error, 1)

	go func() {
		done <- deps.Compose.Pull(ctx, files, envFile, services, progress)
		close(progress)
	}()

	for msg := range progress {
		if msg.Raw != "" {
			fmt.Fprintf(out, "[pull] %s\n", msg.Raw)
		}
	}

	if err := <-done; err != nil {
		return fmt.Errorf("pull: %w", err)
	}
	return nil
}

func runDeploy(ctx context.Context, deps Dependencies, files []string, envFile string, services []string, out io.Writer) error {
	progress := make(chan compose.UpProgressMsg, 64)
	done := make(chan error, 1)

	go func() {
		done <- deps.Compose.Up(ctx, files, envFile, services, progress)
		close(progress)
	}()

	for msg := range progress {
		if msg.Raw != "" {
			fmt.Fprintf(out, "[deploy] %s\n", msg.Raw)
		}
	}

	if err := <-done; err != nil {
		return fmt.Errorf("deploy: %w", err)
	}
	return nil
}

func runVerify(ctx context.Context, cfg Config, deps Dependencies, files []string, envFile string, out io.Writer) error {
	fmt.Fprintln(out, "[verify] waiting for services to become healthy…")
	services, err := compose.WaitStable(ctx, deps.Compose, files, envFile, cfg.VerifyPollInterval, cfg.VerifyTimeout,
		func(message string) { fmt.Fprintf(out, "[verify] %s\n", message) })
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	fmt.Fprintf(out, "[verify] all %d services healthy\n", services)
	return nil
}
