#!/usr/bin/env bash
set -euo pipefail

bundle="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
run_id=""
namespace=""
log_root=""
binary=""
server="${POLARIS_SERVER:-}"
binary_args=()
keep=false

usage() {
    cat <<'EOF'
Usage: POLARIS_SERVER=host ./run-cloud.sh [options] [binary flags]

Options:
  --run-id ID        Run identifier (default: <timestamp>-<pid>)
  --namespace NAME   Test namespace (default: agent-cache-<run-id>)
  --log-dir DIR      Log root (default: ./.logs)
  --binary PATH      Verification binary (default: ./polaris-agent-discovery-cache)
  --server HOST      Polaris host, same as POLARIS_SERVER
  --keep             After verification keep the process and remote fixtures;
                     stop and clean them with cleanup.sh --run-id
  -h, --help         Show this help

Other arguments go to the verification binary, for example
-discover-address host:port, -console-address http://host:port and -timeout 30s.
Tokens are read only from POLARIS_TOKEN and are never accepted as arguments.

When --server or POLARIS_SERVER is set it is authoritative: Discovery uses
host:8091 and Console uses http://host:8090, and inherited POLARIS_SERVER_ADDRESS
or POLARIS_CONSOLE_ADDRESS variables are ignored with a notice. Pass
-discover-address or -console-address explicitly to point either endpoint elsewhere.
EOF
}

die() {
    printf '[agent-discovery-cache] FAIL: %s\n' "$*" >&2
    exit 2
}

host_target() {
    local os arch
    os="$(uname -s | tr '[:upper:]' '[:lower:]')"
    arch="$(uname -m)"
    case "${arch}" in
        x86_64|amd64) arch="amd64" ;;
        arm64|aarch64) arch="arm64" ;;
    esac
    printf '%s/%s' "${os}" "${arch}"
}

while (($# > 0)); do
    case "$1" in
        --run-id=*) run_id="${1#*=}"; shift ;;
        --run-id) (($# >= 2)) || die "$1 requires a value"; run_id="$2"; shift 2 ;;
        --namespace=*) namespace="${1#*=}"; shift ;;
        --namespace) (($# >= 2)) || die "$1 requires a value"; namespace="$2"; shift 2 ;;
        --log-dir=*) log_root="${1#*=}"; shift ;;
        --log-dir) (($# >= 2)) || die "$1 requires a value"; log_root="$2"; shift 2 ;;
        --binary=*) binary="${1#*=}"; shift ;;
        --binary) (($# >= 2)) || die "$1 requires a value"; binary="$2"; shift 2 ;;
        --server=*) server="${1#*=}"; shift ;;
        --server) (($# >= 2)) || die "$1 requires a value"; server="$2"; shift 2 ;;
        --keep) keep=true; shift ;;
        -h|--help) usage; exit 0 ;;
        -namespace|-namespace=*|-sdk-log-dir|-sdk-log-dir=*)
            die "$1 is managed by run-cloud.sh; use --namespace or --log-dir"
            ;;
        *) binary_args+=("$1"); shift ;;
    esac
done

[[ -n "${run_id}" ]] || run_id="$(date '+%Y%m%d-%H%M%S')-$$"
[[ "${run_id}" =~ ^[A-Za-z0-9._-]{1,64}$ ]] || die "invalid run ID: ${run_id}"
[[ -n "${namespace}" ]] || namespace="agent-cache-${run_id}"
[[ "${namespace}" =~ ^agent-cache-[A-Za-z0-9._-]{1,96}$ ]] || die "invalid namespace: ${namespace}"

discover_address=""
console_address=""
previous=""
for arg in ${binary_args[@]+"${binary_args[@]}"}; do
    case "${previous}" in
        -discover-address|--discover-address) discover_address="${arg}" ;;
        -console-address|--console-address) console_address="${arg}" ;;
    esac
    case "${arg}" in
        -discover-address=*|--discover-address=*) discover_address="${arg#*=}" ;;
        -console-address=*|--console-address=*) console_address="${arg#*=}" ;;
    esac
    previous="${arg}"
done

