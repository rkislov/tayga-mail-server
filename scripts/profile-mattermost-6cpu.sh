#!/usr/bin/env bash
# Isolated Mattermost capacity lab. All server, DB and generator processes share
# six logical CPUs / the same six-CPU quota / 3 GiB; no published ports.
set -euo pipefail

profile_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
profile_context="${TAYGA_PROFILE_DOCKER_CONTEXT:-$(docker context show)}"
profile_docker=(docker --context "$profile_context")
profile_rps="${TAYGA_PROFILE_MM_STRESS_RPS:-202}"
profile_seconds="${TAYGA_PROFILE_MM_STRESS_SECONDS:-120}"
profile_image="${TAYGA_PROFILE_IMAGE:-postgres:16-alpine}"
[[ "$profile_rps" =~ ^[0-9]+$ && "$profile_seconds" =~ ^[0-9]+$ ]] || { echo 'RPS and seconds must be integers' >&2; exit 2; }
(( profile_rps >= 1 && profile_rps <= 1000 && profile_seconds >= 1 && profile_seconds <= 300 )) || { echo 'RPS must be 1..1000; seconds 1..300' >&2; exit 2; }
profile_cpus="$("${profile_docker[@]}" info --format '{{.NCPU}}')"
(( profile_cpus >= 6 )) || { echo 'Docker host needs at least six logical CPUs' >&2; exit 2; }
case "$("${profile_docker[@]}" info --format '{{.Architecture}}')" in
  aarch64|arm64) profile_arch=arm64 ;;
  x86_64|amd64) profile_arch=amd64 ;;
  *) echo 'Unsupported Docker host architecture' >&2; exit 2 ;;
esac

profile_tmp="$(mktemp -d "${TMPDIR:-/tmp}/tms-mm-6cpu.XXXXXX")"
profile_id=""
profile_cleanup() {
  if [[ -n "$profile_id" ]]; then
    # --rm also removes this container's fresh anonymous PostgreSQL volume.
    "${profile_docker[@]}" stop --timeout 10 "$profile_id" >/dev/null 2>&1 || true
    "${profile_docker[@]}" rm -f -v "$profile_id" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$profile_tmp"
}
trap profile_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
profile_output="${TAYGA_PROFILE_DIR:-$profile_root/outputs/mattermost-6cpu-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
mkdir -p -- "$(dirname -- "$profile_output")"
# Refuse to overwrite any earlier measurement, even an empty output directory.
mkdir -- "$profile_output"
profile_output="$(cd -- "$profile_output" && pwd)"
cd -- "$profile_root"
go version > "$profile_output/go-version.txt"
git rev-parse HEAD > "$profile_output/git-head.txt"
profile_build_flags=()
if [[ "${TAYGA_PROFILE_HTTP_TIMING:-0}" == 1 ]]; then profile_build_flags=(-tags=tmsprofile); fi
CGO_ENABLED=0 GOOS=linux GOARCH="$profile_arch" go test -c ${profile_build_flags[@]+"${profile_build_flags[@]}"} -o "$profile_tmp/profile.test" ./cmd/tayga > "$profile_output/build.log" 2>&1
go version -m "$profile_tmp/profile.test" > "$profile_output/go-binary.txt"
go tool buildid "$profile_tmp/profile.test" > "$profile_output/binary-build-id.txt"
if command -v shasum >/dev/null 2>&1; then
  shasum -a 256 "$profile_tmp/profile.test" | awk '{print $1}' > "$profile_output/binary-sha256.txt"
else
  sha256sum "$profile_tmp/profile.test" | awk '{print $1}' > "$profile_output/binary-sha256.txt"
fi
profile_id="$("${profile_docker[@]}" run -d --rm --pull never \
  --network none --cpus=6 --cpuset-cpus=0-5 --memory=3g \
  --mount type=volume,target=/var/lib/postgresql/data \
  --mount "type=bind,source=$profile_root,target=/workspace,readonly" \
  --mount "type=bind,source=$profile_output,target=/results" \
  -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_USER=tms_cluster_test -e POSTGRES_DB=postgres \
  "$profile_image" postgres -c shared_preload_libraries=pg_stat_statements -c shared_buffers=128MB)"
"${profile_docker[@]}" inspect "$profile_id" > "$profile_output/container.json"
profile_ready=0
for ((profile_attempt=0; profile_attempt<60; profile_attempt++)); do
  if "${profile_docker[@]}" exec "$profile_id" pg_isready -U tms_cluster_test -d postgres >/dev/null 2>&1; then profile_ready=1; break; fi
  sleep 1
done
(( profile_ready == 1 )) || { echo 'Test PostgreSQL did not become ready' >&2; exit 1; }
"${profile_docker[@]}" exec "$profile_id" psql -U tms_cluster_test -d postgres -c 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements' > "$profile_output/postgres-setup.log"
"${profile_docker[@]}" cp "$profile_tmp/profile.test" "$profile_id:/tmp/profile.test"
"${profile_docker[@]}" exec "$profile_id" sh -c 'cat /sys/fs/cgroup/cpu.max; cat /sys/fs/cgroup/cpuset.cpus.effective; cat /sys/fs/cgroup/memory.max' > "$profile_output/limits.txt"
"${profile_docker[@]}" exec "$profile_id" cat /sys/fs/cgroup/cpu.stat > "$profile_output/cpu-before.txt"
profile_awake=()
if command -v caffeinate >/dev/null 2>&1; then profile_awake=(caffeinate -i); fi
if "${profile_awake[@]}" "${profile_docker[@]}" exec -w /workspace/cmd/tayga \
  -e TAYGA_PROFILE_DIR=/results -e TAYGA_PROFILE_WORKLOAD=mattermost -e TAYGA_PROFILE_MM_FOCUS=1 \
  -e TAYGA_PROFILE_BACKEND_CORES=2 -e TAYGA_PROFILE_FRONTEND_CORES=2 -e GOMAXPROCS=2 \
  -e TAYGA_PROFILE_HTTP_WORKERS=64 -e "TAYGA_PROFILE_MM_STRESS_RPS=$profile_rps" \
  -e "TAYGA_PROFILE_MM_STRESS_SECONDS=$profile_seconds" \
  -e 'TAYGA_TEST_CLUSTER_POSTGRES_DSN=postgres://tms_cluster_test@127.0.0.1:5432/postgres?sslmode=disable' \
  "$profile_id" /tmp/profile.test '-test.run=^TestProfileDynamicCluster$' -test.v -test.timeout=10m | tee "$profile_output/run.log"; then
  profile_status=0
else
  profile_status=$?
fi
"${profile_docker[@]}" exec "$profile_id" cat /sys/fs/cgroup/cpu.stat > "$profile_output/cpu-after.txt"
printf '%s\n' "$profile_status" > "$profile_output/exit-status.txt"
exit "$profile_status"
