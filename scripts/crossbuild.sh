#!/usr/bin/env bash
# Cross-compile tayga-mail (CGO_ENABLED=0) for common platforms.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
DATE="${DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
OUT="${OUT:-dist}"

LDFLAGS="-s -w -X github.com/tayga/tms/internal/version.Version=${VERSION} -X github.com/tayga/tms/internal/version.Commit=${COMMIT} -X github.com/tayga/tms/internal/version.Date=${DATE}"

mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
PACKAGE_STAGE="$(mktemp -d)"
trap 'rm -rf "$PACKAGE_STAGE"' EXIT
mkdir -p "$PACKAGE_STAGE/configs" "$PACKAGE_STAGE/deploy/systemd" "$PACKAGE_STAGE/docs"
cp internal/flowsync/LICENSE "$PACKAGE_STAGE/docs/FlowSync-LICENSE"
cp internal/flowsync/NOTICE "$PACKAGE_STAGE/docs/FlowSync-NOTICE"
cp LICENSE NOTICE README.md README.en.md "$PACKAGE_STAGE/"
cp configs/tayga.example.yaml "$PACKAGE_STAGE/configs/"
cp deploy/systemd/tayga.service "$PACKAGE_STAGE/deploy/systemd/"
cp docs/setup.md docs/migration.md docs/setup-filters.md docs/release-*.md docs/web-omemo.md docs/flowsync-compatibility.md docs/flowsync-debug.md docs/xmpp-compatibility-plan.md docs/files-and-office.md docs/external-mail.md docs/mail-delivery-logs.md docs/travel-tickets.md docs/calendar-scheduling.md docs/roadmap.md "$PACKAGE_STAGE/docs/"
cp docs/*.md "$PACKAGE_STAGE/docs/"
cp -R docs/screenshots "$PACKAGE_STAGE/docs/"
cp -R deploy/cluster "$PACKAGE_STAGE/deploy/"
cp -R deploy/packages deploy/ha "$PACKAGE_STAGE/deploy/"
mkdir -p "$PACKAGE_STAGE/scripts/postgres" "$PACKAGE_STAGE/scripts/mattermost" "$PACKAGE_STAGE/scripts/agents"
cp scripts/install-mattermost-webapp.py "$PACKAGE_STAGE/scripts/"
cp scripts/profile-mattermost-6cpu.sh "$PACKAGE_STAGE/scripts/"
cp scripts/postgres/bootstrap.sh "$PACKAGE_STAGE/scripts/postgres/"
cp scripts/mattermost/*.py scripts/mattermost/*.patch "$PACKAGE_STAGE/scripts/mattermost/"
cp scripts/agents/*.sh "$PACKAGE_STAGE/scripts/agents/"
mkdir -p "$PACKAGE_STAGE/internal/flowsync" "$PACKAGE_STAGE/internal/imapwire" "$PACKAGE_STAGE/internal/frontend/dist/assets/ckeditor5" "$PACKAGE_STAGE/assets/wallpapers"
cp internal/flowsync/LICENSE internal/flowsync/NOTICE internal/flowsync/UNICODE-LICENSE.txt "$PACKAGE_STAGE/internal/flowsync/"
cp internal/imapwire/LICENSE "$PACKAGE_STAGE/internal/imapwire/"
cp internal/frontend/dist/assets/libomemo-LICENSE.txt internal/frontend/dist/assets/markdown-it-LICENSE.txt "$PACKAGE_STAGE/internal/frontend/dist/assets/"
cp internal/frontend/dist/assets/ckeditor5/LICENSE.md internal/frontend/dist/assets/ckeditor5/COPYING.GPL "$PACKAGE_STAGE/internal/frontend/dist/assets/ckeditor5/"
cp assets/wallpapers/README.md "$PACKAGE_STAGE/assets/wallpapers/"
for notice in assets/wallpapers/*/NOTICE; do
  mkdir -p "$PACKAGE_STAGE/$(dirname "$notice")"
  cp "$notice" "$PACKAGE_STAGE/$notice"
done

cp deploy/systemd/update-binary.sh "$PACKAGE_STAGE/deploy/systemd/"
mkdir -p "$PACKAGE_STAGE/frontend"
cp frontend/LICENSE frontend/README.md frontend/package*.json frontend/build-*.cjs "$PACKAGE_STAGE/frontend/"
cp -R frontend/src frontend/assets "$PACKAGE_STAGE/frontend/"
cp internal/frontend/dist/assets/libomemo-LICENSE.txt "$PACKAGE_STAGE/docs/"
archives=()

targets=(
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
  "windows amd64"
  "windows arm64"
  "freebsd amd64"
)

echo "building tayga-mail ${VERSION} (${COMMIT}) → ${OUT}/"
for t in "${targets[@]}"; do
  set -- $t
  goos=$1
  goarch=$2
  name="tayga-mail_${VERSION}_${goos}_${goarch}"
  ext=""
  if [[ "$goos" == "windows" ]]; then
    ext=".exe"
  fi
  echo "  ${goos}/${goarch}"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="$LDFLAGS" \
    -o "${PACKAGE_STAGE}/tayga-mail${ext}" ./cmd/tayga
  if [[ "$goos" == "windows" ]]; then
    (cd "$PACKAGE_STAGE" && zip -qr "${OUT}/${name}.zip" "tayga-mail${ext}" LICENSE NOTICE README.md README.en.md configs/tayga.example.yaml deploy docs frontend scripts internal assets)
    archives+=("${name}.zip")
  else
    COPYFILE_DISABLE=1 tar --no-xattrs -czf "${OUT}/${name}.tar.gz" -C "$PACKAGE_STAGE" tayga-mail LICENSE NOTICE README.md README.en.md configs/tayga.example.yaml deploy docs frontend scripts internal assets
    archives+=("${name}.tar.gz")
  fi
  rm -f "${PACKAGE_STAGE}/tayga-mail${ext}"
done

(
  cd "$OUT"
  shasum -a 256 "${archives[@]}" | tee checksums.txt
)

echo "done."
ls -la "$OUT"
