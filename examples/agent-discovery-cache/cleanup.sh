#!/usr/bin/env bash
set -euo pipefail

bundle="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

# Ownership markers written by fixtures.go; keep the values in sync.
owner="polaris-go-agent-discovery-cache"
owner_key="e2e.owner"
run_key="e2e.run.id"

run_id=""
namespace=""
log_root=""
server="${POLARIS_SERVER:-}"
http_port=""
console=""
token="${POLARIS_CONSOLE_TOKEN:-${POLARIS_TOKEN:-}}"
delete=false
dry_run=false
force=false
stop_processes=false

usage() {
    cat <<'EOF'
Usage: ./cleanup.sh [options]
  --run-id ID                target namespace agent-cache-<ID>, or the namespace recorded in <log-dir>/<ID>/run-info.txt
  --namespace NAME           target this agent-cache-* namespace instead
  --log-dir DIR              log root holding <run-id>/process.pid (default ./.logs)
  --stop-processes           stop the retained --keep process only; keep remote resources
                             (with --dry-run only prints the target process)
  --polaris-server HOST      required with --delete-service, or POLARIS_SERVER
  --polaris-http-port PORT   Console HTTP port, overrides POLARIS_HTTP_PORT and the default 8090
  --console-address URL      Console base URL, overrides POLARIS_CONSOLE_ADDRESS and host/port
  --delete-service           stop a retained process (with --run-id) and delete remote resources
  --dry-run                  query and print the planned cleanup; changes neither the process nor remote resources
  -f, --force                apply without prompting
  -h, --help                 Show this help

A normal run removes its own fixtures on exit. A run started with --keep keeps
the process and the namespace (ordinary-service, agent-a, agent-b) until an
explicit command: --stop-processes stops only the process, while
--delete-service stops the process recorded in <log-dir>/<run-id>/process.pid
and deletes the namespace and its services. For a run whose process was killed,
--delete-service removes the leftover fixtures. The script deletes a namespace
only when its comment and every service carry this example's ownership markers,
and refuses to touch services with instances. The Console token is read from
POLARIS_CONSOLE_TOKEN or POLARIS_TOKEN and is never accepted as an argument.

When --polaris-server or POLARIS_SERVER is set it is authoritative: inherited
POLARIS_CONSOLE_ADDRESS and POLARIS_HTTP_PORT variables are ignored with a
notice. Use --console-address or --polaris-http-port to point Console elsewhere.
EOF
}

usage_error() {
    printf '[cleanup] %s\n' "$*" >&2
    usage >&2
    exit 2
}

die() {
    printf '[cleanup] FAIL: %s\n' "$*" >&2
    exit 1
}

