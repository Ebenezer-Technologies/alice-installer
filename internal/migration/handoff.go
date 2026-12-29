package migration

import (
	"context"
	"errors"
	"github.com/jcaltamar/alice-installer/internal/installation"
	"sync"
	"time"
)

// LegacyPostgreSQLNotReadyCode means PM2 was left stopped: its database did not answer.
const LegacyPostgreSQLNotReadyCode = "legacy-postgres-not-ready"

type PreInstallMigrationCoordinator struct {
	Legacy          BackupRevalidator
	PM2             installation.LegacyPM2Quiescer
	Container       LegacyContainerController
	Final           FinalBackup
	RecoveryContext func() (context.Context, context.CancelFunc)
}

// Retirement says what was done so that the old system stays off after a reboot.
type Retirement struct {
	RestartPolicy string   // the policy the old container had
	Pending       []string // commands left to run by hand
}

type PreInstallMigrationLease struct {
	Retirement Retirement
	// Final is the copy to restore, taken with no writers left.
	Final       BackupRef
	owner       *PreInstallMigrationCoordinator
	quiescence  installation.PM2Quiescence
	containerID string
	disposition ContainerDisposition
	sourceHost  string
	sourcePort  int
	pm2Only     bool
	mu          sync.Mutex
	consumed    bool
}

type PM2Target struct {
	PMID int64
	Name string
	Port uint16
}

func (l *PreInstallMigrationLease) PM2Targets() []PM2Target {
	if l == nil {
		return nil
	}
	targets := make([]PM2Target, 0, len(l.quiescence.Processes))
	for _, process := range l.quiescence.Processes {
		targets = append(targets, PM2Target{PMID: process.PMID, Name: process.Name, Port: process.Port})
	}
	return targets
}

func (c *PreInstallMigrationCoordinator) Begin(ctx context.Context, backup BackupRef, containerID string, disposition ContainerDisposition) (*PreInstallMigrationLease, error) {
	if c == nil || c.Legacy == nil || c.PM2 == nil || c.Container == nil || c.Final == nil || !fullContainerID.MatchString(containerID) || disposition > DispositionRemove || ctx.Err() != nil {
		return nil, errors.New("pre-install migration is unavailable")
	}
	if _, err := c.Legacy.Revalidate(ctx, backup); err != nil || ctx.Err() != nil {
		return nil, errors.New("pre-install migration backup is invalid")
	}
	quiescence, err := c.PM2.Quiesce(ctx)
	if err != nil || ctx.Err() != nil || !completeQuiescence(quiescence) {
		if len(quiescence.Evidence) > 0 {
			recovery, recoveryErr := c.recover(quiescence)
			if recoveryErr != nil || !recovery.Verified {
				code := recovery.Code
				if code == "" {
					code = "pm2-recovery-unproven"
				}
				lease := &PreInstallMigrationLease{owner: c, quiescence: cloneQuiescence(quiescence), pm2Only: true}
				return lease, errors.Join(installation.QuiescenceError{Code: code, Diagnostic: recovery.Diagnostic}, err, recoveryErr)
			}
		}
		return nil, errors.Join(errors.New("pre-install migration quiescence is incomplete"), err)
	}
	final, err := c.Final.Take(ctx, backup)
	if err != nil || ctx.Err() != nil {
		return c.restartAfterFailedCopy(quiescence, err)
	}
	lease := &PreInstallMigrationLease{Final: final, owner: c, quiescence: cloneQuiescence(quiescence), containerID: containerID, disposition: disposition, sourceHost: backup.SourceHost, sourcePort: backup.SourcePort}
	// Only stopped: a container is removed after the migration ended well.
	if _, err := c.Container.Apply(ctx, containerID, DispositionStop); err != nil || ctx.Err() != nil {
		if c.waitDatabase(backup.SourceHost, backup.SourcePort) != nil {
			// Left to the recovery, which tries again and says what to do.
			return lease, errors.New("legacy container disposition failed")
		}
		_, _ = c.recover(quiescence)
		if errors.Is(err, ErrSudoDockerPermission) {
			return nil, ErrSudoDockerPermission
		}
		return nil, errors.New("legacy container disposition failed")
	}
	return lease, nil
}

// restartAfterFailedCopy puts PM2 back: PostgreSQL was never stopped.
func (c *PreInstallMigrationCoordinator) restartAfterFailedCopy(quiescence installation.PM2Quiescence, cause error) (*PreInstallMigrationLease, error) {
	var failed FinalBackupError
	if !errors.As(cause, &failed) {
		failed = FinalBackupError{Code: FinalBackupFailedCode, Detail: BackupFailureDump.String()}
	}
	if len(quiescence.Evidence) > 0 {
		if recovery, err := c.recover(quiescence); err != nil || !recovery.Verified {
			return &PreInstallMigrationLease{owner: c, quiescence: cloneQuiescence(quiescence), pm2Only: true}, failed
		}
	}
	return nil, failed
}

