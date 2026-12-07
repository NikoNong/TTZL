; -*- coding: utf-8 -*-
; Per-user launcher and bundled Lunaria. Explicit payload; user data is never removed.
Target amd64-unicode
Unicode True
RequestExecutionLevel user
ManifestDPIAware True
ManifestSupportedOS Win10
SetCompressor /FINAL zlib
SetDatablockOptimize on
CRCCheck on
ShowInstDetails show
ShowUninstDetails show

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "nsDialogs.nsh"
!include "x64.nsh"
!include "WinVer.nsh"

!ifndef BUILD_INPUTS_INCLUDE
 !error "Build with build.sh --runtime-dir DIR to generate the explicit runtime file lists"
!endif
!include "${BUILD_INPUTS_INCLUDE}"
!ifndef RUNTIME_INSTALL_INCLUDE
 !error "A generated runtime install manifest is required"
!endif
!ifndef RUNTIME_UNINSTALL_INCLUDE
 !error "A generated runtime uninstall manifest is required"
!endif
!ifndef RUNTIME_MANIFEST
 !error "A runtime file inventory is required"
!endif
!include "${RUNTIME_INSTALL_INCLUDE}"
!include "${RUNTIME_UNINSTALL_INCLUDE}"

!ifndef APP_EXE
 !error "APP_EXE must point to the frozen TTZL-Desktop.exe"
!endif
!ifndef APP_README
 !define APP_README "${__FILEDIR__}/installer-readme.txt"
!endif
!ifndef APP_NOTICES
 !define APP_NOTICES "${__FILEDIR__}/THIRD-PARTY-NOTICES.txt"
!endif
!ifndef APP_VERSION
 !define APP_VERSION "0.2.1"
!endif
!ifndef APP_FILE_VERSION
 !define APP_FILE_VERSION "0.2.1.0"
!endif
!ifndef APP_ESTIMATED_KB
 !define APP_ESTIMATED_KB 10000
!endif
!ifndef OUTPUT_FILE
 !define OUTPUT_FILE "${__FILEDIR__}/TTZL-Desktop-Setup.exe"
!endif

!define INSTALLER_KEY "Software\TTZLDesktop\Installer"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\TTZLDesktop"
Name "TTZL Desktop"
OutFile "${OUTPUT_FILE}"
InstallDir "$LOCALAPPDATA\Programs\TTZL Desktop"
BrandingText "TTZL Desktop · 自带运行环境"
VIProductVersion "${APP_FILE_VERSION}"
VIAddVersionKey /LANG=2052 "ProductName" "TTZL Desktop"
VIAddVersionKey /LANG=2052 "FileDescription" "TTZL Desktop 当前用户安装程序"
VIAddVersionKey /LANG=2052 "FileVersion" "${APP_VERSION}"
VIAddVersionKey /LANG=2052 "ProductVersion" "${APP_VERSION}"
VIAddVersionKey /LANG=2052 "LegalCopyright" ""

Var GameDirectory
Var SidecarDirectory
Var UseSidecar
Var GameCheckbox
Var LaunchArguments
Var GameCopyKind
Var GameCopyMask
Var GameCopyHandle
Var GameCopyName
Var GameCopySource
Var GameCopyTarget
Var GameCopyDirectory
Var GameCopyTemp
Var CopiedGameAPKs

!define MUI_ABORTWARNING
!define MUI_WELCOMEPAGE_TITLE "安装 TTZL Desktop"
!define MUI_WELCOMEPAGE_TEXT "将为当前 Windows 用户安装 TTZL Desktop 与自带的 Lunaria 运行环境。$\r$\n$\r$\n安装位置：$LOCALAPPDATA\Programs\TTZL Desktop$\r$\n$\r$\n游戏和运行环境会一起安装。现有存档与日志会保留。$\r$\n$\r$\n继续前请关闭游戏窗口与 TTZL Desktop。"
!insertmacro MUI_PAGE_WELCOME
Page custom GamePackagePage GamePackagePageLeave
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE "TTZL Desktop 安装完成"
!define MUI_FINISHPAGE_TEXT "桌面启动器与 Lunaria 运行环境已安装。$\r$\n$\r$\n游戏文件已放入安装目录。以后更新游戏，直接在主页点“导入 / 更新”即可。$\r$\n$\r$\n存档与运行日志保存在 %APPDATA%\TTZLDesktop。"
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "打开 TTZL Desktop"
!define MUI_FINISHPAGE_RUN_FUNCTION LaunchInstalled
!insertmacro MUI_PAGE_FINISH

