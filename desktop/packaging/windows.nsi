Unicode true
RequestExecutionLevel user
!include "MUI2.nsh"
!include "x64.nsh"
!define APPKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\TaygaDesktop"
!define MUI_ICON "${WORK}/tayga.ico"
!define MUI_UNICON "${WORK}/tayga.ico"
Name "Тайга ${VERSION}"
OutFile "${OUTPUT}"
InstallDir "$LOCALAPPDATA\Programs\TaygaDesktop"
SetCompressor /SOLID lzma
ShowInstDetails show
ShowUninstDetails show
BrandingText "Tayga Desktop"
VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "Тайга"
VIAddVersionKey "FileDescription" "Установка Тайги"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Tayga Mail"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\tayga.exe"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "Russian"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "Для приложения требуется 64-разрядная версия Windows."
    Abort
  ${EndIf}
FunctionEnd

Section
  SetShellVarContext current
  SetOutPath "$INSTDIR"
  File "${BINDIR}/tayga.exe"
  File "${WORK}/tayga.ico"
  File "${WORK}/LICENSE.txt"
  File "${WORK}/NOTICE.txt"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateShortcut "$SMPROGRAMS\Тайга.lnk" "$INSTDIR\tayga.exe" "" "$INSTDIR\tayga.ico"
  WriteRegStr HKCU "${APPKEY}" "DisplayName" "Тайга"
  WriteRegStr HKCU "${APPKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${APPKEY}" "DisplayIcon" "$INSTDIR\tayga.ico"
  WriteRegStr HKCU "${APPKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${APPKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "${APPKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${APPKEY}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  SetShellVarContext current
  Delete "$INSTDIR\tayga.exe"
  IfFileExists "$INSTDIR\tayga.exe" 0 removed
    MessageBox MB_ICONSTOP "Закройте Тайгу и повторите удаление."
    Abort
  removed:
  Delete "$SMPROGRAMS\Тайга.lnk"
  Delete "$INSTDIR\tayga.ico"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\NOTICE.txt"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "${APPKEY}"
SectionEnd
