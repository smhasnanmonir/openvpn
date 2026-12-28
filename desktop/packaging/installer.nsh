; OpenVPN Desktop NSIS hooks.
;
; MyGo installs the GUI per user. The privileged helper is a LocalSystem
; service, so the installer starts it with a UAC prompt. The GUI also offers
; "Install privileged helper" if this prompt is declined or the service is
; later removed.
!macro customInstall
  ExecShell "runas" "$INSTDIR\openvpn-desktop-helper.exe" \
    "install-service --helper $\"$INSTDIR\openvpn-desktop-helper.exe$\" --user-config $\"$APPDATA\openvpn-desktop\service.json$\"" \
    SW_SHOWNORMAL
!macroend

!macro customUnInstall
  ; Remove the per-user start-at-login entry so an uninstall leaves no stale
  ; Run value pointing at a deleted executable.
  DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "OpenVPN Desktop"
  ; Run the installed Program Files helper copy (admin-only), never a
  ; user-writable copy in %TEMP% or $INSTDIR, so a local user cannot replace
  ; the executable that the elevated uninstaller starts. If that copy is
  ; missing, skip the UAC prompt; the service and config must then be removed
  ; manually.
  IfFileExists "$PROGRAMFILES64\OpenVPN Desktop\openvpn-desktop-helper.exe" 0 customUnInstall_skip
    ExecShell "runas" "$PROGRAMFILES64\OpenVPN Desktop\openvpn-desktop-helper.exe" \
      "uninstall-service --purge --user-config $\"$APPDATA\openvpn-desktop\service.json$\"" \
      SW_SHOWNORMAL
  customUnInstall_skip:
!macroend
