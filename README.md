# alice-installer

TUI installer for the Alice Guardian Docker Compose stack. Written in Go with Bubbletea.

## Install (one-liner)

```sh
curl -fsSL https://raw.githubusercontent.com/Ebenezer-Technologies/alice-installer/main/scripts/install.sh | bash
```

The script detects your OS + CPU architecture, downloads the matching binary from the latest GitHub release, verifies the SHA256 checksum, and installs to `~/.local/bin/alice-installer`. Override the destination with `INSTALL_DIR=/usr/local/bin` or pin a version with `VERSION=v0.1.0`.

After install:

```sh
alice-installer          # launch the interactive TUI
alice-installer --help   # list flags
alice-installer --dry-run  # run preflight only (no writes, no deploy)
alice-installer update   # refresh an existing deployment in-place
alice-installer restart  # restart existing services in-place
```

## Interactive installation detection

After the splash screen, interactive mode checks the selected workspace before it enters install preflight. The check is read-only and shows only safe evidence categories.

| Detected state | Interactive action |
| --- | --- |
| No current or configured legacy evidence | Install |
| Complete current Compose artifacts | Update; Uninstall is shown but blocked |
| Confirmed legacy deployment on Linux amd64/arm64 | Migration Step 1: reviewed, confirmed backup |
| Partial, conflicting, unreadable, or ambiguous evidence | No lifecycle action; exit or use an explicit CLI route after manual verification |

Current Compose detection uses `.env` and `docker-compose.yml` in `--workspace-dir`. Legacy PM2 probing is supported only on Linux amd64 and arm64. Its default policy is intentionally empty: the installer does not guess PM2 process names, scripts, or deployment paths. Unsupported platforms do not infer a legacy installation.

Uninstall remains informational and blocked. On Linux amd64/arm64 only, a confirmed legacy deployment can enter Migration Step 1. The operator reviews a redacted production configuration, exact PostgreSQL 11 container identity, and protected default destination, then presses Enter to confirm. Nothing is created before that confirmation.

Migration is available only after interactive confirmation on Linux amd64/arm64. Before preflight or any installation side effect, it revalidates the legacy backup and selectively quiesces only a fully proven legacy PM2 process: `/opt/alice-guardian` on TCP `8080`, or `/opt/backend_alice_guardian` on TCP `9090` or `4550`. This requires `pm2`, `ss`, and readable Linux `/proc` process identity metadata; incomplete or ambiguous evidence blocks migration without installing. The existing deploy remains unchanged; it creates Compose service `backend` without starting it, waits until the new PostgreSQL accepts connections (at most 2 minutes), restores, and only then starts it, so no data is accepted and discarded. Compose identities are immutable: `backend`/`alice_backend` and `postgresql-master`/`alice_postgresql-master`. PostgreSQL stays running.

After the backup is confirmed, and before anything is stopped, the installer pulls and checks the images of the services it will deploy (the legacy Redis and RTSP that stay are left out) and `postgres:16-alpine`, the one client that validates, dumps the target and restores. It then measures the source database and requires room for three backups and the new data directory. This first backup is taken with everything running and only proves that the copy works. Once PM2 is stopped, the installer checks that no other client is connected to the old database, takes and validates the final backup, stops PostgreSQL, and later restores that final one. If the final backup fails or another client stays connected, PM2 is started again and PostgreSQL is never stopped. With the remove option, the old container is removed only after the migration ends well. Every question (preflight, workspace, packages, ports) is asked before anything is stopped. After success the old PostgreSQL container gets restart policy `no` and `pm2 save` records the stopped Alice processes, so a reboot keeps the old system off; after an automatic recovery it is the new services that get `no`, and the migration can be run again. While Docker steps run or the old services are stopped, the sudo ticket is renewed every minute; no password is kept. If any of this fails, the migration ends with nothing stopped. The images are not pulled again after the stop.

Before destructive replacement, the installer retains three validated custom-format backups under `/opt/alice/backups/`: the first and final legacy dumps and a newly created target rollback backup. It explicitly drops and recreates the target database, then restores with fail-fast `pg_restore --exit-on-error --no-owner --no-privileges`; it never merges data. A successful restore also requires a fresh connection, a non-system application table, PostgreSQL reachability, and backend health.

Any failure, cancellation, or abandoned migration after PM2 quiescence first attempts database rollback when required, stops the new `backend`, `websocket`, `web` and `postgresql-master` (removing no container or volume) so their ports are free, then attempts bounded recovery of the legacy PostgreSQL container and, once it accepts connections over TCP (at most 2 minutes), exactly the PM2 identities it stopped. The final screen shows the failed stage and code and the commands to start the old system by hand (also in `RUNBOOK.md`). Final `InstallSuccessMsg` is the only completion that retains the proven legacy PM2 set stopped. Any database failure after replacement begins is an explicit partial cutover. The installer then starts an automatic rollback, but today it cannot finish with real Compose: it stops at the step that proves `backend` is stopped (`restore-rollback-stop`), because `compose ps` does not list a stopped container. Nothing is restored automatically: the database stays as the migration left it (migrated data, possibly incomplete), all backups are retained and `backend` is not started again; the new services, PostgreSQL included, are then stopped as above with their data kept. Follow `RUNBOOK.md`. Passwords, raw dump output, command output, and pgpass paths are never shown.