console_get() {
    local path="$1"
    shift
    local args=(-sS --max-time 20 -G)
    if [[ -n "${token}" ]]; then
        args+=(-H "X-Polaris-Token: ${token}")
    fi
    while (($# > 0)); do
        args+=(--data-urlencode "$1")
        shift
    done
    curl "${args[@]}" "${console}${path}"
}

console_post() {
    local path="$1" payload="$2"
    local args=(-sS --max-time 20 -X POST -H "Content-Type: application/json")
    if [[ -n "${token}" ]]; then
        args+=(-H "X-Polaris-Token: ${token}")
    fi
    curl "${args[@]}" -d "${payload}" "${console}${path}"
}

namespace_count() {
    local response
    response="$(console_get /naming/v1/namespaces "name=${namespace}")" ||
        die "query namespace ${namespace} failed"
    jq -e '.code == 200000' >/dev/null 2>&1 <<<"${response}" ||
        die "query namespace ${namespace} failed: ${response}"
    jq --arg ns "${namespace}" '[.namespaces[]? | select(.name == $ns)] | length' <<<"${response}"
}

namespace_comment() {
    local response
    response="$(console_get /naming/v1/namespaces "name=${namespace}")" ||
        die "query namespace ${namespace} failed"
    jq -e '.code == 200000' >/dev/null 2>&1 <<<"${response}" ||
        die "query namespace ${namespace} failed: ${response}"
    jq -r --arg ns "${namespace}" '[.namespaces[]? | select(.name == $ns)][0].comment // ""' <<<"${response}"
}

pid_file_path() {
    printf '%s/%s/process.pid' "${log_root}" "${run_id}"
}

# retained_pid prints the live pid of a --keep run when it still belongs to this namespace.
retained_pid() {
    [[ -n "${run_id}" ]] || return 0
    local pid_file pid cmdline
    pid_file="$(pid_file_path)"
    [[ -f "${pid_file}" ]] || return 0
    pid="$(tr -d '[:space:]' < "${pid_file}")"
    [[ "${pid}" =~ ^[0-9]+$ ]] || return 0
    kill -0 "${pid}" 2>/dev/null || return 0
    cmdline="$(ps -ww -p "${pid}" -o args= 2>/dev/null || true)"
    case "${cmdline}" in
        *polaris-agent-discovery-cache*"-namespace ${namespace}"*)
            printf '%s' "${pid}" ;;
    esac
}

stop_retained_process() {
    [[ -n "${run_id}" ]] || return 0
    local pid_file pid attempt
    pid_file="$(pid_file_path)"
    pid="$(retained_pid)"
    if [[ -z "${pid}" ]]; then
        if [[ -f "${pid_file}" ]]; then
            echo "no live retained process for run ${run_id}; stale pid record removed"
            rm -f -- "${pid_file}"
        fi
        rm -f -- "${log_root}/${run_id}/env"
        return 0
    fi
    echo "stopping retained process: pid=${pid} run=${run_id}"
    if [[ "$(uname -s)" == "Darwin" ]] && command -v launchctl >/dev/null 2>&1; then
        # Remove the launchd job first so launchd does not respawn the process while we stop it.
        launchctl remove "com.polaris.agent-discovery-cache.keep.${run_id}" >/dev/null 2>&1 || true
    fi
    kill -TERM "${pid}" 2>/dev/null || true
    for attempt in $(seq 1 40); do
        if ! kill -0 "${pid}" 2>/dev/null; then
            break
        fi
        sleep 0.25
    done
    if kill -0 "${pid}" 2>/dev/null; then
        echo "force-stopping retained process: pid=${pid}" >&2
        kill -KILL "${pid}" 2>/dev/null || true
        sleep 0.2
    fi
    rm -f -- "${pid_file}" "${log_root}/${run_id}/env"
    echo "stopped retained process: pid=${pid}"
}

while (($# > 0)); do
    case "$1" in
        --run-id=*) run_id="${1#*=}"; shift ;;
        --run-id) (($# >= 2)) || usage_error "$1 requires a value"; run_id="$2"; shift 2 ;;
        --namespace=*) namespace="${1#*=}"; shift ;;
        --namespace) (($# >= 2)) || usage_error "$1 requires a value"; namespace="$2"; shift 2 ;;
        --log-dir=*) log_root="${1#*=}"; shift ;;
        --log-dir) (($# >= 2)) || usage_error "$1 requires a value"; log_root="$2"; shift 2 ;;
        --polaris-server=*) server="${1#*=}"; shift ;;
        --polaris-server) (($# >= 2)) || usage_error "$1 requires a value"; server="$2"; shift 2 ;;
        --polaris-http-port=*) http_port="${1#*=}"; shift ;;
        --polaris-http-port) (($# >= 2)) || usage_error "$1 requires a value"; http_port="$2"; shift 2 ;;
        --console-address=*) console="${1#*=}"; shift ;;
        --console-address) (($# >= 2)) || usage_error "$1 requires a value"; console="$2"; shift 2 ;;
        --delete-service) delete=true; shift ;;
        --stop-processes) stop_processes=true; shift ;;
        --dry-run) dry_run=true; shift ;;
        -f|--force) force=true; shift ;;
        -h|--help) usage; exit 0 ;;
        *) usage_error "unknown option: $1" ;;
    esac
done

[[ -n "${log_root}" ]] || log_root="${bundle}/.logs"
if [[ -d "${log_root}" ]]; then
    log_root="$(cd -- "${log_root}" && pwd)"
fi

if [[ -n "${run_id}" && -n "${namespace}" ]]; then
    usage_error "--run-id and --namespace are mutually exclusive"
