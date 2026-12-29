package migration

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// An empty cluster plus the WAL written while restoring.
const newClusterBytes = 1 << 30

// BackupSpaceChecker refuses a migration whose copies of the database do not fit.
type BackupSpaceChecker interface {
	Check(context.Context, ResolvedConfig, CredentialFile, string) error
}

// DatabaseSpaceCheck measures the source database and the free space it needs.
// Docker reports the free space, from where the volumes really are.
type DatabaseSpaceCheck struct{ Executor BinaryExecutor }

// Check returns an error whose text is meant for the operator.
func (c DatabaseSpaceCheck) Check(ctx context.Context, config ResolvedConfig, credential CredentialFile, backups string) error {
	unmeasured := errors.New("The size of the source database or the free disk space could not be measured.")
	if c.Executor == nil || !validConfig(config) || !safeCredential(credential) || !safeDumpPath(backups) {
		return unmeasured
	}
	run := func(args ...string) string {
		var output inspectorBoundedOutput
		if c.Executor.Run(ctx, ProcessSpec{Name: "docker", Args: args, Timeout: 5 * time.Minute}, &output).Outcome != ProcessSucceeded {
			return ""
		}
		return strings.TrimSpace(output.String())
	}
	image := string(PostgreSQLClientImage)
	size, err := strconv.ParseUint(run("run", "--rm", "--pull=never", "--network", "host",
		"--mount", "type=bind,src="+credential.hostPath+",dst="+ContainerPGPassPath+",readonly", "--env", "PGPASSFILE="+ContainerPGPassPath, image,
		"psql", "--no-password", "--tuples-only", "--no-align", "--host="+config.Host, fmt.Sprintf("--port=%d", config.Port),
		"--username="+config.Username, "--dbname="+config.Database, "--command=SELECT pg_database_size(current_database())"), 10, 64)
	if err != nil {
		return unmeasured
	}
	dockerRoot := run("info", "--format", "{{.DockerRootDir}}")
	lines := strings.Split(run("run", "--rm", "--pull=never", "--network", "none",
		"--mount", "type=bind,src="+backups+",dst=/backups,readonly", "--mount", "type=volume,dst=/probe", image,
		"df", "-Pk", "/backups", "/probe"), "\n")
	if dockerRoot == "" || len(lines) != 3 {
		return unmeasured
	}
	backupDisk, backupFree, ok := parseDiskFree(lines[1])
	dataDisk, dataFree, dataOK := parseDiskFree(lines[2])
	if !ok || !dataOK {
		return unmeasured
	}
	twoBackups, newData := 2*size, size+newClusterBytes
	var short []string
	switch {
	case backupDisk == dataDisk:
		if free := min(backupFree, dataFree); free < twoBackups+newData {
			short = append(short, fmt.Sprintf("%s and the Docker volumes (%s) share a file system, which needs %s free (two backups %s + new database %s) and has %s.",
				backups, dockerRoot, gibibytes(twoBackups+newData), gibibytes(twoBackups), gibibytes(newData), gibibytes(free)))
		}
	default:
		if backupFree < twoBackups {
			short = append(short, fmt.Sprintf("%s needs %s free for two backups and has %s.", backups, gibibytes(twoBackups), gibibytes(backupFree)))
		}
		if dataFree < newData {
			short = append(short, fmt.Sprintf("%s needs %s free for the new database (Docker volumes) and has %s.", dockerRoot, gibibytes(newData), gibibytes(dataFree)))
		}
	}
	if short == nil {
		return nil
	}
	return fmt.Errorf("Not enough free disk space. The source database takes %s.\n%s", gibibytes(size), strings.Join(short, "\n"))
}

// parseDiskFree reads one "df -Pk" line: the file system and its free bytes.
func parseDiskFree(line string) (string, uint64, bool) {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return "", 0, false
	}
	n := len(fields)
	free, err := strconv.ParseUint(fields[n-3], 10, 64)
	// Device and total size together: equal on both lines means one file system.
	return strings.Join(fields[:n-4], " "), free << 10, err == nil
}

func gibibytes(bytes uint64) string { return fmt.Sprintf("%.1f GiB", float64(bytes)/(1<<30)) }
