#!/usr/bin/env bash
# Package the independent AGPL service together with its complete source.
set -euo pipefail
version=${1:?version required}
[[ $version =~ ^[0-9][0-9a-zA-Z.-]*$ ]]
target=${2:-dist}
mkdir -p "$target"
target=$(cd "$target" && pwd)
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
base=047f572f0063535a576651125823860eb70be61a
tree=65f37867623ff8d323850f9c6bf8168a10939887
git init -q "$work/source"
cd "$work/source"
git fetch -q --depth=1 "${GOMON_REPOSITORY:-https://altlinux.space/kislovrs/gomon.git}" "$base"
git checkout -q --detach FETCH_HEAD
git apply --index "$root/deploy/gomon/tayga-media.patch"
git apply --index "$root/deploy/gomon/dawn-web.patch"
test "$(git write-tree)" = "$tree"
mkdir "$work/stack"
export COPYFILE_DISABLE=1
git archive --prefix=gomon/ "$tree" | gzip -n > "$target/gomon_${version}_source.tar.gz"
# Keep the separate Gomon sites under the same prefixes as its web.Dockerfile.
# Archive the source first to exclude generated bundles and node_modules.
for app in meeting-web admin-web; do
  prefix=/meet/
  if [[ $app == admin-web ]]; then prefix=/meet/admin/; fi
  (
    cd "apps/$app"
    npm ci --no-fund --no-audit
    npm test
    VITE_API_BASE=/meet npm run build -- --base="$prefix"
    test -s dist/index.html
    test -s dist/licenses/onest-LICENSE.txt
    grep -q "${prefix}assets/" dist/index.html
    mkdir -p "$work/stack/web$prefix"
    cp -R dist/. "$work/stack/web$prefix"
  )
done
if [[ ${3:-} == --web-only ]]; then exit 0; fi
cp deploy/gomon/tayga-shared.sql "$work/stack/"
cp "$root/deploy/gomon/LICENSE" "$work/stack/LICENSE-Gomon"
cp "$root/docs/gomon.md" "$work/stack/"
(
 cd services/communication
 go test -mod=readonly ./internal/httpapi -run 'TaygaMedia'
 CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -buildvcs=false -trimpath -ldflags '-s -w' -o "$work/stack/communication-api" ./cmd/communication-api
)
cd "$work"
if [[ -n ${LIVEKIT_TARBALL:-} ]]; then
 cp "$LIVEKIT_TARBALL" livekit.tar.gz
else
 curl -fLsS --retry 3 https://github.com/livekit/livekit/releases/download/v1.9.12/livekit_1.9.12_linux_amd64.tar.gz -o livekit.tar.gz
fi
printf '%s  livekit.tar.gz\n' 80333fb3b7995ae927ca81216efe073109f6b08639c3b1b7b9a3e147ff708c76 | shasum -a 256 -c -
tar -xzf livekit.tar.gz LICENSE livekit-server
mv LICENSE stack/LICENSE-LiveKit
mv livekit-server stack/
chmod 755 stack/{livekit-server,communication-api}
chmod 644 stack/{LICENSE-*,tayga-shared.sql,gomon.md}
tar -czf "$target/tayga-gomon-stack_${version}_linux_amd64.tar.gz" -C stack LICENSE-Gomon LICENSE-LiveKit gomon.md tayga-shared.sql livekit-server communication-api web