fi
if [[ -n "${run_id}" ]]; then
    [[ "${run_id}" =~ ^[A-Za-z0-9._-]{1,64}$ ]] || usage_error "invalid run ID: ${run_id}"
    recorded_namespace=""
    if [[ -f "${log_root}/${run_id}/run-info.txt" ]]; then
        recorded_namespace="$(awk -F= '$1 == "namespace" {print $2; exit}' "${log_root}/${run_id}/run-info.txt")"
    fi
    if [[ -n "${recorded_namespace}" && "${recorded_namespace}" =~ ^agent-cache-[A-Za-z0-9._-]{1,96}$ ]]; then
        namespace="${recorded_namespace}"
    else
        namespace="agent-cache-${run_id}"
    fi
fi
[[ -n "${namespace}" ]] || usage_error "--run-id or --namespace is required"
[[ "${namespace}" =~ ^agent-cache-[A-Za-z0-9._-]{1,96}$ ]] || usage_error "invalid namespace: ${namespace}"

if [[ "${stop_processes}" == "true" && -z "${run_id}" ]]; then
    usage_error "--stop-processes requires --run-id"
fi
if [[ "${delete}" != "true" && "${stop_processes}" != "true" ]]; then
    printf 'namespace=%s delete-service=false stop-processes=false\n' "${namespace}"
    echo "no remote resources requested; add --delete-service to remove the namespace and its services, or --stop-processes to stop a retained --keep process"
    exit 0
fi
if [[ "${stop_processes}" == "true" && "${delete}" != "true" ]]; then
    if [[ "${dry_run}" == "true" ]]; then
        retained="$(retained_pid)"
        if [[ -n "${retained}" ]]; then
            echo "retained-process: pid=${retained} run=${run_id}"
        else
            echo "no live retained process for run ${run_id}"
        fi
        echo "dry-run: nothing changed"
        exit 0
    fi
    stop_retained_process
    exit 0
fi

# POLARIS_SERVER / --polaris-server is authoritative: Console address variables
# inherited from the shell must not silently redirect cleanup to another host.
ignored_address_env=""
if [[ -z "${console}" ]]; then
    if [[ -n "${server}" ]]; then
        if [[ -n "${POLARIS_CONSOLE_ADDRESS:-}" ]]; then
            ignored_address_env+="POLARIS_CONSOLE_ADDRESS=${POLARIS_CONSOLE_ADDRESS};"
        fi
        if [[ -z "${http_port}" && -n "${POLARIS_HTTP_PORT:-}" ]]; then
            ignored_address_env+="POLARIS_HTTP_PORT=${POLARIS_HTTP_PORT};"
        fi
        ignored_address_env="${ignored_address_env%;}"
        http_port="${http_port:-8090}"
    else
        console="${POLARIS_CONSOLE_ADDRESS:-}"
        http_port="${http_port:-${POLARIS_HTTP_PORT:-8090}}"
    fi
fi

