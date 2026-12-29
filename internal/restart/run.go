package restart

import (
	"context"
	"fmt"
	"io"

	"github.com/jcaltamar/alice-installer/internal/compose"
	"github.com/jcaltamar/alice-installer/internal/platform"
	"github.com/jcaltamar/alice-installer/internal/workspace"
)

type Config struct {
	WorkspaceDir string
}

type Dependencies struct {
	Compose compose.ComposeRunner
	GPU     platform.GPUDetector
}

func Run(ctx context.Context, cfg Config, deps Dependencies, out io.Writer) error {
	if deps.Compose == nil {
		return fmt.Errorf("restart: compose runner is required")
	}
	if deps.GPU == nil {
		return fmt.Errorf("restart: gpu detector is required")
	}

	resolved, err := workspace.ResolveArtifacts(cfg.WorkspaceDir)
	if err != nil {
		return fmt.Errorf("restart: %w", err)
	}

	files, created, err := workspace.PrepareAuth(workspace.ComposeFiles(ctx, deps.GPU, resolved), resolved)
	if err != nil {
		return fmt.Errorf("restart: %w", err)
	}
	if len(created) > 0 && out != nil {
		for _, path := range created {
			fmt.Fprintf(out, "[auth] wrote %s\n", path)
		}
		fmt.Fprintln(out, "[auth] a restart does not give running containers these values: run `alice-installer update`")
	}
	if err := deps.Compose.Restart(ctx, files, resolved.EnvFile); err != nil {
		return fmt.Errorf("restart: %w", err)
	}
	return nil
}
