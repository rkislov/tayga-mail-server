#!/usr/bin/env bash
# Generate the icon and the optional Go linker resource for the Windows executable.
set -euo pipefail
cd "$(dirname "$0")/.."
dest=${1:-build}
version=${VERSION:-0.1.15}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
mkdir -p "$dest"
magick assets/tayga.png -depth 8 -define icon:auto-resize=256,64,48,32,24,16 "$dest/tayga.ico"
cd "$dest"
cat >tayga.rc <<RC
1 ICON "tayga.ico"
1 VERSIONINFO
FILEVERSION ${version//./,},0
PRODUCTVERSION ${version//./,},0
FILETYPE 1
BEGIN
  BLOCK "StringFileInfo"
  BEGIN
    BLOCK "040904b0"
    BEGIN
      VALUE "FileDescription", "Tayga Desktop"
      VALUE "ProductName", "Tayga Desktop"
      VALUE "FileVersion", "$version"
      VALUE "ProductVersion", "$version"
      VALUE "OriginalFilename", "tayga.exe"
    END
  END
  BLOCK "VarFileInfo"
  BEGIN
    VALUE "Translation", 0x409, 1200
  END
END
RC
x86_64-w64-mingw32-windres -i tayga.rc -O coff -o tayga_windows_amd64.syso
