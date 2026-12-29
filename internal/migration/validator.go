package migration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	ContainerDumpPath = "/run/alice-installer/dump"
	// No pg_dump custom archive is this small: header plus session entries exceed it.
	minimumArchiveBytes = 256
)

var (
	ErrArchiveValidation = errors.New("backup archive validation failed")
	ErrClientImage       = errors.New("PostgreSQL client image unavailable")
)

// ArchiveValidator validates a staged custom archive without permitting a database connection.
type ArchiveValidator interface {
	Validate(context.Context, string) error
}

// PostgreSQLArchiveValidator lists an archive with the same client image that
// dumps the target and restores, so it reads the PostgreSQL 11 and 16 formats.
// It mounts only the staged dump read-only in an ephemeral helper container.
type PostgreSQLArchiveValidator struct {
	Executor BinaryExecutor
	Timeout  time.Duration
}

// Prepare gets the client image, pulling it if needed, and proves that it runs.
func (v PostgreSQLArchiveValidator) Prepare(ctx context.Context) error {
	if v.Executor == nil {
		return ErrClientImage
	}
	run := func(stdout io.Writer, args ...string) bool {
		return v.Executor.Run(ctx, ProcessSpec{Name: "docker", Args: args, Timeout: v.Timeout}, stdout).Outcome == ProcessSucceeded
	}
	image := string(PostgreSQLClientImage)
	if !run(io.Discard, "image", "inspect", "--format", "{{.Id}}", image) && !run(io.Discard, "pull", "--quiet", image) {
		return ErrClientImage
	}
	var version boundedOutput
	if !run(&version, "run", "--rm", "--pull=never", "--network", "none", image, "pg_restore", "--version") || !strings.HasPrefix(version.buffer.String(), "pg_restore (PostgreSQL) 16.") {
		return ErrClientImage
	}
	return nil
}

func (v PostgreSQLArchiveValidator) Validate(ctx context.Context, stagedPath string) error {
	uid, gid, ok := stagedDumpOwner(stagedPath)
	if ctx.Err() != nil || v.Executor == nil || !ok || !safeOwnedStagedDump(stagedPath, uid, gid) {
		return ErrArchiveValidation
	}
	name, err := randomToken()
	if err != nil {
		return ErrArchiveValidation
	}
	timeout := v.Timeout
	if timeout <= 0 {
		timeout = defaultProcessTimeout
	}
	run := HelperRun{
		Name: "alice-pg11-validate-" + name,
		Spec: ProcessSpec{Name: "docker", Args: []string{
			"run", "--rm", "--pull=never", "--name", "alice-pg11-validate-" + name,
			"--mount", "type=bind,src=" + stagedPath + ",dst=" + ContainerDumpPath + ",readonly",
			"--user", fmt.Sprintf("%d:%d", uid, gid),
			string(PostgreSQLClientImage), "pg_restore", "--list", ContainerDumpPath,
		}, Timeout: timeout},
	}
	var listing boundedListing
	result := v.Executor.Run(ctx, run.Spec, &listing)
	cleanupCtx, cancel := context.WithTimeout(context.Background(), run.CleanupSpec().Timeout)
	defer cancel()
	if CleanupHelper(cleanupCtx, v.Executor, run) != nil || result.Outcome != ProcessSucceeded || !listing.valid() || ctx.Err() != nil {
		return ErrArchiveValidation
	}
	return nil
}

func stagedDumpOwner(path string) (int, int, bool) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return 0, 0, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 || info.Size() < minimumArchiveBytes {
		return 0, 0, false
	}
	return numericOwner(info)
}

func safeOwnedStagedDump(path string, uid, gid int) bool {
	if uid < 0 || gid < 0 || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm() == 0o600 && info.Size() > 0 && ownedBy(info, uid, gid)
}

func safeStagedDump(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Size() > 0
}

type boundedListing struct{ bytes.Buffer }

func (b *boundedListing) Write(p []byte) (int, error) {
	const limit = 64 << 10
	if b.Len()+len(p) > limit {
		return 0, io.ErrShortWrite
	}
	return b.Buffer.Write(p)
}

func (b *boundedListing) valid() bool {
	lines := strings.Split(b.String(), "\n")
	header, entry := false, false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "; Archive") {
			header = true
		}
		if len(line) > 2 && line[0] >= '0' && line[0] <= '9' && strings.Contains(line, ";") {
			entry = true
		}
	}
	return header && entry
}