# POLARIS_SERVER / --server is authoritative: address variables inherited from
# the shell must not silently redirect Discovery or Console to another host.
ignored_address_env=""
if [[ -n "${server}" ]]; then
    if [[ -z "${discover_address}" && -n "${POLARIS_SERVER_ADDRESS:-}" ]]; then
        ignored_address_env+="POLARIS_SERVER_ADDRESS=${POLARIS_SERVER_ADDRESS} "
    fi
    if [[ -z "${console_address}" && -n "${POLARIS_CONSOLE_ADDRESS:-}" ]]; then
        ignored_address_env+="POLARIS_CONSOLE_ADDRESS=${POLARIS_CONSOLE_ADDRESS} "
    fi
    ignored_address_env="${ignored_address_env% }"
fi

if [[ -z "${binary}" ]]; then
    binary="${bundle}/polaris-agent-discovery-cache"
fi
[[ -x "${binary}" ]] || die "verification binary not found or not executable: ${binary} (unpack the archive from build-cloud-package.sh)"
binary="$(cd -- "$(dirname -- "${binary}")" && pwd)/$(basename -- "${binary}")"

package_info="${bundle}/PACKAGE-INFO.txt"
if [[ -f "${package_info}" ]]; then
    package_target="$(awk -F= '$1 == "target" {print $2}' "${package_info}")"
    if [[ -n "${package_target}" && "${package_target}" != "$(host_target)" ]]; then
        die "binary package target is ${package_target}, current host is $(host_target)"
    fi
fi

[[ -n "${log_root}" ]] || log_root="${bundle}/.logs"
mkdir -p -- "${log_root}"
log_root="$(cd -- "${log_root}" && pwd)"
run_dir="${log_root}/${run_id}"
[[ ! -e "${run_dir}" ]] || die "log directory already exists: ${run_dir}; use another --run-id"
mkdir -p -- "${run_dir}"

auth_mode="disabled"
if [[ -n "${POLARIS_TOKEN:-}" ]]; then
    auth_mode="configured"
fi
mode="run"
if [[ "${keep}" == "true" ]]; then
    mode="keep"
fi
{
    printf 'run_id=%s\n' "${run_id}"
    printf 'namespace=%s\n' "${namespace}"
    printf 'mode=%s\n' "${mode}"
    printf 'started_at=%s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')"
    printf 'server=%s\n' "${server:-unset}"
    printf 'discover=%s\n' "${discover_address:-unset}"
    printf 'console=%s\n' "${console_address:-unset}"
    printf 'ignored_address_env=%s\n' "${ignored_address_env:-none}"
    printf 'auth=%s\n' "${auth_mode}"
    printf 'host=%s\n' "$(host_target)"
    printf 'binary=%s\n' "${binary}"
    printf 'args=%s\n' "${binary_args[*]:-}"
    if [[ -f "${package_info}" ]]; then
        sed 's/^/package_/' "${package_info}"
    fi
} > "${run_dir}/run-info.txt"

if [[ -n "${server}" ]]; then
    export POLARIS_SERVER="${server}"
fi
printf '[agent-discovery-cache] run=%s namespace=%s server=%s auth=%s\n' \
    "${run_id}" "${namespace}" "${server:-unset}" "${auth_mode}"
if [[ -n "${ignored_address_env}" ]]; then
    printf '[agent-discovery-cache] POLARIS_SERVER=%s is authoritative; ignoring inherited %s (use -discover-address or -console-address to override)\n' \
        "${server}" "${ignored_address_env}"
fi
printf '[agent-discovery-cache] logs: %s\n' "${run_dir}"

