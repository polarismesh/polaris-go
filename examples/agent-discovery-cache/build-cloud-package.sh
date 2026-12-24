#!/usr/bin/env bash
set -euo pipefail

example_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "${example_dir}/../.." && pwd)"
dist_dir="${example_dir}/dist"
bundle_name="polaris-go-agent-discovery-cache"
binary_name="polaris-agent-discovery-cache"
target="linux/${GOARCH:-amd64}"
output=""
go_bin="${GO_BIN:-go}"

usage() {
    cat <<'EOF'
Usage: ./build-cloud-package.sh [options]
  -o, --output PATH   Output archive path
      --target OS/ARCH
                      Binary target (default: linux/amd64)
      --clean         Remove the dist directory and exit
  -h, --help          Show this help

By default the archive is written to dist as
polaris-go-agent-discovery-cache-<os>-<arch>-bin-<YYYYMMDD-HHMMSS>.tar.gz.
It unpacks into a directory with the same name as the archive without .tar.gz,
so several unpacked packages can stay side by side.
The package contains the static binary, the cloud scripts and both guides, so
the cloud host does not need Go. No token or access-bearing URL is written.
EOF
}

die() {
    printf '[package] FAIL: %s\n' "$*" >&2
    exit 1
}

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    fi
}

while (($# > 0)); do
    case "$1" in
        -o|--output) (($# >= 2)) || die "$1 requires a path"; output="$2"; shift 2 ;;
        --output=*) output="${1#*=}"; shift ;;
        --target) (($# >= 2)) || die "$1 requires OS/ARCH"; target="$2"; shift 2 ;;
        --target=*) target="${1#*=}"; shift ;;
        --clean)
            rm -rf -- "${dist_dir}"
            printf '[package] removed %s\n' "${dist_dir}"
            exit 0
            ;;
        -h|--help) usage; exit 0 ;;
        *) die "unknown option: $1" ;;
    esac
done

[[ "${target}" =~ ^[A-Za-z0-9_]+/[A-Za-z0-9_]+$ ]] ||
    die "target must use OS/ARCH form, for example linux/amd64"
target_os="${target%%/*}"
target_arch="${target#*/}"
command -v "${go_bin}" >/dev/null 2>&1 || die "Go binary not found: ${go_bin}"
command -v tar >/dev/null 2>&1 || die "tar is required"
[[ -f "${repo_root}/go.mod" ]] || die "missing go.mod"
supported_targets="$("${go_bin}" tool dist list)"
if [[ $'\n'"${supported_targets}"$'\n' != *$'\n'"${target}"$'\n'* ]]; then
    die "unsupported Go target: ${target}"
fi

if [[ -z "${output}" ]]; then
    output="${dist_dir}/${bundle_name}-${target_os}-${target_arch}-bin-$(date '+%Y%m%d-%H%M%S').tar.gz"
fi
output_dir="$(dirname -- "${output}")"
mkdir -p -- "${output_dir}"
output_dir="$(cd -- "${output_dir}" && pwd)"
output="${output_dir}/$(basename -- "${output}")"
[[ "${output}" == *.tar.gz ]] || die "output path must end with .tar.gz"
archive_name="$(basename -- "${output}")"
package_dir_name="${archive_name%.tar.gz}"
[[ -n "${package_dir_name}" && "${package_dir_name}" != "." && "${package_dir_name}" != ".." ]] ||
    die "output file name does not yield a directory name: ${archive_name}"
rm -f -- "${output}"

stage="$(mktemp -d "${TMPDIR:-/tmp}/${bundle_name}.XXXXXX")"
trap 'rm -rf -- "${stage}"' EXIT
bundle="${stage}/${package_dir_name}"
mkdir -p "${bundle}"

printf '[package] building %s for %s\n' "${binary_name}" "${target}"
(
    cd "${repo_root}"
    CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" "${go_bin}" build -trimpath \
        -o "${bundle}/${binary_name}" ./examples/agent-discovery-cache
)

if [[ "${target_os}" == "linux" ]]; then
    magic="$(od -An -tx1 -N4 "${bundle}/${binary_name}" | tr -d ' \n')"
    machine="$(od -An -tx1 -j18 -N2 "${bundle}/${binary_name}" | tr -d ' \n')"
    [[ "${magic}" == "7f454c46" ]] || die "built file is not an ELF binary"
    case "${target_arch}:${machine}" in
        amd64:3e00|arm64:b700) ;;
        *) die "built binary is ELF machine ${machine}, expected ${target_arch}" ;;
    esac
fi

for file in run-cloud.sh cleanup.sh pack-logs.sh README.md README-zh.md; do
    cp "${example_dir}/${file}" "${bundle}/${file}"
done
chmod 755 "${bundle}/${binary_name}" "${bundle}/run-cloud.sh" "${bundle}/cleanup.sh" "${bundle}/pack-logs.sh"

git_branch="unknown"
git_commit="unknown"
git_dirty="unknown"
if git -C "${repo_root}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git_branch="$(git -C "${repo_root}" rev-parse --abbrev-ref HEAD 2>/dev/null || true)"
    git_commit="$(git -C "${repo_root}" rev-parse --short=12 HEAD 2>/dev/null || true)"
    if [[ -n "$(git -C "${repo_root}" status --porcelain --untracked-files=normal 2>/dev/null)" ]]; then
        git_dirty="yes"
    else
        git_dirty="no"
    fi
fi

{
    printf 'format=1\n'
    printf 'built_at=%s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')"
    printf 'git_branch=%s\n' "${git_branch}"
    printf 'git_commit=%s\n' "${git_commit}"
    printf 'git_dirty=%s\n' "${git_dirty}"
    printf 'execution=binary\n'
    printf 'target=%s\n' "${target}"
    printf 'directory=%s\n' "${package_dir_name}"
    printf 'binary=%s\n' "${binary_name}"
    printf 'entrypoint=run-cloud.sh\n'
    printf 'logs=pack-logs.sh\n'
    printf 'cleanup=cleanup.sh\n'
    printf 'credentials=none\n'
} > "${bundle}/PACKAGE-INFO.txt"

required_files=(
    "${binary_name}"
    "run-cloud.sh"
    "cleanup.sh"
    "pack-logs.sh"
    "README.md"
    "README-zh.md"
    "PACKAGE-INFO.txt"
)
for file in "${required_files[@]}"; do
    [[ -f "${bundle}/${file}" ]] || die "package is missing ${file}"
done

(
    cd "${stage}"
    COPYFILE_DISABLE=1 tar -czf "${output}" "${package_dir_name}"
)
tar -tzf "${output}" >/dev/null || die "archive verification failed"

file_count="$(find "${bundle}" -type f | wc -l | tr -d ' ')"
size="$(du -h "${output}" | awk '{print $1}')"
checksum="$(sha256 "${output}" || true)"

printf '[package] output: %s\n' "${output}"
printf '[package] size: %s, files: %s\n' "${size}" "${file_count}"
if [[ -n "${checksum}" ]]; then
    printf '[package] sha256: %s\n' "${checksum}"
fi
printf '[package] unpack on the cloud host, run run-cloud.sh, then use pack-logs.sh and cleanup.sh\n'