Install, Update, Restart, `--dry-run`, unattended/headless, Windows, and unsupported-platform routes remain unchanged and cannot invoke restore. Feature rollback removes the interactive restore action only; it never deletes operator backups.

## Update or restart an existing installation

A migration keeps the legacy `alice_redis` and `alice_rtsp` containers that are running. If one of them is stopped, the migration ends before it stops anything and says how to start or remove it. Later, `update` leaves out of pull, deploy and health check any of the two that another Compose project is running, and says that it was not updated.

Use `alice-installer update` to refresh containers using the existing workspace artifacts from a prior install.

```sh
# default workspace: ${XDG_CONFIG_HOME:-$HOME/.config}/alice-guardian
alice-installer update

# explicit workspace
alice-installer update --workspace-dir /opt/alice-media
```

Update mode is non-interactive. It reuses `docker-compose.yml` and `.env` from the selected workspace, then runs:

1. `docker compose pull`
2. `docker compose up -d`
3. waits up to 5 minutes until every service stays ready, without restarting, for a 15 second window; otherwise it fails and names the service and how to read its log

If `.env` or `docker-compose.yml` are missing, update exits with an actionable error instead of falling back to install flows.

Before pulling, update creates the [authentication values](#authentication-values) if they are missing.

Use `alice-installer restart` when you only need to restart running services without pulling images or recreating containers.

```sh
# default workspace: ${XDG_CONFIG_HOME:-$HOME/.config}/alice-guardian
alice-installer restart

# explicit workspace
alice-installer restart --workspace-dir /opt/alice-media
```

Restart mode is non-interactive and reuses the same persisted artifact contract as update (`.env`, `docker-compose.yml`, optional `docker-compose.gpu.yml`). It executes exact `docker compose restart` semantics (no install fallback, no `down/up`, no `pull/up`).

## Authentication values

The backend does not start without `JWT_SECRET`, and the backend and websocket must share `ALICE_SERVICE_TOKEN`. Install, update, restart and legacy migration create what is missing in two private files (mode `0600`) next to `docker-compose.yml`: `backend-auth.conf` and `websocket-auth.conf`. Existing files are never changed.

- **Back them up with the installation.** New values log every user out and break the link between an edge and its cloud.
- **Update the installer before the new images are published.** An older installer does not create these values, and the new backend exits without them.

See [RUNBOOK.md](RUNBOOK.md#authentication-values) for edges connected to a cloud and for going from `warn` to `enforce`.

## Manual install

Grab the archive for your platform from [Releases](https://github.com/Ebenezer-Technologies/alice-installer/releases), verify against `checksums.txt`, extract, and drop the `alice-installer` binary anywhere on your `PATH`.

## Targets (v1)

- Linux amd64
- Linux arm64

macOS and Windows are planned for later iterations.

## SDD artifacts

See `openspec/changes/` for the specification-driven development artifacts that produced this binary:

- `installer-tui/` — base installer (proposal, design, 5 capability specs, 84-task breakdown)
- `installer-bootstrap/` — sudo auto-elevation for /opt directory creation
- `installer-docker-bootstrap/` — Docker install + systemd + usermod actions

## Build from source

```sh
git clone https://github.com/Ebenezer-Technologies/alice-installer.git
cd alice-installer
make test        # run unit tests
make test-short  # skip slow/integration
make build       # host arch binary in bin/
make build-all   # cross-compile to dist/ (linux/amd64, linux/arm64)
make lint        # golangci-lint
```

## Layout

```
cmd/installer/       entry point
internal/
  assets/            embedded docker-compose.yml, overlay, .env.example, logo
  compose/           compose runner wrapper
  docker/            docker client wrapper
  envgen/            .env template + password generation
  platform/          arch / OS / GPU detection
  ports/             port scanning + conflict resolution
  preflight/         pre-install checks coordinator
  secrets/           crypto/rand password generation
  theme/             Lipgloss color tokens from LogoNight.png
  tui/               Bubbletea Model/Update/View per state
openspec/            SDD planning artifacts
```

### End-to-end tests

The E2E harness boots a real Ubuntu 22.04 container with systemd as PID 1 (no Docker pre-installed) and runs `alice-installer --unattended` inside it. The installer's bootstrap downloads and configures Docker from scratch, which is exactly what happens on a fresh production machine.

**Requirements:** a working local Docker daemon and ~500 MB of free disk (basic mode).

```sh
make e2e                   # basic mode — stops before pull + up
FULL_DEPLOY=1 make e2e     # full mode — pulls images (~3 GB) and brings services up
```

The basic mode validates:

- Docker is installed and the `docker compose` plugin works
- Docker and Compose operations work for non-root `testuser` through preauthorized `sudo -n`, without docker-group membership
- `/opt/alice-media` and `/opt/alice-config` are created and writable
- `.env` and both compose files are written to the workspace directory

`FULL_DEPLOY=1` additionally pulls all images and asserts that redis and postgres containers come up healthy.

## Release process

Tag a release on `main` to trigger the goreleaser workflow:

```sh
git tag v0.1.0
git push origin v0.1.0
```

GitHub Actions builds statically-linked binaries for `linux/amd64` and `linux/arm64`, publishes a release with `checksums.txt`, and makes the `scripts/install.sh` one-liner work against the new version.

## License

TBD.