!define MUI_UNCONFIRMPAGE_TEXT_TOP "将卸载 TTZL Desktop、安装时附带的 Lunaria 文件与快捷方式。$\r$\n$\r$\n配置、日志、游戏包和游戏存档会全部保留。请先关闭游戏窗口与 TTZL Desktop。"
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!define MUI_FINISHPAGE_TEXT "TTZL Desktop 与本次安装的 Lunaria 文件已卸载。$\r$\n$\r$\n您的配置、日志、游戏包和游戏存档仍保留在原位置。"
!insertmacro MUI_UNPAGE_FINISH
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
 SetShellVarContext current
 ${IfNot} ${RunningX64}
  MessageBox MB_OK|MB_ICONSTOP "此启动器需要 Windows 10/11 64 位系统。"
  Abort
 ${EndIf}
 ${IfNot} ${AtLeastWin10}
  MessageBox MB_OK|MB_ICONSTOP "此启动器需要 Windows 10 或更新版本。"
  Abort
 ${EndIf}
 SetRegView 64
 ; Fixed dedicated directory; no broad or shared install target.
 StrCpy $INSTDIR "$LOCALAPPDATA\Programs\TTZL Desktop"
 StrCpy $GameDirectory "$INSTDIR\游戏包"
 StrCpy $SidecarDirectory ""
 StrCpy $UseSidecar ${BST_UNCHECKED}
 StrCpy $GameCheckbox ""
 IfFileExists "$EXEDIR\游戏包\ttzl\*.apk" sidecar_found
 IfFileExists "$EXEDIR\游戏包\ttzl\*.apks" sidecar_found
 IfFileExists "$EXEDIR\游戏包\crownless\*.apk" sidecar_found
 IfFileExists "$EXEDIR\游戏包\crownless\*.apks" sidecar_found sidecar_done
 sidecar_found:
  StrCpy $SidecarDirectory "$EXEDIR\游戏包"
  StrCpy $UseSidecar ${BST_CHECKED}
 sidecar_done:
FunctionEnd

Function GamePackagePage
 !insertmacro MUI_HEADER_TEXT "安装游戏" "将游戏文件放入安装目录。"
 nsDialogs::Create 1018
 Pop $0
 ${If} $0 == error
  Abort
 ${EndIf}
 ${NSD_CreateLabel} 0 0 100% 30u "游戏和运行环境已包含在安装包中。现有存档和日志会保留。"
 Pop $0
 ${If} $SidecarDirectory != ""
  ${NSD_CreateLabel} 0 38u 100% 34u "已准备好随包游戏。首次安装会一起复制到电脑。"
  Pop $0
  ${NSD_CreateCheckbox} 0 79u 100% 24u "安装随包游戏（推荐）"
  Pop $GameCheckbox
  ${NSD_SetState} $GameCheckbox $UseSidecar
  ${NSD_CreateLabel} 0 110u 100% 40u "已有游戏会保留，避免覆盖您更新过的版本。首次安装请留足磁盘空间。"
  Pop $0
 ${Else}
  ${NSD_CreateLabel} 0 43u 100% 60u "未发现安装程序旁的游戏包。$\r$\n$\r$\n安装完成后打开 TTZL Desktop，点击“导入 / 更新”选择已下载的 APK 或 APKS 即可。本安装程序不会自动下载游戏。"
  Pop $0
 ${EndIf}
 nsDialogs::Show
FunctionEnd

Function GamePackagePageLeave
 ${If} $GameCheckbox != ""
  ${NSD_GetState} $GameCheckbox $UseSidecar
 ${EndIf}
FunctionEnd

Function SetLaunchArguments
 StrCpy $LaunchArguments '--game-dir "$GameDirectory"'
FunctionEnd

Function LaunchInstalled
 Call SetLaunchArguments
 Exec '"$INSTDIR\TTZL-Desktop.exe" $LaunchArguments'
FunctionEnd

