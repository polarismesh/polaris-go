# Agent catalog refresh

[简体中文](README-zh.md)

Verify that one SDKContext sees Agent services added and removed on a real Polaris deployment. The program creates a unique test namespace and one ordinary service to check type filtering. It checks that the next refresh sends the first revision and receives `DataNoChange`, then checks that 20 cached reads send zero additional Discover requests. It creates a second Agent and removes both Agents in turn. The final read must return an empty Agent catalog while the ordinary service still exists.

Service fixtures are catalog entries, so the example requires no Agent instances or LLM credentials.

## Prerequisites

- The build machine needs Go 1.19 or newer, matching the repository `go.mod`.
- The target Polaris supports typed `SERVICES` discovery, that is `SERVICES + SERVICE_TYPE_AI_AGENT`. Otherwise the program fails with `ErrCodeAgentDiscoveryUnsupported`.
- Discovery gRPC (8091 by default) and Console HTTP (8090 by default) are reachable.
- Creating and deleting a non-`default` namespace and its services is allowed.

The cloud host needs only `bash` and `tar`, plus `curl` and `jq` for cleanup. It does not need Go.

## Environment variables

| Variable | Purpose | Default |
| --- | --- | --- |
| `POLARIS_SERVER` | Polaris host; when set it is the single target for Discovery and Console | required, or pass `-discover-address` |
| `POLARIS_SERVER_ADDRESS` | Discovery gRPC `host:port`, only used when `POLARIS_SERVER` is unset | derived from `POLARIS_SERVER` on 8091 |
| `POLARIS_CONSOLE_ADDRESS` | Console HTTP(S) address, only used when `POLARIS_SERVER` is unset | derived from `POLARIS_SERVER` on 8090 |
| `POLARIS_TOKEN` | SDK `global.serverConnector.token`, also used for fixture management | empty |
| `POLARIS_CONSOLE_TOKEN` | Console token used only by `cleanup.sh` | falls back to `POLARIS_TOKEN` |
| `POLARIS_HTTP_PORT` | Console port used only by `cleanup.sh`, only when `POLARIS_SERVER` is unset | `8090` |

Polaris authentication is disabled by default, so such deployments need no token. Tokens are read only from the environment and are never accepted as command-line arguments. The scripts record only `auth=disabled` or `auth=configured` and never print a token value.

When `POLARIS_SERVER` is set (or `run-cloud.sh --server`, `cleanup.sh --polaris-server`), it is the only target: Discovery uses `<host>:8091` and Console uses `http://<host>:8090`. Inherited `POLARIS_SERVER_ADDRESS`, `POLARIS_CONSOLE_ADDRESS` and `POLARIS_HTTP_PORT` variables are ignored with a notice and recorded in `run-info.txt` as `ignored_address_env`. To point one endpoint elsewhere, pass `-discover-address` or `-console-address` explicitly (`--console-address` and `--polaris-http-port` for `cleanup.sh`), or leave `POLARIS_SERVER` unset and use the address variables.

## Run locally

From the repository root:

```bash
POLARIS_SERVER=polaris.example bash examples/agent-discovery-cache/verify.sh
```

`verify.sh` builds the host binary from source and then calls `run-cloud.sh`. For separate hosts or custom ports:

```bash
bash examples/agent-discovery-cache/verify.sh \
  -discover-address polaris-discover.example:8091 \
  -console-address https://polaris-console.example:8090 \
  -timeout 30s
```

## Cloud deployment package

The repository only builds the package; upload, deployment, execution and cleanup belong to the cloud test process.

```bash
# linux/amd64 by default; use --target linux/arm64 for an ARM64 host
bash examples/agent-discovery-cache/build-cloud-package.sh
```

The archive is written as `examples/agent-discovery-cache/dist/polaris-go-agent-discovery-cache-linux-amd64-bin-<YYYYMMDD-HHMMSS>.tar.gz`. The file name carries the build timestamp, so repeated builds never overwrite an older package. It unpacks into a directory with the same name as the archive without `.tar.gz`, `polaris-go-agent-discovery-cache-linux-amd64-bin-<YYYYMMDD-HHMMSS>/`, so several packages can sit side by side on the cloud host; a custom `-o` archive name changes the directory name accordingly. The directory contains:

