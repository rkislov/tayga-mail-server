#!/usr/bin/env bash
# Package the four cross-compiled executables on a Mac. No upload or notarization.
set -euo pipefail
export COPYFILE_DISABLE=1
cd "$(dirname "$0")/.."
version=${VERSION:-0.1.15}
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Expected VERSION=x.y.z" >&2
    exit 1
fi
bin=$(cd "${BINDIR:-build}" && pwd)
out=${OUTDIR:-dist}
image=${BUILD_IMAGE:-tayga-desktop-build:go127}
inputs=("$bin"/tayga-{arm64,amd64,desktop} "$bin/tayga.exe")
for exe in "${inputs[@]}"; do
    [[ -s "$exe" ]] || { echo "Missing $exe" >&2; exit 1; }
done
file "$bin/tayga-desktop" | grep -q 'ELF 64-bit.*x86-64'
file "$bin/tayga.exe" | grep -q 'PE32+.*x86-64'
minimum=$(plutil -extract LSMinimumSystemVersion raw packaging/Info.plist)
for exe in "$bin"/tayga-{arm64,amd64}; do
    target=$(otool -l "$exe" | awk '/minos/ {print $2}')
    if [[ "$target" != "$minimum" ]]; then
        echo "Rebuild $exe with MACOSX_DEPLOYMENT_TARGET=$minimum (got $target)" >&2
        exit 1
    fi
done
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d "$bin/pack.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/out"

# Preserve notices for dependencies actually linked into the four artifacts.
cp ../LICENSE "$work/LICENSE.txt"
cp ../NOTICE "$work/NOTICE.txt"
printf '\nGo runtime and standard library\n' >>"$work/NOTICE.txt"
cat "$(go env GOROOT)/LICENSE" >>"$work/NOTICE.txt"
go version -m "${inputs[@]}" | awk '$1=="dep" {print $2}' | LC_ALL=C sort -u >"$work/modules"
GOPROXY=off xargs go list -mod=readonly -m -f '{{.Path}} {{.Version}} {{.Dir}}' <"$work/modules" >"$work/deps"
while read -r name ver dir; do
    printf '\n%s %s\n' "$name" "$ver"
    [[ -d "$dir" ]] || { echo "Missing module $name" >&2; exit 1; }
    # Include Pion Opus' extra licenses, govpx's libvpx/goav1 notices,
    # Fyne's embedded fonts and the GLFW library bundled by go-gl.
    for license in "$dir"/{LICENSE,LICENSE.*,LICENCE,COPYING,COPYING.*,NOTICE,NOTICE.*,PATENTS,PATENTS.*} \
                   "$dir"/LICENSES/*.txt "$dir"/third_party/*/{LICENSE,NOTICE,PATENTS} \
                   "$dir"/theme/font/LICENSE*.txt "$dir"/glfw/LICENSE.md; do
        if [[ -f "$license" ]]; then
            printf '\n%s\n' "${license#"$dir"/}"
            cat "$license"
            printf '\n'
        fi
    done
done <"$work/deps" >>"$work/NOTICE.txt"

printf '\nPDFium (embedded WebAssembly renderer)\n' >>"$work/NOTICE.txt"
cat packaging/PDFium-LICENSE.txt >>"$work/NOTICE.txt"

