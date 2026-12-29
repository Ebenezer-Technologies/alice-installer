package migration

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// FinalBackup copies the legacy database once its writers are stopped.
type FinalBackup interface {
	Take(context.Context, BackupRef) (BackupRef, error)
}

const (
	FinalBackupFailedCode = "final-backup-failed"
	OtherClientsCode      = "legacy-database-has-other-clients"
)

// Any other session on the database could write after the copy.
const otherClientsQuery = "SELECT usename || ' (' || coalesce(nullif(application_name, ''), 'unnamed') || ')' FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND usename IS NOT NULL ORDER BY 1 LIMIT 10"

// FinalBackupError says why there is no final copy; Detail is safe to show.
type FinalBackupError struct{ Code, Detail string }

func (e FinalBackupError) Error() string { return e.Code + ": " + e.Detail }

// ErrLegacyContainerNotRemoved leaves a successful migration with the old container stopped.
var ErrLegacyContainerNotRemoved = errors.New("legacy container was not removed")

// FinalLegacyBackup takes the final copy with the action that took the first.
type FinalLegacyBackup struct {
	Action      BackupAction
	Destination string
	// DrainLimit and DrainInterval bound the wait for clients to disconnect.
	DrainLimit, DrainInterval time.Duration
}

// Take validates and publishes the copy exactly as the first one.
func (f FinalLegacyBackup) Take(ctx context.Context, first BackupRef) (BackupRef, error) {
	failed := func(detail string) (BackupRef, error) {
		return BackupRef{}, FinalBackupError{Code: FinalBackupFailedCode, Detail: detail}
	}
	if f.Action.Resolver == nil || f.Action.Executor == nil {
		return failed(BackupFailureEngineUnavailable.String())
	}
	if err := f.waitAlone(ctx, first.Environment); err != nil {
		return BackupRef{}, err
	}
	action := f.Action
	action.Space = nil // the first copy measured the room for this one
	plan, err := action.Preflight(ctx, BackupRequest{Destination: f.Destination, ConfigEnvironment: string(first.Environment)})
	if err != nil {
		return failed(BackupPreflightFailureResult(err).FailureCode.String())
	}
	result := action.Run(ctx, plan)
	if result.Outcome != BackupValidated {
		return failed(result.FailureCode.String())
	}
	// A client that reconnected during the dump may have written after it.
	if err := f.waitAlone(ctx, first.Environment); err != nil {
		return BackupRef{}, err
	}
	return BackupRef{DumpPath: result.DumpPath, ManifestPath: result.ManifestPath, SHA256: result.SHA256, Size: result.Size, SourceHost: result.SourceHost, SourcePort: result.SourcePort, Environment: first.Environment}, nil
}

// waitAlone gives closing clients a moment and fails while any stays connected.
func (f FinalLegacyBackup) waitAlone(ctx context.Context, environment EnvironmentName) error {
	limit, interval := f.DrainLimit, f.DrainInterval
	if limit <= 0 {
		limit = 15 * time.Second
	}
	if interval <= 0 {
		interval = time.Second
	}
	deadline := time.Now().Add(limit)
	for {
		clients, err := f.otherClients(ctx, environment)
		if err != nil {
			return FinalBackupError{Code: FinalBackupFailedCode, Detail: "the sessions of the old database could not be listed"}
		}
		if clients == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return FinalBackupError{Code: OtherClientsCode, Detail: strings.ReplaceAll(clients, "\n", ", ")}
		}
		select {
		case <-ctx.Done():
			return FinalBackupError{Code: FinalBackupFailedCode, Detail: BackupFailureCancelled.String()}
		case <-time.After(interval):
		}
	}
}

func (f FinalLegacyBackup) otherClients(ctx context.Context, environment EnvironmentName) (string, error) {
	config, err := f.Action.Resolver.Resolve(ctx, ConfigRequest{Environment: string(environment)})
	if err != nil {
		return "", err
	}
	credential, err := f.Action.Transport.Prepare(config)
	if err != nil {
		return "", err
	}
	defer credential.Cleanup()
	var output inspectorBoundedOutput
	spec := ProcessSpec{Name: "docker", Args: legacyQuery(config, credential, otherClientsQuery), Timeout: time.Minute}
	if f.Action.Executor.Run(ctx, spec, &output).Outcome != ProcessSucceeded {
		return "", ErrProcessPrecondition
	}
	return strings.TrimSpace(output.String()), nil
}

// legacyQuery runs one statement on the legacy database with the client image.
func legacyQuery(config ResolvedConfig, credential CredentialFile, statement string) []string {
	return []string{"run", "--rm", "--pull=never", "--network", "host",
		"--mount", "type=bind,src=" + credential.hostPath + ",dst=" + ContainerPGPassPath + ",readonly", "--env", "PGPASSFILE=" + ContainerPGPassPath, string(PostgreSQLClientImage),
		"psql", "--no-password", "--tuples-only", "--no-align", "--host=" + config.Host, "--port=" + strconv.Itoa(config.Port),
		"--username=" + config.Username, "--dbname=" + config.Database, "--command=" + statement}
}