if [[ "${keep}" == "true" ]]; then
    log_file="${run_dir}/verify.log"
    pid_file="${run_dir}/process.pid"
    keep_timeout="${POLARIS_KEEP_TIMEOUT:-120}"
    [[ "${keep_timeout}" =~ ^[0-9]+$ ]] && ((keep_timeout > 0)) ||
        die "invalid POLARIS_KEEP_TIMEOUT: ${keep_timeout}"
    keep_label=""
    proc=""
    cleanup_keep_launcher() {
        if [[ -n "${keep_label}" ]] && command -v launchctl >/dev/null 2>&1; then
            launchctl remove "${keep_label}" >/dev/null 2>&1 || true
        fi
        if [[ -n "${proc}" ]] && kill -0 "${proc}" 2>/dev/null; then
            kill -TERM "${proc}" 2>/dev/null || true
            sleep 1
            kill -KILL "${proc}" 2>/dev/null || true
        fi
        rm -f -- "${run_dir}/env"
    }
    if [[ "$(uname -s)" == "Darwin" ]] && command -v launchctl >/dev/null 2>&1; then
        # launchd jobs do not inherit this shell's environment; pass it through a private
        # file that pack-logs.sh excludes by name and that is removed once the run is retained.
        if ! (
            umask 077
            {
                if [[ -n "${POLARIS_TOKEN:-}" ]]; then
                    printf 'export POLARIS_TOKEN=%q\n' "${POLARIS_TOKEN}"
                fi
                if [[ -n "${server}" ]]; then
                    printf 'export POLARIS_SERVER=%q\n' "${server}"
                else
                    for var in POLARIS_SERVER_ADDRESS POLARIS_CONSOLE_ADDRESS; do
                        eval "val=\${${var}:-}"
                        if [[ -n "${val}" ]]; then
                            printf 'export %s=%q\n' "${var}" "${val}"
                        fi
                    done
                fi
            } > "${run_dir}/env"
            chmod 600 "${run_dir}/env"
        ); then
            rm -f -- "${run_dir}/env"
            die "failed to create private env file ${run_dir}/env"
        fi
        env_mode="$(stat -c '%a' "${run_dir}/env" 2>/dev/null || stat -f '%Lp' "${run_dir}/env" 2>/dev/null || true)"
        if [[ "${env_mode}" != "600" ]]; then
            rm -f -- "${run_dir}/env"
            die "env file mode is ${env_mode:-unknown}, expected 600"
        fi
        quoted_env="$(printf '%q' "${run_dir}/env")"
        quoted_run_dir="$(printf '%q' "${run_dir}")"
        quoted_binary="$(printf '%q' "${binary}")"
        quoted_ns="$(printf '%q' "${namespace}")"
        quoted_sdk="$(printf '%q' "${run_dir}/sdk")"
        quoted_log="$(printf '%q' "${log_file}")"
        keep_extra=""
        for arg in ${binary_args[@]+"${binary_args[@]}"}; do
            keep_extra+=" $(printf '%q' "${arg}")"
        done
        keep_command="set -a; . ${quoted_env}; set +a; cd ${quoted_run_dir}; exec ${quoted_binary} -keep -namespace ${quoted_ns} -sdk-log-dir ${quoted_sdk}${keep_extra} > ${quoted_log} 2>&1"
        keep_label="com.polaris.agent-discovery-cache.keep.${run_id}"
        launchctl remove "${keep_label}" >/dev/null 2>&1 || true
        if ! launchctl submit -l "${keep_label}" -- /bin/bash -lc "${keep_command}" >/dev/null 2>&1; then
            rm -f -- "${run_dir}/env"
            die "launchctl submit failed for retained process"
        fi
        for attempt in $(seq 1 40); do
            proc="$(launchctl list 2>/dev/null | awk -v label="${keep_label}" '$3 == label {print $1}' || true)"
            [[ -n "${proc}" && "${proc}" != "-" ]] && break
            sleep 0.25
        done
        if [[ -z "${proc}" || "${proc}" == "-" ]]; then
            cleanup_keep_launcher
            die "retained process did not start"
        fi
    else
        (
            cd -- "${run_dir}"
            if [[ -n "${server}" ]]; then
                unset POLARIS_SERVER_ADDRESS POLARIS_CONSOLE_ADDRESS
            fi
            exec nohup "${binary}" -keep -namespace "${namespace}" -sdk-log-dir "${run_dir}/sdk" \
                ${binary_args[@]+"${binary_args[@]}"}
        ) </dev/null > "${log_file}" 2>&1 &
        proc=$!
    fi

    deadline=$((SECONDS + keep_timeout))
    retained=false
    while true; do
        if grep -Fq "RETAINED namespace=${namespace}" "${log_file}" 2>/dev/null; then
            retained=true
            break
        fi
        if ! kill -0 "${proc}" 2>/dev/null; then
            break
        fi
        if ((SECONDS >= deadline)); then
            break
        fi
        sleep 0.2
    done

    if [[ "${retained}" == "true" ]]; then
        retained_pid="$(sed -n 's/.*RETAINED namespace=.* pid=\([0-9][0-9]*\).*/\1/p' "${log_file}" | tail -n 1)"
        [[ "${retained_pid}" =~ ^[0-9]+$ ]] || retained_pid="${proc}"
        printf '%s\n' "${retained_pid}" > "${pid_file}"
        rm -f -- "${run_dir}/env"
        cat -- "${log_file}"
        stop_cmd="${bundle}/cleanup.sh --run-id=${run_id} --stop-processes"
        delete_cmd="${bundle}/cleanup.sh --run-id=${run_id} --delete-service --force"
        if [[ -n "${server}" ]]; then
            delete_cmd+=" --polaris-server=${server}"
        fi
        if [[ -n "${console_address}" ]]; then
            delete_cmd+=" --console-address=${console_address}"
        fi
        if [[ "${log_root}" != "${bundle}/.logs" ]]; then
            stop_cmd+=" --log-dir=${log_root}"
            delete_cmd+=" --log-dir=${log_root}"
        fi
        printf '[agent-discovery-cache] RETAINED run=%s namespace=%s pid=%s\n' "${run_id}" "${namespace}" "${retained_pid}"
        printf '[agent-discovery-cache] log: %s\n' "${log_file}"
        printf '[agent-discovery-cache] stop process only: %s\n' "${stop_cmd}"
        printf '[agent-discovery-cache] stop process and delete remote fixtures: %s\n' "${delete_cmd}"
        exit 0
    fi

    cleanup_keep_launcher
    rm -f -- "${pid_file}"
    timed_out=false
    if [[ "$(uname -s)" != "Darwin" ]] && [[ -n "${proc}" ]] && kill -0 "${proc}" 2>/dev/null; then
        timed_out=true
    fi
    status=0
    if [[ "$(uname -s)" != "Darwin" ]] && [[ -n "${proc}" ]]; then
        wait "${proc}" 2>/dev/null || status=$?
    fi
    if [[ "${timed_out}" == "true" ]]; then
        printf '[agent-discovery-cache] FAIL: timed out after %ss waiting for RETAINED\n' "${keep_timeout}" >&2
        status=1
    fi
    printf '[agent-discovery-cache] log: %s\n' "${log_file}" >&2
    tail -n 20 "${log_file}" >&2 || true
    cleanup_hint="${bundle}/cleanup.sh --run-id=${run_id} --delete-service --force"
    if [[ -n "${server}" ]]; then
        cleanup_hint+=" --polaris-server=${server}"
    fi
    if [[ -n "${console_address}" ]]; then
        cleanup_hint+=" --console-address=${console_address}"
    fi
    if [[ "${log_root}" != "${bundle}/.logs" ]]; then
        cleanup_hint+=" --log-dir=${log_root}"
    fi
    printf '[agent-discovery-cache] remove leftover fixtures: %s\n' "${cleanup_hint}" >&2
    ((status == 0)) && status=1
    exit "${status}"
fi

set +e
(
    cd -- "${run_dir}"
    if [[ -n "${server}" ]]; then
        unset POLARIS_SERVER_ADDRESS POLARIS_CONSOLE_ADDRESS
    fi
    "${binary}" -namespace "${namespace}" -sdk-log-dir "${run_dir}/sdk" \
        ${binary_args[@]+"${binary_args[@]}"}
) 2>&1 | tee "${run_dir}/verify.log"
status="${PIPESTATUS[0]}"
set -e

printf '[agent-discovery-cache] log: %s\n' "${run_dir}/verify.log" >&2
if ((status != 0)); then
    cleanup_hint="${bundle}/cleanup.sh --run-id=${run_id} --delete-service --force"
    if [[ -n "${server}" ]]; then
        cleanup_hint+=" --polaris-server=${server}"
    fi
    if [[ -n "${console_address}" ]]; then
        cleanup_hint+=" --console-address=${console_address}"
    fi
    printf '[agent-discovery-cache] remove leftover fixtures: %s\n' "${cleanup_hint}" >&2
fi
exit "${status}"