if [[ -z "${console}" ]]; then
    [[ -n "${server}" ]] || usage_error "--delete-service requires --polaris-server or POLARIS_SERVER"
    [[ "${server}" != *://* && "${server}" != *:* ]] ||
        usage_error "server must be a host or IP without scheme and port"
    [[ "${http_port}" =~ ^[0-9]+$ ]] && ((http_port >= 1 && http_port <= 65535)) ||
        usage_error "invalid Console HTTP port: ${http_port}"
    console="http://${server}:${http_port}"
fi
[[ "${console}" =~ ^https?://[^/?#]+/?$ ]] || usage_error "invalid Console address: ${console}"
console="${console%/}"
if [[ -n "${ignored_address_env}" ]]; then
    printf '[cleanup] POLARIS_SERVER=%s is authoritative; ignoring inherited %s\n' \
        "${server}" "${ignored_address_env}" >&2
fi
command -v curl >/dev/null 2>&1 || die "curl is required for remote cleanup"
command -v jq >/dev/null 2>&1 || die "jq is required for remote cleanup"

if [[ "$(namespace_count)" == "0" ]]; then
    if [[ "${dry_run}" != "true" ]]; then
        stop_retained_process
    fi
    echo "namespace already absent: ${namespace}"
    exit 0
fi
namespace_comment="$(namespace_comment)"
[[ "${namespace_comment}" == "${owner}" ]] ||
    die "refuse to clean namespace ${namespace}: comment is '${namespace_comment}', expected '${owner}'"

service_response="$(console_get /naming/v1/services "namespace=${namespace}")" ||
    die "query services in ${namespace} failed"
jq -e '.code == 200000' >/dev/null 2>&1 <<<"${service_response}" ||
    die "query services in ${namespace} failed: ${service_response}"
unowned="$(jq -r \
    --arg owner "${owner}" --arg owner_key "${owner_key}" \
    --arg run_key "${run_key}" --arg run "${namespace}" '
    .services[]?
    | select((.metadata[$owner_key] // "") != $owner or (.metadata[$run_key] // "") != $run)
    | .name' <<<"${service_response}")"
if [[ -n "${unowned}" ]]; then
    die "refuse to clean namespace ${namespace}: services without this run's ownership markers: $(tr '\n' ' ' <<<"${unowned}")"
fi

services=()
while IFS= read -r name; do
    [[ -n "${name}" ]] && services+=("${name}")
done < <(jq -r '.services[]?.name' <<<"${service_response}")

for name in ${services[@]+"${services[@]}"}; do
    instance_response="$(console_get /naming/v1/instances "namespace=${namespace}" "service=${name}")" ||
        die "query instances of ${namespace}/${name} failed"
    jq -e '.code == 200000' >/dev/null 2>&1 <<<"${instance_response}" ||
        die "query instances of ${namespace}/${name} failed: ${instance_response}"
    instance_count="$(jq '[.instances[]?] | length' <<<"${instance_response}")"
    [[ "${instance_count}" == "0" ]] ||
        die "refuse to delete service ${namespace}/${name}: ${instance_count} instances are registered"
done

retained="$(retained_pid)"
if [[ -n "${retained}" ]]; then
    echo "retained-process: pid=${retained} run=${run_id}"
fi
printf 'cleanup namespace=%s services=%s delete-service=true dry-run=%s\n' \
    "${namespace}" "${#services[@]}" "${dry_run}"
for name in ${services[@]+"${services[@]}"}; do
    echo "service: ${namespace}/${name}"
done
echo "namespace: ${namespace}"
if [[ "${dry_run}" == "true" ]]; then
    echo "dry-run: nothing changed"
    exit 0
fi
if [[ "${force}" != "true" ]]; then
    answer=""
    if ! read -r -p "Apply cleanup? [y/N] " answer; then
        answer=""
    fi
    if [[ "${answer}" != "y" && "${answer}" != "Y" ]]; then
        echo "cleanup cancelled; use --force for noninteractive cleanup"
        exit 0
    fi
fi

stop_retained_process

for name in ${services[@]+"${services[@]}"}; do
    payload="$(jq -cn --arg ns "${namespace}" --arg name "${name}" '[{namespace: $ns, name: $name}]')"
    attempt=0
    while true; do
        response="$(console_post /naming/v1/services/delete "${payload}")" ||
            die "delete service ${namespace}/${name} failed: transport error"
        if jq -e '.code == 200000 or .code == 200002 or .code == 400202' >/dev/null 2>&1 <<<"${response}"; then
            echo "deleted service: ${namespace}/${name}"
            break
        fi
        ((++attempt < 10)) || die "delete service ${namespace}/${name} failed: ${response}"
        sleep 0.5
    done
done

payload="$(jq -cn --arg ns "${namespace}" '[{name: $ns}]')"
response="$(console_post /naming/v1/namespaces/delete "${payload}")" ||
    die "delete namespace ${namespace} failed: transport error"
jq -e '.code == 200000 or .code == 400202' >/dev/null 2>&1 <<<"${response}" ||
    die "delete namespace ${namespace} failed: ${response}"
[[ "$(namespace_count)" == "0" ]] || die "namespace ${namespace} still exists after deletion"
echo "deleted namespace: ${namespace}"
