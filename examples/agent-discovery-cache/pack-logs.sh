#!/usr/bin/env bash
set -euo pipefail

bundle="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
run_id=""
log_root=""
output=""

usage() {
    cat <<'EOF'
Usage: ./pack-logs.sh [options]
  --run-id ID       Run ID used by run-cloud.sh
  --log-dir DIR     Log root (default ./.logs)
  --output FILE     Output .tar.gz path
  -h, --help        Show this help

The archive contains <log-dir>/<run-id>/ (verify.log, run-info.txt and the SDK
logs) plus pack-info.txt. Secret-bearing files such as env and .cloud-state
are excluded.
EOF
}

die() {
    printf '[logs] FAIL: %s\n' "$*" >&2
    exit 1
}

is_sensitive_path() {
    case "$1" in
        env|*/env|.cloud-state|*/.cloud-state|.DS_Store|*/.DS_Store)
            return 0
            ;;
    esac
    return 1
}

while (($# > 0)); do
    case "$1" in
        --run-id=*) run_id="${1#*=}"; shift ;;
        --run-id) (($# >= 2)) || die "$1 requires an ID"; run_id="$2"; shift 2 ;;
        --log-dir=*) log_root="${1#*=}"; shift ;;
        --log-dir) (($# >= 2)) || die "$1 requires a directory"; log_root="$2"; shift 2 ;;
        --output=*) output="${1#*=}"; shift ;;
        --output) (($# >= 2)) || die "$1 requires a file"; output="$2"; shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) die "unknown option: $1" ;;
    esac
done

[[ -n "${run_id}" ]] || die "--run-id is required"
[[ "${run_id}" =~ ^[A-Za-z0-9._-]{1,64}$ ]] || die "invalid run ID: ${run_id}"
[[ -n "${log_root}" ]] || log_root="${bundle}/.logs"
run_dir="${log_root}/${run_id}"
[[ -d "${run_dir}" ]] || die "no logs found for run ID ${run_id}: ${run_dir}"
run_dir="$(cd -- "${run_dir}" && pwd)"

[[ -n "${output}" ]] || output="${bundle}/dist/polaris-go-agent-discovery-cache-logs-${run_id}.tar.gz"
output_dir="$(dirname -- "${output}")"
mkdir -p -- "${output_dir}"
output_dir="$(cd -- "${output_dir}" && pwd)"
output="${output_dir}/$(basename -- "${output}")"
[[ "${output}" == *.tar.gz ]] || die "output must end with .tar.gz"
command -v tar >/dev/null 2>&1 || die "tar is required"

stage="$(mktemp -d "${TMPDIR:-/tmp}/polaris-go-agent-discovery-cache-logs.XXXXXX")"
trap 'rm -rf -- "${stage}"' EXIT

mkdir -p "${stage}/logs/${run_id}"
while IFS= read -r -d '' file; do
    relative="${file#"${run_dir}"/}"
    is_sensitive_path "${relative}" && continue
    mkdir -p -- "${stage}/logs/${run_id}/$(dirname -- "${relative}")"
    cp -p "${file}" "${stage}/logs/${run_id}/${relative}"
done < <(find "${run_dir}" -type f -print0)

{
    printf 'run_id=%s\n' "${run_id}"
    printf 'packed_at=%s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')"
    printf 'source=%s\n' "${run_dir}"
    printf 'hostname=%s\n' "$(hostname 2>/dev/null || true)"
    printf 'uname=%s\n' "$(uname -a 2>/dev/null || true)"
} > "${stage}/pack-info.txt"

(
    cd "${stage}"
    COPYFILE_DISABLE=1 tar -czf "${output}" logs pack-info.txt
)
if tar -tzf "${output}" | grep -Eq '(^|/)(env|\.cloud-state)$'; then
    rm -f "${output}"
    die "refusing to package secret-bearing files"
fi

if command -v sha256sum >/dev/null 2>&1; then
    checksum="$(sha256sum "${output}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
    checksum="$(shasum -a 256 "${output}" | awk '{print $1}')"
else
    checksum=""
fi

printf '[logs] output: %s\n' "${output}"
if [[ -n "${checksum}" ]]; then
    printf '[logs] sha256: %s\n' "${checksum}"
fi
