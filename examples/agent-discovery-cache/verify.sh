#!/usr/bin/env bash
set -euo pipefail

example_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "${example_dir}/../.." && pwd)"
install_dir="$(mktemp -d)"
trap 'rm -rf -- "${install_dir}"' EXIT

(
    cd "${repo_root}"
    go build -o "${install_dir}/polaris-agent-discovery-cache" ./examples/agent-discovery-cache
)

bash "${example_dir}/run-cloud.sh" \
    --binary "${install_dir}/polaris-agent-discovery-cache" "$@"