// CompleteSuccess keeps the old system off after a reboot and removes its
// container when that was chosen. The migration stays good if a step fails: the
// command is left in lease.Retirement.
func (c *PreInstallMigrationCoordinator) CompleteSuccess(lease *PreInstallMigrationLease) error {
	quiescence, first, err := c.consume(lease)
	if err != nil || !first || lease.pm2Only {
		return err
	}
	step := func(command string, run func(context.Context) error) {
		ctx, cancel := c.recoveryContext()
		defer cancel()
		if run(ctx) != nil {
			lease.Retirement.Pending = append(lease.Retirement.Pending, command)
		}
	}
	step("sudo docker update --restart=no "+LegacyPostgreSQLMasterName, func(ctx context.Context) error {
		policy, err := c.Container.DisableRestart(ctx, lease.containerID)
		lease.Retirement.RestartPolicy = policy
		return err
	})
	// Only when something was stopped here: saving otherwise could drop saved entries.
	if len(quiescence.Processes) > 0 {
		step("sudo pm2 save", c.PM2.Save)
	}
	if lease.disposition == DispositionRemove {
		step("sudo docker rm "+LegacyPostgreSQLMasterName, func(ctx context.Context) error {
			_, err := c.Container.Apply(ctx, lease.containerID, DispositionRemove)
			return err
		})
	}
	return nil
}
func (c *PreInstallMigrationCoordinator) CompleteFailure(lease *PreInstallMigrationLease) (installation.PM2Recovery, error) {
	quiescence, first, err := c.consume(lease)
	if err != nil || !first {
		return installation.PM2Recovery{}, err
	}
	// PM2 applications must not start against a database that is not there.
	if !lease.pm2Only {
		containerCtx, cancelContainer := c.recoveryContext()
		container, containerErr := c.Container.Recover(containerCtx, lease.containerID)
		cancelContainer()
		if containerErr != nil || !container.Verified || c.waitDatabase(lease.sourceHost, lease.sourcePort) != nil {
			return installation.PM2Recovery{Code: LegacyPostgreSQLNotReadyCode}, errors.Join(errors.New(LegacyPostgreSQLNotReadyCode), containerErr)
		}
	}
	return c.recover(quiescence)
}

// LegacyPostgreSQLReadyLimit is how long the recovery waits for the old database.
const LegacyPostgreSQLReadyLimit = 2 * time.Minute

func (c *PreInstallMigrationCoordinator) waitDatabase(host string, port int) error {
	ctx, cancel := context.WithTimeout(context.Background(), LegacyPostgreSQLReadyLimit)
	defer cancel()
	return c.Container.WaitAccepting(ctx, host, port)
}
func (c *PreInstallMigrationCoordinator) recover(quiescence installation.PM2Quiescence) (installation.PM2Recovery, error) {
	ctx, cancel := c.recoveryContext()
	defer cancel()
	return c.PM2.Recover(ctx, quiescence)
}
func (c *PreInstallMigrationCoordinator) consume(lease *PreInstallMigrationLease) (installation.PM2Quiescence, bool, error) {
	if c == nil || lease == nil || lease.owner != c {
		return installation.PM2Quiescence{}, false, errors.New("pre-install migration lease is invalid")
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.consumed {
		return installation.PM2Quiescence{}, false, nil
	}
	lease.consumed = true
	return cloneQuiescence(lease.quiescence), true, nil
}
func (c *PreInstallMigrationCoordinator) recoveryContext() (context.Context, context.CancelFunc) {
	parent, cancel := context.Background(), func() {}
	if c.RecoveryContext != nil {
		parent, cancel = c.RecoveryContext()
	}
	ctx, timeoutCancel := context.WithTimeout(parent, 10*time.Second)
	return ctx, func() { timeoutCancel(); cancel() }
}
func completeQuiescence(quiescence installation.PM2Quiescence) bool {
	if quiescence.NoopVerified {
		return len(quiescence.Processes) == 0 && len(quiescence.Evidence) == 0
	}
	if len(quiescence.Processes) == 0 || len(quiescence.Processes) != len(quiescence.Evidence) {
		return false
	}
	for index, evidence := range quiescence.Evidence {
		identity := quiescence.Processes[index]
		if !evidence.StopVerified || evidence.PMID != identity.PMID || evidence.OriginalPID != identity.PID || evidence.Port != identity.Port || evidence.StartTicks != identity.StartTicks {
			return false
		}
	}
	return true
}
func cloneQuiescence(source installation.PM2Quiescence) installation.PM2Quiescence {
	return installation.PM2Quiescence{Processes: append([]installation.PM2ProcessIdentity(nil), source.Processes...), Evidence: append([]installation.PM2StoppedEvidence(nil), source.Evidence...), NoopVerified: source.NoopVerified}
}