package_macos() {
    echo "Packaging macOS"
    mac="$work/mac"
    app="$mac/Тайга.app"
    icons="$work/Tayga.iconset"
    mkdir -p "$icons" "$app/Contents"/{MacOS,Resources}
    for size in 16 32 128 256 512; do
        sips -s format png -z "$size" "$size" assets/tayga.png --out "$icons/icon_${size}x$size.png" >/dev/null
        sips -s format png -z "$((size*2))" "$((size*2))" assets/tayga.png --out "$icons/icon_${size}x$size@2x.png" >/dev/null
    done
    iconutil -c icns "$icons" -o "$app/Contents/Resources/Tayga.icns"
    sed "s/VERSION/$version/g" packaging/Info.plist >"$app/Contents/Info.plist"
    plutil -lint "$app/Contents/Info.plist"
    cp "$work"/*.txt "$app/Contents/Resources/"
    lipo -create "$bin"/tayga-{arm64,amd64} -output "$app/Contents/MacOS/tayga"
    lipo "$app/Contents/MacOS/tayga" -verify_arch arm64
    lipo "$app/Contents/MacOS/tayga" -verify_arch x86_64
    codesign --force --sign - "$app"
    codesign --verify --strict --all-architectures --verbose "$app"
    ln -s /Applications "$mac/Applications"
    dmg="$work/out/Tayga-$version-macOS-universal.dmg"
    hdiutil create -volname Тайга -fs HFS+ -srcfolder "$mac" -format UDZO "$dmg"
    hdiutil verify "$dmg"
}

package_windows() {
    echo "Packaging Windows"
    packaging/windows-resources.sh "$work"
    makensis -V2 "-DVERSION=$version" "-DBINDIR=$bin" "-DWORK=$work" \
        "-DOUTPUT=$work/out/Tayga-$version-Windows-x64.exe" packaging/windows.nsi
}

package_linux() {
    echo "Packaging Linux"
    usr="$work/linux/usr"
    mkdir -p "$usr"/{bin,share/applications,share/icons/hicolor/512x512/apps,share/doc/tayga-desktop}
    install -m 755 "$bin/tayga-desktop" "$usr/bin/tayga-desktop"
    install -m 644 assets/tayga.png "$usr/share/icons/hicolor/512x512/apps/tayga-desktop.png"
    install -m 644 packaging/tayga-desktop.desktop "$usr/share/applications/"
    install -m 644 "$work"/*.txt "$usr/share/doc/tayga-desktop/"
    cp packaging/tayga-desktop.spec packaging/verify-window.sh "$work/"
    mkdir "$work/linux/DEBIAN"
    cat >"$work/linux/DEBIAN/control" <<CONTROL
Package: tayga-desktop
Version: $version-1
Architecture: amd64
Section: net
Priority: optional
Maintainer: Tayga Mail maintainers <rkislov@users.noreply.github.com>
Depends: ca-certificates, libc6 (>= 2.34), libgl1, libegl1, libwayland-client0, libwayland-cursor0, libwayland-egl1, libxkbcommon0, libx11-6, libxi6, libxcursor1, libxrandr2, libxinerama1, libxrender1, libxxf86vm1, libx11-xcb1, libxext6, libasound2
Description: Tayga Desktop
 Native client for Tayga mail, chat and meetings.
CONTROL
    docker run --rm --platform linux/amd64 --network=none -v "$work:/work" -w /work \
        -e "VERSION=$version" "$image" sh -eu -c '
        deb="out/tayga-desktop_${VERSION}-1_amd64.deb"
        dpkg-deb --root-owner-group -Zxz --build linux "$deb"
        dpkg-deb -x "$deb" /tmp/check
        cmp linux/usr/bin/tayga-desktop /tmp/check/usr/bin/tayga-desktop
        rpmbuild -bb --quiet --define "_topdir /tmp/rpmbuild" --define "_buildhost localhost" \
            --define "appversion $VERSION" tayga-desktop.spec
        cp /tmp/rpmbuild/RPMS/x86_64/*.rpm out/
        rpm -K out/*.rpm
        rpm -qpl out/*.rpm
        cp out/*.rpm /tmp/package.rpm
        cd /tmp
        rpm2archive package.rpm
        tar -xzf package.rpm.tgz
        cmp usr/bin/tayga-desktop check/usr/bin/tayga-desktop
        export HOME=/tmp/user LANG=C.UTF-8 XDG_RUNTIME_DIR=/tmp/runtime
        mkdir -m 700 "$HOME" "$XDG_RUNTIME_DIR"
        xvfb-run -a /work/verify-window.sh
    '
}

package_macos & mac_pid=$!
package_windows & windows_pid=$!
package_linux & linux_pid=$!
failed=0
for pid in "$mac_pid" "$windows_pid" "$linux_pid"; do
    wait "$pid" || {
        rc=$?
        echo "Package step failed (pid=$pid, mac=$mac_pid, windows=$windows_pid, linux=$linux_pid, exit=$rc)" >&2
        failed=1
    }
done
(( failed == 0 )) || exit 1
(cd "$work/out" && shasum -a 256 ./* >SHA256SUMS)
mv "$work/out"/* "$out/"
(cd "$out" && shasum -a 256 -c SHA256SUMS)