- `polaris-agent-discovery-cache`: the statically compiled Linux binary (`CGO_ENABLED=0`)
- `run-cloud.sh`, `pack-logs.sh`, `cleanup.sh`
- `README.md`, `README-zh.md`
- `PACKAGE-INFO.txt`: build time, git branch and commit, worktree state, target and entrypoint

The build script checks the ELF architecture and the archive integrity and prints a sha256 checksum. No token or access-bearing URL is written into the package. The target OS and CPU architecture must match the cloud host; `run-cloud.sh` fails immediately on a mismatch.

### Clean the dist directory

`dist/` holds every cloud package and the log archives written by `pack-logs.sh`; it is ignored by the root `.gitignore`. To remove the whole directory:

```bash
bash examples/agent-discovery-cache/build-cloud-package.sh --clean
```

`--clean` removes `examples/agent-discovery-cache/dist/` and exits without rebuilding, which is equivalent to `rm -rf examples/agent-discovery-cache/dist`. To remove only one kind of artifact, match the file name, for example only the log archives:

```bash
rm -f examples/agent-discovery-cache/dist/*-logs-*.tar.gz
```

The unpacked cloud bundle has no packaging script, and `pack-logs.sh` writes its archives to `dist/` there; delete that directory when the logs no longer need to be returned.

## Run on the cloud host

```bash
scp examples/agent-discovery-cache/dist/polaris-go-agent-discovery-cache-linux-amd64-bin-<timestamp>.tar.gz <user>@<cloud-host>:/tmp/
ssh <user>@<cloud-host>
cd /tmp
tar -xzf polaris-go-agent-discovery-cache-linux-amd64-bin-<timestamp>.tar.gz
cd polaris-go-agent-discovery-cache-linux-amd64-bin-<timestamp>
POLARIS_SERVER=polaris.example ./run-cloud.sh
```

`run-cloud.sh` options:

| Option | Purpose |
| --- | --- |
| `--run-id=id` | Run identifier, `<timestamp>-<pid>` by default |
| `--namespace=name` | Test namespace, `agent-cache-<run-id>` by default |
| `--log-dir=DIR` | Log root, `./.logs` by default |
| `--binary=PATH` | Verification binary, `polaris-agent-discovery-cache` next to the script by default |
| `--server=host` | Same as `POLARIS_SERVER` |
| `--keep` | Keep the process and remote fixtures after verification until `cleanup.sh` runs |

Every other argument goes to the verification binary unchanged, for example `-discover-address`, `-console-address` and `-timeout`. The runner refuses to reuse a run ID whose log directory already exists, so independent runs should use a new run ID.

Logs are written to `.logs/<run-id>/`:

- `verify.log`: program output
- `run-info.txt`: run ID, namespace, start time, server address, auth mode, binary and package information
- `sdk/`: Polaris SDK logs, where `sdk/network/polaris-network.log` records Discover requests and responses
- `polaris/backup/`: the LocalCache persistence directory. The example enables `consumer.localCache.persistEnable`, so a run writes `client_info*.json`, an empty `config/`, and the Agent catalog snapshot `svc#<namespace>#connector-sha256-…#agent_services.json` (the file name carries the namespace and the connector scope, never the token; the last snapshot written is the empty catalog). A restart with the same persist directory and connector settings restores the snapshot as unconfirmed: the first query still waits for the server to confirm or replace it, falls back to it only on a network error or timeout, clears it and deletes the backup on an authorization failure, and returns protocol or data errors instead of falling back. With `persistEnable=false` nothing is written or restored. Agent catalogs share `consumer.localCache.serviceExpireTime` (24h by default) with other cached resources: when unread for that long the entry leaves memory, its refresh task is deregistered and the backup file is deleted (memory eviction also happens with persistence disabled).

## Keep the process and fixtures (--keep)

By default the program removes its namespace and services as soon as it finishes and prints `PASS` only after that cleanup succeeds. With `--keep` it first completes every check (`VERIFIED`), recreates the two Agent services `agent-a` and `agent-b`, waits for the catalog to show `[agent-a agent-b]` again, then keeps the process and remote fixtures alive and returns:

```bash
POLARIS_SERVER=polaris.example ./run-cloud.sh --run-id=keep-01 --keep
# Local source runs work the same way: bash examples/agent-discovery-cache/verify.sh --run-id=keep-01 --keep
```

On success the runner prints `RETAINED run=<run-id> namespace=<namespace> pid=<pid>` and exits 0 while the verification process stays in the background with its SDKContext and resident Discover stream:

- The namespace and the services `ordinary-service`, `agent-a` and `agent-b` remain in Polaris.
- `polaris/backup/svc#<namespace>#<scope>#agent_services.json` now holds the non-empty snapshot with both Agents.
- The process id is stored in `.logs/<run-id>/process.pid`; logs stay in `.logs/<run-id>/verify.log`.
- Waiting for `RETAINED` times out after 120 seconds by default; override with `POLARIS_KEEP_TIMEOUT`.

A retained run is cleaned only by explicit commands:

```bash
# Stop the process only; remote services and namespace stay.
./cleanup.sh --run-id=keep-01 --stop-processes

# Print the process that would be stopped: no signal, no remote change.
./cleanup.sh --run-id=keep-01 --stop-processes --dry-run

# Stop the process and delete this run's services and namespace.
./cleanup.sh --run-id=keep-01 --delete-service --force --polaris-server "$POLARIS_SERVER"

# Print the plan only: neither the process nor remote resources change.
./cleanup.sh --run-id=keep-01 --delete-service --dry-run --polaris-server "$POLARIS_SERVER"
```

`cleanup.sh --run-id` reads the actual namespace from `.logs/<run-id>/run-info.txt` (so a custom `--namespace` works too) and checks the process command line before stopping the pid recorded in `process.pid`. A retained process handles SIGTERM by exiting without deleting remote resources. `--dry-run` only prints the plan and sends no signal. Without `--dry-run`, `--delete-service` stops the process first, then deletes the services and namespace. When `--log-dir` is used, pass it to `cleanup.sh` as well.

## Bring the logs back

```bash
./pack-logs.sh --run-id=cloud-verify-01
```

The archive is written as `dist/polaris-go-agent-discovery-cache-logs-<run-id>.tar.gz`, contains `.logs/<run-id>/` and `pack-info.txt`, and prints a sha256 checksum. Possibly credential-bearing files such as `env` and `.cloud-state` are excluded.

## Clean up an interrupted run

Normal exit, verification failure, SIGINT and SIGTERM all let the program remove the services and namespace it created. When the process was forcibly stopped, use the run ID from the logs to remove the remaining `agent-cache-<run-id>` resources:

```bash
./cleanup.sh --run-id=<run-id> --delete-service --dry-run \
  --polaris-server "$POLARIS_SERVER"

./cleanup.sh --run-id=<run-id> --delete-service --force \
  --polaris-server "$POLARIS_SERVER"
```

`--dry-run` only queries and prints the plan. Without `--force` the script asks for confirmation before deleting. It deletes a namespace only when the namespace comment and every service's `e2e.owner` and `e2e.run.id` belong to this example, and it refuses to delete a service that has registered instances. Pass `--polaris-http-port` or `--console-address` when the Console uses a non-default port. An already absent namespace returns success.

## Resource ownership

Each run uses its own namespace `agent-cache-<run-id>`, or `agent-cache-<uuid>` when `--namespace` is not passed. The namespace comment and the service metadata record `polaris-go-agent-discovery-cache` and the run's namespace, so cleanup never affects another run.

## Read the results

- The expected snapshots, in order, are `[agent-a]`, `[agent-a agent-b]`, `[agent-b]`, and `[]`. The runner reports each revision and observed wait. The final `PASS` requires all snapshots and fixture cleanup to succeed. Failures return a nonzero exit code and print a ready-to-run cleanup command on stderr.
- Filter `sdk/network/polaris-network.log` by the run's `agent-cache-…` namespace to inspect the request type, revisions, `DataNoChange`, request count and stream ID.
- The SDK schedules refresh every two seconds and reuses the resident stream. Observed catalog updates include the server's propagation time, SDK scheduling and network latency. The automated gRPC tests count request frames and exercise network failures and authorization revocation.
