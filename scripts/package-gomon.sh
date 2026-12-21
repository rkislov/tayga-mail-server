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
tree=84d469bfef120adcc5c7e4144a2f7af240519527
git init -q "$work/source"
cd "$work/source"
git fetch -q --depth=1 "${GOMON_REPOSITORY:-https://altlinux.space/kislovrs/gomon.git}" "$base"
git checkout -q --detach FETCH_HEAD
git apply --index "$root/deploy/gomon/tayga-media.patch"
test "$(git write-tree)" = "$tree"
mkdir "$work/stack"
export COPYFILE_DISABLE=1
git archive --prefix=gomon/ "$tree" | gzip -n > "$target/gomon_${version}_source.tar.gz"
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
tar -czf "$target/tayga-gomon-stack_${version}_linux_amd64.tar.gz" -C stack LICENSE-Gomon LICENSE-LiveKit gomon.md tayga-shared.sql livekit-server communication-api
