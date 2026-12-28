; Staging installer for SignPath.
;
; MyGo writes Uninstall.exe at install time, so it cannot be signed after the
; installer is built. This staging installer uses the same uninstaller code as
; the release installer, but omits customInstall (so installing it on the
; runner does not start the helper service). The workflow installs it once,
; extracts Uninstall.exe, signs that file through SignPath, and injects the
; signed file into the release installer through windows.signCommand.
;
; Keep customUnInstall identical to packaging/installer.nsh.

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