; Sidecar APK/APKS files are deliberately not File payloads. CopyFileW streams files
; larger than 2 GiB without NSIS's signed 32-bit file-size/chunk arithmetic.
; Stage beside the target, then install atomically without replacing an existing
; game. Launcher upgrades must not downgrade user-updated APKs.
Function CopyOneGameAPK
 IfFileExists "$GameCopyTarget" game_apk_kept
 StrCpy $GameCopyTemp ""
 game_apk_copy_retry:
  ${If} $GameCopyTemp != ""
   ClearErrors
   Delete "$GameCopyTemp"
   IfErrors game_apk_copy_error
   StrCpy $GameCopyTemp ""
  ${EndIf}
  ClearErrors
  CreateDirectory "$GameCopyDirectory"
  IfErrors game_apk_copy_error
  GetTempFileName $GameCopyTemp "$GameCopyDirectory"
  IfErrors game_apk_copy_error
  DetailPrint "正在复制游戏包：$GameCopyName（大文件可能需要几分钟）"
  System::Call 'kernel32::CopyFileW(w "$GameCopySource", w "$GameCopyTemp", i 0) i .r0'
  StrCmp $0 0 game_apk_copy_error game_apk_commit_retry
 game_apk_copy_error:
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "复制游戏包失败：$\r$\n$GameCopySource$\r$\n$\r$\n请检查可用磁盘空间、文件权限与占用情况后重试。取消会停止安装；已有游戏包、存档与日志会保留。" IDRETRY game_apk_copy_retry
  Goto game_apk_cancel
 game_apk_commit_retry:
  ; MOVEFILE_WRITE_THROUGH only. Never replace a game created concurrently.
  ; Both paths are on the same volume; no second large copy is required.
  System::Call 'kernel32::MoveFileExW(w "$GameCopyTemp", w "$GameCopyTarget", i 8) i .r0'
  StrCmp $0 0 game_apk_commit_error game_apk_copied
 game_apk_commit_error:
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "无法保存游戏包：$\r$\n$GameCopyTarget$\r$\n$\r$\n请关闭正在读取此游戏包的游戏或工具后重试。重试不会重新复制大文件；存档与日志会保留。" IDRETRY game_apk_commit_retry
 game_apk_cancel:
  ${If} $GameCopyTemp != ""
   Delete "$GameCopyTemp"
  ${EndIf}
  FindClose $GameCopyHandle
  Abort
 game_apk_copied:
  StrCpy $GameCopyTemp ""
  IntOp $CopiedGameAPKs $CopiedGameAPKs + 1
  Return
 game_apk_kept:
  DetailPrint "保留已有游戏：$GameCopyName"
  IntOp $CopiedGameAPKs $CopiedGameAPKs + 1
FunctionEnd

Function CopyGamePackageFiles
 StrCpy $GameCopyDirectory "$GameDirectory\$GameCopyKind"
 ClearErrors
 FindFirst $GameCopyHandle $GameCopyName "$SidecarDirectory\$GameCopyKind\$GameCopyMask"
 IfErrors game_directory_done
 game_directory_next:
  StrCmp $GameCopyName "" game_directory_close
  ; Windows wildcard matching may also use an 8.3 alias. Check the real suffix.
  StrCmp $GameCopyMask "*.apk" game_directory_apk_suffix game_directory_apks_suffix
 game_directory_apk_suffix:
  StrCpy $0 $GameCopyName 4 -4
  StrCmp $0 ".apk" game_directory_file game_directory_advance
 game_directory_apks_suffix:
  StrCpy $0 $GameCopyName 5 -5
  StrCmp $0 ".apks" game_directory_file game_directory_advance
 game_directory_file:
  StrCpy $GameCopySource "$SidecarDirectory\$GameCopyKind\$GameCopyName"
  StrCpy $GameCopyTarget "$GameCopyDirectory\$GameCopyName"
  System::Call 'kernel32::GetFileAttributesW(w "$GameCopySource") i .r0'
  ; FindFirst may also match directories named *.apk or *.apks. Skip them.
  StrCmp $0 -1 game_directory_copy
  IntOp $0 $0 & 0x10
  IntCmp $0 0 game_directory_copy game_directory_advance game_directory_advance
 game_directory_copy:
  Call CopyOneGameAPK
 game_directory_advance:
  ClearErrors
  FindNext $GameCopyHandle $GameCopyName
  IfErrors game_directory_close
  Goto game_directory_next
 game_directory_close:
  FindClose $GameCopyHandle
 game_directory_done:
FunctionEnd

Function CopyGamePackageDirectory
 StrCpy $GameCopyMask "*.apk"
 Call CopyGamePackageFiles
 StrCpy $GameCopyMask "*.apks"
 Call CopyGamePackageFiles
FunctionEnd

