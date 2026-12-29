# alice-installer — Operations Runbook

## Table of Contents

1. [First-time install](#first-time-install)
2. [Authentication values](#authentication-values)
3. [Password rotation](#password-rotation)
4. [Upgrade](#upgrade)
5. [Uninstall](#uninstall)
6. [Common issues](#common-issues)

---

## First-time install

### Prerequisites

- Linux (amd64 or arm64)
- Docker Engine ≥ 24.0 with the Compose v2 plugin (`docker compose version`)
- Non-interactive sudo authorization for Docker operations (`sudo -n docker info`)
- Free TCP ports: 5432, 6379, 9090, 4550, 8080, 3000, 8554, 8888, 8889, 8890, 1935, 19530, 9000, 9001

### Run the installer

```sh
# Download the binary for your architecture
curl -LO https://github.com/Ebenezer-Technologies/alice-installer/releases/latest/download/alice-installer_<version>_linux_amd64.tar.gz
tar -xzf alice-installer_<version>_linux_amd64.tar.gz
chmod +x alice-installer

# (Optional) verify the checksum
sha256sum -c checksums.txt

# Run the interactive installer (requires a real TTY)
./alice-installer
```

The installer will:

1. Run preflight checks (OS, arch, Docker, ports, directories).
2. Ask for a **WORKSPACE** name (e.g. `my-site` — alphanumeric, dash, underscore, max 64 chars).
3. Scan required ports and let you pick alternates for any conflicts.
4. Write a `.env` file to the media directory (`/opt/alice-media/.env` by default) with mode `0600`.
5. Pull container images.
6. Start services with `docker compose up -d`.
7. Poll healthchecks until all services are healthy.

### What WORKSPACE means

`WORKSPACE` is a human-readable site identifier written into `.env` as `WORKSPACE=<value>`. It is used by the backend to namespace data. It is **not** a filesystem path — it is a label. You cannot change it without a migration.

### Dry-run mode (preflight only)

```sh
./alice-installer --dry-run
```

This runs all preflight checks and prints a report, then exits without writing files or starting services. Useful in CI or before committing to an install.

---

## Authentication values

The installer keeps these private files (mode `0600`) in the workspace directory, next to `docker-compose.yml`. Their names and format are the ones of the backend's automatic deploy (`deploy/autodeploy/install.sh`), so either tool uses the files of the other.

| File | Content |
|---|---|
| `backend-auth.conf` | `JWT_SECRET`, `ALICE_SERVICE_TOKEN`, `ALICE_SERVICE_TOKEN_HOSTS`, `ALICE_INGEST_AUTH`, `ALICE_MEDIA_AUTH` |
| `websocket-auth.conf` | the same `ALICE_SERVICE_TOKEN` and `ALICE_MEDIA_AUTH` |

- Install, update, restart and legacy migration create the missing ones. An existing file is never changed. If a required value is missing or invalid, or a file is readable by others, the command stops before touching containers and says what to fix.
- `ALICE_INGEST_AUTH` starts in `warn`. `ALICE_MEDIA_AUTH` starts in `enforce` on a new installation, and in `warn` over an existing or legacy one, because screens already open still run the old web.
- A compose file installed by an older installer has no `env_file` lines. Update and restart leave it as it is and add `docker-compose.override.yml`, which gives the files to the containers. If you already have an override without those lines (`compose.override.yml`, `compose.override.yaml`, `docker-compose.override.yml` or `docker-compose.override.yaml`), the command stops and names the line to add. To run compose by hand with `-f`, include the override too.
- `JWT_SECRET` and `ALICE_SERVICE_TOKEN` must not contain `$`, quotes, spaces or `#`, because compose would change them; the command stops if they do. The generated values are hexadecimal. The values shared with a cloud must be like that too.
- `restart` does not give running containers new values. Run `alice-installer update`.
- **Back up both files with the rest of the installation**, in a place as protected as the server. New values log every user out.

### Edge connected to a cloud

An edge and its cloud share `JWT_SECRET` and `ALICE_SERVICE_TOKEN`. **Before installing the edge**, create `backend-auth.conf` in its workspace directory with the two values of the cloud, then install. The installer makes `websocket-auth.conf` from it.

```sh
dir="${XDG_CONFIG_HOME:-$HOME/.config}/alice-guardian"
mkdir -p -m 700 "$dir"
(umask 077 && "${EDITOR:-nano}" "$dir/backend-auth.conf")
```

```ini
JWT_SECRET=<value of the cloud>
ALICE_SERVICE_TOKEN=<value of the cloud>
ALICE_SERVICE_TOKEN_HOSTS=<host of the cloud that receives the events>
ALICE_INGEST_AUTH=warn
ALICE_MEDIA_AUTH=enforce
```

On an edge that is already installed, set the same values in both files and run `alice-installer update`. Everyone on that edge has to log in again.

### From `warn` to `enforce`

1. Reload every open screen, so that it runs the new web.
2. Read the backend and websocket logs for `[media-auth]` lines and give each listed client a credential.
3. Set `ALICE_MEDIA_AUTH=enforce` in **both** files (add the line if it is not there).
4. When every analytic and edge sends its token, set `ALICE_INGEST_AUTH=enforce` in `backend-auth.conf`.
5. Run `alice-installer update` to recreate the containers. It also pulls the current images.

---

## Password rotation

### Why this is critical

Early versions of `docker-compose.yml` had a hardcoded `POSTGRES_PASSWORD` value committed to git history. If you deployed from that file **before the installer was used**, your database password is in git history and must be rotated immediately.

### How to rotate

**1. Generate a new password**

```sh
openssl rand -base64 32
# or
head -c 32 /dev/urandom | base64
```

Note the new password — you will use it in the next steps.

**2. Update the running database**

```sh
# Connect to the running Postgres container
docker compose -f /opt/alice-media/docker-compose.yml exec postgres \
  psql -U postgres -c "ALTER USER postgres WITH PASSWORD 'NEW_PASSWORD_HERE';"
```

Replace `NEW_PASSWORD_HERE` with the password you generated.

**3. Update .env**

```sh
# Edit /opt/alice-media/.env and update the POSTGRES_PASSWORD line
# Use a text editor — do not commit the .env file to git
nano /opt/alice-media/.env
```

Set `POSTGRES_PASSWORD=NEW_PASSWORD_HERE`.

**4. Restart services**

```sh
docker compose -f /opt/alice-media/docker-compose.yml down
docker compose -f /opt/alice-media/docker-compose.yml --env-file /opt/alice-media/.env up -d
```

**5. Verify**

```sh
docker compose -f /opt/alice-media/docker-compose.yml ps
# All services should be "healthy" or "running"
```

**6. (Optional) Purge git history**

If the old password was committed:

```sh
# Using git-filter-repo (recommended over BFG)
pip install git-filter-repo
git filter-repo --path docker-compose.yml --path .env --invert-paths
```

Or use [BFG Repo-Cleaner](https://rtyley.github.io/bfg-repo-cleaner/) to remove the old values from history.

---

## Upgrade

**From v0.6.29 or older:** releases are now published in `Ebenezer-Technologies/alice-installer`. Run the [installation line of the README](README.md#install-one-liner), then `alice-installer update`. The installer goes first, the new images of Alice after.

### Standard upgrade (new binary, in-place update)

```sh
# Download and extract the new binary
curl -LO https://github.com/Ebenezer-Technologies/alice-installer/releases/latest/download/alice-installer_<version>_linux_amd64.tar.gz
tar -xzf alice-installer_<version>_linux_amd64.tar.gz
chmod +x alice-installer

# Refresh an existing install from persisted workspace artifacts
./alice-installer update --workspace-dir /opt/alice-media
```

**Update the installer before the new images are published.** An older installer does not create the [authentication values](#authentication-values), and the new backend exits with code 1 without them.

`update` is non-interactive and does not regenerate install artifacts (it only adds missing authentication files). It requires:

- `/opt/alice-media/.env`
- `/opt/alice-media/docker-compose.yml`

Then it performs `docker compose pull` followed by `docker compose up -d` using those exact files.

### Health check at the end

Install and `update` end well only when every service stays ready, without restarting, for a 15 second window. They wait up to 5 minutes, because the first database migrations take a while; a restart only starts the window again. Otherwise they fail and name each service, how many times it restarted and the command to read its log, for example `sudo docker logs alice_backend`. `restart` does not check this.

### Going back to the previous installer

If the workspace still has the compose file of an older installer (no `env_file` lines), do **not** run the previous installer's `update`: it ignores `docker-compose.override.yml`, the backend restarts in a loop and the command still ends well. Go back with the new installer's `update`, or run this in the workspace folder:

```sh
sudo docker compose up -d
```

That command does not add the GPU overlay; on a GPU server use the new installer's `update`.

An older installer with the new images leaves no backend, so always update the installer first.

### Limit the container logs on an existing installation

New installations keep at most 3 log files of 50 MB per service. `update` never rewrites an existing `docker-compose.yml`, so add these lines by hand to **every** service in it, at the same indentation as `image:`:

```yaml
    logging:
      driver: json-file
      options:
        max-size: "50m"
        max-file: "3"
```

The limit only applies to containers created after the change; `restart` is not enough. In the workspace folder, check the file and create the containers again:

```sh
sudo docker compose config -q
sudo docker compose up -d
```

On a GPU server run `alice-installer update` instead of the second command: it adds the GPU overlay (and also pulls new images).

On a migrated client that kept the old Redis and RTSP, also use `alice-installer update`: `docker compose up -d` fails with a name conflict (exit 1) and applies no limits, while the services keep running. `update` leaves out Redis and RTSP, so their logs have no limit until their old project creates them again.

The services stop for a moment, the old logs are deleted with the old containers, and the data in the volumes is kept.

### In-place service restart (no image refresh)

```sh
# Restart running services using existing workspace artifacts
./alice-installer restart --workspace-dir /opt/alice-media
```

`restart` is non-interactive and uses the same artifact requirements as `update`:

- `/opt/alice-media/.env`
- `/opt/alice-media/docker-compose.yml`

If `/opt/alice-media/docker-compose.gpu.yml` exists and GPU toolkit detection is positive, it is included after the base compose file (same ordering contract as `update`).

`restart` executes exact `docker compose restart` semantics. It does **not** run install flows and does **not** substitute `down/up` or `pull/up`.

Cross-platform behavior is intentionally equivalent on Linux (amd64/arm64) and Windows (amd64): command recognition, artifact targeting, success signaling, and failure signaling remain the same.

### Check what changed

Read the release notes and `RUNBOOK.md` for the new version before upgrading. Pay special attention to the `⚠️ Security` section — it will list required actions (such as password rotation) for specific upgrade paths.

---

## Contextual installation menu

Interactive mode performs a read-only detection step after the splash screen and before preflight. It uses the selected `--workspace-dir` and the required `.env` and `docker-compose.yml` artifacts. Partial, unreadable, malformed, conflicting, or otherwise ambiguous evidence blocks lifecycle actions rather than treating the host as clean.

Legacy PM2 probing is Linux amd64/arm64 only. It requires exact, configured Alice-specific identifiers with corroborating deployment paths. The production policy is intentionally empty until historical identifiers are confirmed, so generic PM2 processes never qualify. Unsupported platforms show no legacy positive result.

Use the explicit `update` or `restart` commands when their artifact requirements are met. Uninstall remains informational and blocked.

## Legacy migration and recovery

Legacy restore is offered only after a confirmed interactive Migration selection on Linux amd64 or arm64. It is never offered by Windows, unsupported platforms, Install, Update, Restart, `--dry-run`, unattended, or headless routes; those routes retain their existing behavior.

### Cutover contract

0. After the backup is confirmed, and before anything is stopped, the installer in this order:
   - pulls and checks the images of the services it will deploy, leaving out the legacy Redis and RTSP that stay (failure: `stage=migration-images`; on a host without registry access the migration cannot run);
   - gets `postgres:16-alpine`, the one client that lists the backups, dumps the target and restores (failure: `backup-helper-precondition`);
   - measures the source database and checks the free space: three backups of that size under `/opt/alice/backups/` (first, final and rollback), plus that size and 1 GiB for the new database in the Docker volumes; when both are on one file system the amounts add up (failure: `backup-disk-space`, with the amounts and places).
   None of these failures stops, removes or renames anything. The images are not pulled again after the stop.
0a. Every question is asked next, still with nothing stopped: the old database disposition, preflight, workspace name, optional packages and ports (the ports held by the old system count as free). After PM2 is stopped nothing waits for the operator until success or recovery.
1. Before preflight or any installation side effect, the installer revalidates the legacy backup and stops only a PM2 identity proven by canonical Linux process and socket evidence: `/opt/alice-guardian` on TCP `8080`, or `/opt/backend_alice_guardian` on TCP `9090` or `4550`. `pm2`, `ss`, and readable `/proc` identity metadata are required; missing, ambiguous, or changed evidence blocks migration.
1a. With PM2 stopped, the installer waits up to 15 seconds for every other session on the old database to close (`pg_stat_activity`), takes the **final backup**, validates it, checks the sessions again, and only then stops the old PostgreSQL. The restore uses the final backup. Failures (`stage=migration-final-backup`) never stop PostgreSQL and start PM2 again:
   - `legacy-database-has-other-clients`: the screen lists user and application; close those clients and run the installer again. A client that connects, writes and disconnects while the dump runs is not detected.
   - `final-backup-failed`: the screen names the backup step that failed.
   With the remove option the old container is only stopped here; it is removed after the migration ends well. If that removal fails, the success screen gives the command.
2. The chosen ports are checked again (`stage=migration-port-check` recovers without asking). The deployment starts every service except `backend`, which is created but not started. The restore waits until the new PostgreSQL accepts connections (cancellable, at most **2 minutes**; a new database takes a while to initialize) and starts `backend` only over the restored data, so it never accepts data that the restore would discard. Dump and restore steps have at least 30 minutes, more for large databases (at 512 KiB/s).
3. Names are immutable: application `backend` / `alice_backend`; database `postgresql-master` / `alice_postgresql-master`. PostgreSQL stays running; the installer never uses whole-stack shutdown or PostgreSQL service control.
4. Before replacement, three validated custom-format backups are retained under `/opt/alice/backups/`: the first and the final legacy archive, and the target rollback archive. None is overwritten or deleted automatically.
5. The target is destructively replaced: sessions are terminated, the database is dropped and recreated, then `pg_restore --exit-on-error --no-owner --no-privileges` restores the legacy archive. This is not a merge.
6. Success requires restore exit evidence, a new target connection, at least one non-system application table, PostgreSQL reachability, and a healthy restarted backend. Only then does the installer consume the PM2 lease and intentionally leave the proven legacy PM2 set stopped.
7. So that a reboot does not bring the old system back, the installer then runs `docker update --restart=no` on the old PostgreSQL container and, when it stopped PM2 services, `sudo pm2 save` (your other PM2 applications are saved as they are). The success screen shows the previous restart policy (also in the log, as `restart-policy-<name>`). If one of these steps fails, the migration is still good and the screen gives the command to run.

### Go back after a successful migration

Data written since the migration stays only in the new database. The old PostgreSQL container exists only if you did not choose to remove it.

1. `sudo docker stop alice_backend alice_websocket alice_web alice_postgresql-master`
2. `sudo docker update --restart=no alice_backend alice_web alice_postgresql-master`
3. `sudo docker update --restart=always postgres_postgresql-master_1` (use the policy the success screen showed), then `sudo docker start postgres_postgresql-master_1`
4. `sudo pm2 list`, `sudo pm2 start <id>` for each old Alice service, then `sudo pm2 save`
5. `touch /opt/alice-media/migration-not-completed` (use the folder of `docker-compose.yml`; the success screen prints the full line). Without it the installer sees a migrated client and does not offer the migration again; run it too if you went back earlier without it. Run it as the user that runs the installer, **without `sudo`**: a file owned by root makes the next migration fail.

Only create that file on a client that went back. The next migration replaces the new database with the data of the old one (a copy of the new one is kept in `/opt/alice/backups/`).

### Partial cutover recovery

Any failure after the drop/recreate boundary is a **partial cutover**, never an install success. The installer then starts an automatic rollback, but today it cannot finish with real Compose: it stops at the step that proves `backend` is stopped (`restore-rollback-stop`), because `compose ps` does not list a stopped container. Nothing is restored automatically: the database stays as the migration left it (migrated data, possibly incomplete), `backend` is not started again, and all backups remain available. The new services, PostgreSQL included, are then stopped as described below; their data stays in the volume.

On every install failure, restore failure, cancellation, terminal abandonment, or verification failure after PM2 quiescence, database rollback is attempted first when needed. Then, if the new services had been written, the installer stops `backend`, `websocket`, `web` and `postgresql-master` (they hold the ports of the old system; no container or volume is removed), sets their restart policy to `no` so that a reboot does not start them beside the old system, and attempts bounded recovery of the legacy PostgreSQL container. PM2 is started only after that database accepts connections over TCP, waiting at most 2 minutes; otherwise the screen shows `legacy-postgres-not-ready` and PM2 stays stopped. Preserve `/opt/alice/backups/` unchanged, record the redacted stage/code shown by the installer, and escalate with those paths and checksums.

A new attempt works from that state: while the workspace holds `migration-not-completed`, the installer offers the migration again, removes the stopped new containers (never their volumes) and creates them anew. Redis and RTSP are not touched by the recovery: ones kept from the old system never were, and ones the new installation created keep running.

### Start the old system by hand

The final screen prints these commands with the PM2 ids of this host. Write them down before leaving it.

If the installer was killed (terminal closed, power cut), some new containers may not exist yet. `No such container` in steps 1 and 2 is then normal: go on with the next step.

1. Stop the new services: `sudo docker stop alice_backend alice_websocket alice_web alice_postgresql-master`
2. Keep them down after a reboot (the automatic recovery already did): `sudo docker update --restart=no alice_backend alice_web alice_postgresql-master`
3. Start the old database: `sudo docker start postgres_postgresql-master_1`. The container is there even if you chose to remove it: removal happens only after a successful migration.
4. Wait until the old database accepts connections, with the host and port printed on the final screen: `sudo docker run --rm --network host postgres:16-alpine pg_isready -h <host> -p <port>`
5. Start the old application: `sudo pm2 list`, then `sudo pm2 start <id>` for each service the installer stopped.

Backups are in `/opt/alice/backups/`: the legacy database is the `.dump` named on the final screen, with its `.manifest.json` (the final backup once it was taken); the first backup is also kept and is older. `alice-target-rollback-*.dump` is the new database before the restore. Never delete the Docker volumes, nor any backup before the migration has ended well.

 Do not retry with a merge, a different dump, `docker compose down`, broad PM2 commands, or manual PostgreSQL service restart. Passwords, pgpass paths, raw dump output, and raw command diagnostics are intentionally not displayed.

Feature rollback removes the interactive restore action and returns Migration to its validated-backup completion state. It does not delete either operator backup or change non-migration routes.

## Uninstall

Uninstall is not implemented by the installer or its contextual menu. Do not infer a deletion procedure from this runbook. A future operation requires an approved ownership, backup, confirmation, recovery, and rollback contract before it can be documented or exposed.

---

## Common issues

### Docker not running

**Symptom**: Preflight fails with `Docker daemon unreachable`.

**Fix**:

```sh
sudo systemctl start docker
sudo systemctl enable docker  # start on boot
sudo usermod -aG docker $USER  # then log out and back in
```

### GPU toolkit missing

**Symptom**: Preflight shows `WARN: NVIDIA Container Toolkit not detected`.

This is non-blocking — the backend will run on CPU. To enable GPU acceleration:

```sh
# Install nvidia-container-toolkit
curl -fsSL https://nvidia.github.io/libnvidia-container/gpgkey | sudo gpg --dearmor -o /usr/share/keyrings/nvidia-container-toolkit-keyring.gpg
# ... follow https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/install-guide.html
sudo systemctl restart docker
```

Re-run the installer to pick up the GPU overlay.

### Port conflict

**Symptom**: Preflight shows `WARN: Port conflicts`.

**Fix**: The installer will ask you to pick alternate ports during the interactive session. Run the installer and provide alternate ports when prompted. Common conflicts:

- **5432 (Postgres)**: another Postgres instance running — use `sudo systemctl stop postgresql`
- **6379 (Redis)**: another Redis instance running — use `sudo systemctl stop redis`
- **8080 (Web)**: a web server on port 80 or 8080 — stop the conflicting service or choose an alternate port

### Terminal too small

**Symptom**: The TUI shows "Terminal too small. Resize to at least 80×24."

**Fix**: Resize your terminal window to at least 80 columns × 24 rows. Most modern terminals support this. If running over SSH, ensure your SSH client passes the correct terminal dimensions.

### Installer exits with "stdin is not a terminal"

**Symptom**: `alice-installer: stdin is not a terminal. Run interactively in a TTY.`

**Fix**: The installer requires a real TTY. Do not pipe input to it. If running over SSH, use `ssh -t user@host` to allocate a pseudo-TTY. For non-interactive use, use `--dry-run`.

### Docker sudo authorization

**Symptom**: The installer reports that non-interactive sudo authorization is required for Docker operations.

**Fix**: Authorize sudo in the interactive session when prompted. Unattended runs require a preauthorized sudo credential; verify it with `sudo -n docker info`. The installer remains a non-root process and elevates only Docker and Docker Compose commands.
