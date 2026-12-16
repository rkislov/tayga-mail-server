Name: tayga-desktop
Version: %{appversion}
Release: 1
Summary: Tayga Desktop
License: Apache-2.0
# Keep the same payload format for ALT and RED OS. Do not patch the Go binary.
%global _binary_payload w6.gzdio
%global __os_install_post %{nil}
%global _build_id_links none
# RPM generates linked library requirements. GLFW and miniaudio load these on demand.
Requires: ca-certificates
Requires: libX11.so.6()(64bit), libXcursor.so.1()(64bit), libXrandr.so.2()(64bit)
Requires: libXinerama.so.1()(64bit), libXi.so.6()(64bit), libXext.so.6()(64bit)
Requires: libXrender.so.1()(64bit), libXxf86vm.so.1()(64bit), libX11-xcb.so.1()(64bit)
Requires: libwayland-cursor.so.0()(64bit), libwayland-egl.so.1()(64bit)
Requires: libxkbcommon.so.0()(64bit), libEGL.so.1()(64bit), libasound.so.2()(64bit)

%description
Native client for Tayga mail, chat and meetings.

%install
mkdir -p "%{buildroot}"
cp -a /work/linux/usr "%{buildroot}/"

%files
%defattr(-,root,root,-)
/usr/bin/tayga-desktop
/usr/share/applications/tayga-desktop.desktop
/usr/share/icons/hicolor/512x512/apps/tayga-desktop.png
/usr/share/doc/tayga-desktop