Function CopySidecarGameAPKs
 ; If Setup is already beside the installed APKs, no copy is necessary.
 StrCmp $SidecarDirectory $GameDirectory game_sidecars_done
 game_sidecars_retry:
  StrCpy $CopiedGameAPKs 0
  StrCpy $GameCopyKind "ttzl"
  Call CopyGamePackageDirectory
  StrCpy $GameCopyKind "crownless"
  Call CopyGamePackageDirectory
  IntCmp $CopiedGameAPKs 0 game_sidecars_missing game_sidecars_missing game_sidecars_done
 game_sidecars_missing:
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "未能找到可复制的游戏包。请确认 Setup.exe 旁“游戏包”目录中的 APK 或 APKS 仍在，再重试；也可取消后重新安装并跳过游戏包复制。" IDRETRY game_sidecars_retry
  Abort
 game_sidecars_done:
FunctionEnd

Section "TTZL Desktop（必需）" MainSection
 SectionIn RO
 SetShellVarContext current
 SetRegView 64
 SetOutPath "$INSTDIR"
 SetOverwrite on
 ${If} $UseSidecar == ${BST_CHECKED}
 ${AndIf} $SidecarDirectory != ""
  Call CopySidecarGameAPKs
 ${EndIf}
 ; Explicit files only; no wildcard payload or APK embedding.
 File /oname=TTZL-Desktop.exe "${APP_EXE}"
 File /oname=使用说明.txt "${APP_README}"
 File /oname=第三方许可.txt "${APP_NOTICES}"
 File /oname=runtime-files.json "${RUNTIME_MANIFEST}"
 !insertmacro TTZL_INSTALL_RUNTIME
 Call SetLaunchArguments
 WriteUninstaller "$INSTDIR\Uninstall.exe"
 CreateDirectory "$SMPROGRAMS\TTZL Desktop"
 CreateShortcut "$SMPROGRAMS\TTZL Desktop\TTZL Desktop.lnk" "$INSTDIR\TTZL-Desktop.exe" "$LaunchArguments" "$INSTDIR\TTZL-Desktop.exe" 0
 CreateShortcut "$SMPROGRAMS\TTZL Desktop\使用说明.lnk" "$INSTDIR\使用说明.txt"
 CreateShortcut "$SMPROGRAMS\TTZL Desktop\卸载 TTZL Desktop.lnk" "$INSTDIR\Uninstall.exe"
 WriteRegStr HKCU "${INSTALLER_KEY}" "InstallDir" "$INSTDIR"
 WriteRegStr HKCU "${INSTALLER_KEY}" "GameDirectory" "$GameDirectory"
 WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "TTZL Desktop"
 WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${APP_VERSION}"
 WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
 WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\TTZL-Desktop.exe,0"
 WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
 WriteRegDWORD HKCU "${UNINSTALL_KEY}" "EstimatedSize" ${APP_ESTIMATED_KB}
 WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
 WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
SectionEnd

Section "桌面快捷方式" DesktopSection
 SetShellVarContext current
 Call SetLaunchArguments
 CreateShortcut "$DESKTOP\TTZL Desktop.lnk" "$INSTDIR\TTZL-Desktop.exe" "$LaunchArguments" "$INSTDIR\TTZL-Desktop.exe" 0
SectionEnd

Function un.onInit
 SetShellVarContext current
 SetRegView 64
FunctionEnd

Section "Uninstall"
 SetShellVarContext current
 SetRegView 64
 ; Exact installed files only. Never touch AppData, APKs, or game data.
 IfFileExists "$INSTDIR\TTZL-Desktop.exe" remove_program program_removed
 remove_program:
  ClearErrors
  Delete "$INSTDIR\TTZL-Desktop.exe"
  IfErrors program_locked program_removed
 program_locked:
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "无法删除启动器程序，请先关闭 TTZL Desktop 后重试。配置、日志与游戏数据不会删除。" IDRETRY remove_program
  Abort
 program_removed:
  !insertmacro TTZL_UNINSTALL_RUNTIME
  Delete "$INSTDIR\使用说明.txt"
  Delete "$INSTDIR\第三方许可.txt"
  Delete "$INSTDIR\runtime-files.json"
  Delete "$DESKTOP\TTZL Desktop.lnk"
  Delete "$SMPROGRAMS\TTZL Desktop\TTZL Desktop.lnk"
  Delete "$SMPROGRAMS\TTZL Desktop\使用说明.lnk"
  Delete "$SMPROGRAMS\TTZL Desktop\卸载 TTZL Desktop.lnk"
  RMDir "$SMPROGRAMS\TTZL Desktop"
  DeleteRegKey HKCU "${UNINSTALL_KEY}"
  DeleteRegKey HKCU "${INSTALLER_KEY}"
  Delete "$INSTDIR\Uninstall.exe"
  ; Non-recursive: any game folders or extra files keep the directory intact.
  RMDir "$INSTDIR"
SectionEnd
