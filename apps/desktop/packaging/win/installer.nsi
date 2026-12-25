; Per-user installer for Linger on Windows. package.py passes VERSION,
; NUMERIC_VERSION (VERSION without a prerelease suffix, for the X.X.X.X field),
; STAGE (the app folder) and OUTPUT. No administrator rights are needed. There is
; no folder page: the uninstaller removes all of the folder. An install goes where
; the last one went, else to the default folder, unless /D= names another.
Unicode true
!include "MUI2.nsh"
!include "FileFunc.nsh"

Name "Linger"
Caption "$(SETUP_CAPTION)"
BrandingText "Linger ${VERSION}"
OutFile "${OUTPUT}"
!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\Linger"
!define APP_DIR_NAME "app-${VERSION}"
!define VERSION_DIR "$INSTDIR\${APP_DIR_NAME}"
!define CURRENT_POINTER "$INSTDIR\current.json"
InstallDir "$LOCALAPPDATA\Programs\Linger"
InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"
; Where installs from before the rename put the app, and the app id they
; named "Open at login" after. Only the upgrade below reads them.
!define LEGACY_INSTDIR "$LOCALAPPDATA\Programs\Simplex"
!define LEGACY_APP_ID "ai.simplex.desktop.preview"
!define APP_ID "com.simplexai.linger.desktop.preview"
!define RUN_KEY "Software\Microsoft\Windows\CurrentVersion\Run"
RequestExecutionLevel user
; Use zlib without datablock deduplication: single-threaded LZMA spends
; minutes re-compressing bundled archives, and datablock optimization scans
; quadratically across the thousands of files in computer-tools.
SetCompressor zlib
SetDatablockOptimize off

VIProductVersion "${NUMERIC_VERSION}.0"
VIAddVersionKey "ProductName" "Linger"
VIAddVersionKey "FileDescription" "Linger Setup"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "CompanyName" "Linger"
VIAddVersionKey "LegalCopyright" "Linger"

!define MUI_ICON "${STAGE}\resources\linger.ico"
!define MUI_UNICON "${STAGE}\resources\linger.ico"
!define MUI_WELCOMEFINISHPAGE_BITMAP "linger-nsis-sidebar-164x314.bmp"
!define MUI_WELCOMEFINISHPAGE_BITMAP_STRETCH "AspectFitHeight"
!define MUI_HEADERIMAGE
!define MUI_HEADERIMAGE_RIGHT
!define MUI_HEADERIMAGE_BITMAP "linger-nsis-header-150x57.bmp"
!define MUI_HEADERIMAGE_BITMAP_STRETCH "AspectFitHeight"
; The app's self-update runs this setup with /update /relaunch after it quit
; (updater.ts): the progress page alone, which closes when done (the finish
; page's MUI sets SetAutoClose true), then Linger starts. Unlike /S, the
; questions below stay visible. /S still installs without any window.
Var Updating
Var Relaunch
; Set when an update's fast-path wait expires or the user clicks Retry: forces
; the full --stop even during /update.
Var ForceFullStop
; Set once the install starts replacing files: the earlier app can no longer
; start after a failure.
Var Replacing
; Detected in .onInit from existing binaries and Uninstall DisplayVersion:
; "fresh", "upgrade", or "reinstall".
Var InstallMode
Var InstalledVersion
; Active app-<version> directory resolved from current.json (falling back to
; the highest valid semver app-* folder, then $INSTDIR for legacy flat
; installs, then ${VERSION_DIR} for fresh installs) so StopLinger and
; CloseLinger wait on the actually running version's binaries.
Var ActiveVersionDir
; Scratch slots written by ParseAppSemver for CompareAppSemverDirs.
Var SemverMajor
Var SemverMinor
Var SemverPatch
Var SemverPre

!define MUI_WELCOMEPAGE_TITLE ""
!define MUI_WELCOMEPAGE_TEXT ""
!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipWhenUpdating
!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowWelcome
!insertmacro MUI_PAGE_WELCOME
!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowProgress
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TITLE ""
!define MUI_FINISHPAGE_TEXT "$(FINISH_TEXT)"
!define MUI_FINISHPAGE_RUN "$INSTDIR\Linger.exe"
!define MUI_FINISHPAGE_RUN_TEXT "$(FINISH_RUN_TEXT)"
!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipWhenUpdating
!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowFinish
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "SimpChinese"

LangString SETUP_CAPTION ${LANG_ENGLISH} "Linger ${VERSION} Setup"
LangString WELCOME_TITLE_FRESH ${LANG_ENGLISH} "Install Linger ${VERSION}"
LangString WELCOME_TEXT_FRESH ${LANG_ENGLISH} "Linger will be installed for your user account. No administrator rights required.$\r$\n$\r$\nInstall location:$\r$\n$INSTDIR$\r$\n$\r$\nClick Install to continue, or Cancel to exit."
LangString WELCOME_BTN_FRESH ${LANG_ENGLISH} "&Install"
LangString WELCOME_TITLE_UPGRADE ${LANG_ENGLISH} "Update Linger to ${VERSION}"
LangString WELCOME_TEXT_UPGRADE ${LANG_ENGLISH} "Linger $InstalledVersion is already installed. Continuing will close the running app and update it while keeping all local chats, files, and settings.$\r$\n$\r$\nInstall location:$\r$\n$INSTDIR$\r$\n$\r$\nClick Update to continue, or Cancel to exit."
LangString WELCOME_TEXT_UPGRADE_UNKNOWN ${LANG_ENGLISH} "An existing installation of Linger was detected. Continuing will close the running app and update it while keeping all local chats, files, and settings.$\r$\n$\r$\nInstall location:$\r$\n$INSTDIR$\r$\n$\r$\nClick Update to continue, or Cancel to exit."
LangString WELCOME_BTN_UPGRADE ${LANG_ENGLISH} "&Update"
LangString WELCOME_TITLE_REINSTALL ${LANG_ENGLISH} "Reinstall Linger ${VERSION}"
LangString WELCOME_TEXT_REINSTALL ${LANG_ENGLISH} "Linger ${VERSION} is already installed. Continuing will close the running app and reinstall program files while keeping all local chats, files, and settings.$\r$\n$\r$\nInstall location:$\r$\n$INSTDIR$\r$\n$\r$\nClick Reinstall to continue, or Cancel to exit."
LangString WELCOME_BTN_REINSTALL ${LANG_ENGLISH} "&Reinstall"
LangString PROGRESS_TITLE_FRESH ${LANG_ENGLISH} "Installing Linger"
LangString PROGRESS_SUB_FRESH ${LANG_ENGLISH} "Please wait while Linger ${VERSION} is being installed..."
LangString PROGRESS_TITLE_UPDATING ${LANG_ENGLISH} "Updating Linger"
LangString PROGRESS_SUB_UPDATING ${LANG_ENGLISH} "Updating Linger to ${VERSION}..."
LangString PROGRESS_SUB_UPGRADING ${LANG_ENGLISH} "Please wait while Linger updates to ${VERSION}..."
LangString PROGRESS_TITLE_REINSTALL ${LANG_ENGLISH} "Reinstalling Linger"
LangString PROGRESS_SUB_REINSTALL ${LANG_ENGLISH} "Please wait while Linger ${VERSION} is being reinstalled..."
LangString FINISH_TITLE_FRESH ${LANG_ENGLISH} "Linger ${VERSION} is installed"
LangString FINISH_TITLE_UPGRADE ${LANG_ENGLISH} "Linger updated to ${VERSION}"
LangString FINISH_TITLE_REINSTALL ${LANG_ENGLISH} "Linger ${VERSION} is reinstalled"
LangString FINISH_TEXT ${LANG_ENGLISH} "Linger is ready on your computer. Click Finish to close Setup."
LangString FINISH_RUN_TEXT ${LANG_ENGLISH} "Launch Linger"
!include "win-installer-zh-CN.nsh"

Function .onInit
  ${GetParameters} $0
  ClearErrors
  ${GetOptions} $0 "/update" $1
  IfErrors +2
  StrCpy $Updating 1
  ClearErrors
  ${GetOptions} $0 "/relaunch" $1
  IfErrors +2
  StrCpy $Relaunch 1

  StrCpy $InstallMode "fresh"
  StrCpy $InstalledVersion ""
  IfFileExists "$INSTDIR\Linger.exe" detect_current
  IfFileExists "${LEGACY_INSTDIR}\Linger.exe" detect_legacy
  Goto init_done

  detect_current:
  ClearErrors
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
  IfErrors mark_upgrade_unknown
  StrCmp $0 "$INSTDIR" 0 mark_upgrade_unknown
  ClearErrors
  ReadRegStr $InstalledVersion HKCU "${UNINSTALL_KEY}" "DisplayVersion"
  IfErrors mark_upgrade_unknown
  StrCmp $InstalledVersion "" mark_upgrade_unknown
  StrCmp $InstalledVersion "${VERSION}" mark_reinstall
  StrCpy $InstallMode "upgrade"
  Goto init_done

  mark_reinstall:
  StrCpy $InstallMode "reinstall"
  Goto init_done

  detect_legacy:
  mark_upgrade_unknown:
  StrCpy $InstalledVersion ""
  StrCpy $InstallMode "upgrade"

  init_done:
FunctionEnd

Function ShowWelcome
  GetDlgItem $0 $HWNDPARENT 1
  StrCmp $InstallMode "reinstall" mode_reinstall
  StrCmp $InstallMode "upgrade" mode_upgrade

  SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_FRESH)"
  SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_FRESH)"
  SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_FRESH)"
  Goto done

  mode_upgrade:
  SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_UPGRADE)"
  SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_UPGRADE)"
  StrCmp $InstalledVersion "" upgrade_unknown
  SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_UPGRADE)"
  Goto done

  upgrade_unknown:
  SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_UPGRADE_UNKNOWN)"
  Goto done

  mode_reinstall:
  SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_REINSTALL)"
  SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_REINSTALL)"
  SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_REINSTALL)"

  done:
FunctionEnd

Function ShowProgress
  StrCmp $Updating 1 0 check_mode
  !insertmacro MUI_HEADER_TEXT "$(PROGRESS_TITLE_UPDATING)" "$(PROGRESS_SUB_UPDATING)"
  Goto done

  check_mode:
  StrCmp $InstallMode "reinstall" mode_reinstall
  StrCmp $InstallMode "upgrade" mode_upgrade
  !insertmacro MUI_HEADER_TEXT "$(PROGRESS_TITLE_FRESH)" "$(PROGRESS_SUB_FRESH)"
  Goto done

  mode_upgrade:
  !insertmacro MUI_HEADER_TEXT "$(PROGRESS_TITLE_UPDATING)" "$(PROGRESS_SUB_UPGRADING)"
  Goto done

  mode_reinstall:
  !insertmacro MUI_HEADER_TEXT "$(PROGRESS_TITLE_REINSTALL)" "$(PROGRESS_SUB_REINSTALL)"

  done:
FunctionEnd

Function ShowFinish
  StrCmp $InstallMode "reinstall" mode_reinstall
  StrCmp $InstallMode "upgrade" mode_upgrade
  SendMessage $mui.FinishPage.Title ${WM_SETTEXT} 0 "STR:$(FINISH_TITLE_FRESH)"
  Goto done

  mode_upgrade:
  SendMessage $mui.FinishPage.Title ${WM_SETTEXT} 0 "STR:$(FINISH_TITLE_UPGRADE)"
  Goto done

  mode_reinstall:
  SendMessage $mui.FinishPage.Title ${WM_SETTEXT} 0 "STR:$(FINISH_TITLE_REINSTALL)"

  done:
FunctionEnd

Function SkipWhenUpdating
  StrCmp $Updating 1 0 +2
  Abort
FunctionEnd

; A running Linger or bundled Computer helper holds its files open. Probe
; helpers in the active installed version folder and every versioned app-*
; directory non-destructively (append-mode open fails on running images without
; deleting them) before deleting outer Linger.exe, so canceling never breaks an
; existing install and Linger.exe stays available for fallback --stop.
!define CUA_DRIVER_EXE "$ActiveVersionDir\resources\cli\computer-tools\cua\cua-driver.exe"
!define COMPUTER_DAEMON_EXE "$ActiveVersionDir\resources\computer\linger-computer-daemon.exe"
!define VERSION_EXE "$ActiveVersionDir\Linger.exe"

; Pushes "1" if the top-of-stack string is non-empty and consists solely of
; ASCII digits '0'-'9', otherwise "0".
!macro IS_ALL_DIGITS UN
Function ${UN}IsAllDigits
  Exch $0
  Push $1
  Push $2
  Push $3
  StrLen $1 $0
  IntCmp $1 0 not_digits not_digits 0
  StrCpy $2 0
  digit_loop:
  IntCmp $2 $1 is_digits 0 is_digits
  StrCpy $3 $0 1 $2
  StrCmp $3 "0" digit_next
  StrCmp $3 "1" digit_next
  StrCmp $3 "2" digit_next
  StrCmp $3 "3" digit_next
  StrCmp $3 "4" digit_next
  StrCmp $3 "5" digit_next
  StrCmp $3 "6" digit_next
  StrCmp $3 "7" digit_next
  StrCmp $3 "8" digit_next
  StrCmp $3 "9" digit_next
  Goto not_digits
  digit_next:
  IntOp $2 $2 + 1
  Goto digit_loop
  is_digits:
  StrCpy $0 "1"
  Goto digits_done
  not_digits:
  StrCpy $0 "0"
  digits_done:
  Pop $3
  Pop $2
  Pop $1
  Exch $0
FunctionEnd
!macroend
!insertmacro IS_ALL_DIGITS ""
!insertmacro IS_ALL_DIGITS "un."

; Compares two unsigned decimal strings (Push a, Push b -> Pop result):
; "1" if a < b, "2" if a == b, "3" if a > b. Strips leading zeros and compares
; length then ordinal code units so arbitrarily large integers never overflow.
!macro COMPARE_UINT_STRINGS UN
Function ${UN}CompareUintStrings
  Exch $1
  Exch
  Exch $0
  Push $2
  Push $3

  strip_a:
  StrCpy $2 $0 1
  StrCmp $2 "0" 0 strip_b
  StrCpy $0 $0 "" 1
  Goto strip_a

  strip_b:
  StrCpy $2 $1 1
  StrCmp $2 "0" 0 cmp_len
  StrCpy $1 $1 "" 1
  Goto strip_b

  cmp_len:
  StrLen $2 $0
  StrLen $3 $1
  IntCmp $2 $3 cmp_ord is_less is_greater

  cmp_ord:
  StrCmpS $0 $1 is_equal
  System::Call 'kernel32::CompareStringOrdinal(w r0, i -1, w r1, i -1, i 0) i .r2'
  IntCmp $2 3 is_greater is_less is_greater

  is_less:
  StrCpy $0 "1"
  Goto done
  is_equal:
  StrCpy $0 "2"
  Goto done
  is_greater:
  StrCpy $0 "3"

  done:
  Pop $3
  Pop $2
  Exch $0
  Exch
  Pop $1
FunctionEnd
!macroend
!insertmacro COMPARE_UINT_STRINGS ""
!insertmacro COMPARE_UINT_STRINGS "un."

; Strips an optional collision-disambiguating timestamp suffix (-<10+ digits>
; or -<10+ digits>-<digits>) from the prerelease tail of an app-* directory
; name so SemVer precedence matches Go's ExtractVersionFromAppDir.
!macro STRIP_COLLISION_SUFFIX UN
Function ${UN}StripCollisionSuffix
  Exch $0
  Push $1
  Push $2
  Push $3
  Push $4
  Push $5
  Push $6

  ; Entire suffix is a >=10-digit timestamp on a stable release (app-0.2.9-1700000000000).
  Push $0
  Call ${UN}IsAllDigits
  Pop $1
  StrCmp $1 "1" 0 find_last_dash
  StrLen $1 $0
  IntCmp $1 10 strip_empty find_last_dash strip_empty

  find_last_dash:
  StrLen $1 $0
  IntOp $1 $1 - 1
  dash_loop_1:
  IntCmp $1 0 strip_done strip_done 0
  StrCpy $2 $0 1 $1
  StrCmp $2 "-" got_dash_1
  IntOp $1 $1 - 1
  Goto dash_loop_1

  got_dash_1:
  StrCpy $2 $0 $1 0
  IntOp $3 $1 + 1
  StrCpy $3 $0 "" $3
  Push $3
  Call ${UN}IsAllDigits
  Pop $4
  StrCmp $4 "1" 0 strip_done
  StrLen $4 $3
  ; Trailing -<10+ digits> (e.g. canary.10-1700000000000 -> canary.10).
  IntCmp $4 10 strip_to_left check_counter_suffix strip_to_left

  check_counter_suffix:
  ; Trailing -<digits> counter after a >=10-digit timestamp:
  ; check if left part itself is >=10 digits (1700000000000-1 -> "")...
  Push $2
  Call ${UN}IsAllDigits
  Pop $4
  StrCmp $4 "1" 0 find_prev_dash
  StrLen $4 $2
  IntCmp $4 10 strip_empty find_prev_dash strip_empty

  find_prev_dash:
  ; ...or ends with -<10+ digits> (canary.10-1700000000000-1 -> canary.10).
  StrLen $1 $2
  IntOp $1 $1 - 1
  dash_loop_2:
  IntCmp $1 0 strip_done strip_done 0
  StrCpy $5 $2 1 $1
  StrCmp $5 "-" got_dash_2
  IntOp $1 $1 - 1
  Goto dash_loop_2

  got_dash_2:
  StrCpy $5 $2 $1 0
  IntOp $6 $1 + 1
  StrCpy $6 $2 "" $6
  Push $6
  Call ${UN}IsAllDigits
  Pop $4
  StrCmp $4 "1" 0 strip_done
  StrLen $4 $6
  IntCmp $4 10 0 strip_done 0
  StrCpy $0 $5
  Goto strip_done

  strip_to_left:
  StrCpy $0 $2
  Goto strip_done

  strip_empty:
  StrCpy $0 ""

  strip_done:
  Pop $6
  Pop $5
  Pop $4
  Pop $3
  Pop $2
  Pop $1
  Exch $0
FunctionEnd
!macroend
!insertmacro STRIP_COLLISION_SUFFIX ""
!insertmacro STRIP_COLLISION_SUFFIX "un."

; Validates an app-<major>.<minor>.<patch>[-<pre>] directory name and populates
; $SemverMajor, $SemverMinor, $SemverPatch, and $SemverPre. Pushes "1" on
; success or "0" on invalid input.
!macro PARSE_APP_SEMVER UN
Function ${UN}ParseAppSemver
  Exch $0
  Push $1
  Push $2
  Push $3
  Push $4
  Push $5

  StrCpy $1 $0 4
  StrCmpS $1 "app-" 0 parse_invalid
  StrCpy $0 $0 "" 4
  StrLen $1 $0
  IntCmp $1 5 0 parse_invalid 0

  ; Reject path separators, traversal, and whitespace anywhere in the suffix.
  StrCpy $2 0
  safety_loop:
  IntCmp $2 $1 parse_major 0 parse_major
  StrCpy $3 $0 1 $2
  StrCmp $3 "\" parse_invalid
  StrCmp $3 "/" parse_invalid
  StrCmp $3 " " parse_invalid
  StrCmp $3 "$\t" parse_invalid
  StrCpy $3 $0 2 $2
  StrCmp $3 ".." parse_invalid
  IntOp $2 $2 + 1
  Goto safety_loop

  parse_major:
  StrCpy $2 0
  major_loop:
  IntCmp $2 $1 parse_invalid 0 parse_invalid
  StrCpy $3 $0 1 $2
  StrCmp $3 "." got_major
  IntOp $2 $2 + 1
  Goto major_loop

  got_major:
  IntCmp $2 0 parse_invalid parse_invalid 0
  StrCpy $SemverMajor $0 $2 0
  Push $SemverMajor
  Call ${UN}IsAllDigits
  Pop $5
  StrCmp $5 "1" 0 parse_invalid
  IntOp $2 $2 + 1
  StrCpy $4 $2

  minor_loop:
  IntCmp $2 $1 parse_invalid 0 parse_invalid
  StrCpy $3 $0 1 $2
  StrCmp $3 "." got_minor
  IntOp $2 $2 + 1
  Goto minor_loop

  got_minor:
  IntOp $5 $2 - $4
  IntCmp $5 0 parse_invalid parse_invalid 0
  StrCpy $SemverMinor $0 $5 $4
  Push $SemverMinor
  Call ${UN}IsAllDigits
  Pop $5
  StrCmp $5 "1" 0 parse_invalid
  IntOp $2 $2 + 1
  StrCpy $4 $2

  patch_loop:
  IntCmp $2 $1 got_patch 0 got_patch
  StrCpy $3 $0 1 $2
  StrCmp $3 "-" got_patch
  IntOp $2 $2 + 1
  Goto patch_loop

  got_patch:
  IntOp $5 $2 - $4
  IntCmp $5 0 parse_invalid parse_invalid 0
  StrCpy $SemverPatch $0 $5 $4
  Push $SemverPatch
  Call ${UN}IsAllDigits
  Pop $5
  StrCmp $5 "1" 0 parse_invalid

  IntCmp $2 $1 parse_no_pre 0 parse_no_pre
  IntOp $2 $2 + 1
  StrCpy $SemverPre $0 "" $2
  StrCmp $SemverPre "" parse_invalid
  Push $SemverPre
  Call ${UN}StripCollisionSuffix
  Pop $SemverPre
  StrCmp $SemverPre "" parse_valid
  StrCpy $3 $SemverPre 1 0
  StrCmp $3 "." parse_invalid
  StrCmp $3 "-" parse_invalid
  StrCpy $3 $SemverPre 1 -1
  StrCmp $3 "." parse_invalid
  Goto parse_valid

  parse_no_pre:
  StrCpy $SemverPre ""

  parse_valid:
  StrCpy $0 "1"
  Goto parse_done

  parse_invalid:
  StrCpy $0 "0"

  parse_done:
  Pop $5
  Pop $4
  Pop $3
  Pop $2
  Pop $1
  Exch $0
FunctionEnd
!macroend
!insertmacro PARSE_APP_SEMVER ""
!insertmacro PARSE_APP_SEMVER "un."

; Compares two app-* directory names using SemVer 2.0.0 precedence plus
; lexicographical dir-name tie-break (matching Go's ResolveActiveVersionDir).
; Stack: Push candidate, Push best -> Pop "1" if candidate > best, else "0".
!macro COMPARE_APP_SEMVER_DIRS UN
Function ${UN}CompareAppSemverDirs
  Exch $1
  Exch
  Exch $0
  Push $2
  Push $3
  Push $4
  Push $5
  Push $6
  Push $7
  Push $8
  Push $9

  Push $0
  Call ${UN}ParseAppSemver
  Pop $6
  StrCmp $6 "1" 0 cmp_false
  StrCpy $2 $SemverMajor
  StrCpy $3 $SemverMinor
  StrCpy $4 $SemverPatch
  StrCpy $5 $SemverPre

  Push $1
  Call ${UN}ParseAppSemver
  Pop $6
  StrCmp $6 "1" 0 cmp_true

  Push $2
  Push $SemverMajor
  Call ${UN}CompareUintStrings
  Pop $6
  IntCmp $6 2 cmp_minor cmp_false cmp_true

  cmp_minor:
  Push $3
  Push $SemverMinor
  Call ${UN}CompareUintStrings
  Pop $6
  IntCmp $6 2 cmp_patch cmp_false cmp_true

  cmp_patch:
  Push $4
  Push $SemverPatch
  Call ${UN}CompareUintStrings
  Pop $6
  IntCmp $6 2 cmp_pre cmp_false cmp_true

  cmp_pre:
  StrCpy $6 $SemverPre
  StrCmp $5 "" 0 pre_a_nonempty
  StrCmp $6 "" cmp_tiebreak cmp_true

  pre_a_nonempty:
  StrCmp $6 "" cmp_false

  pre_token_loop:
  ; Extract next dot-separated token from $5 -> $7, advancing $5.
  StrLen $2 $5
  StrCpy $3 0
  tok_a_scan:
  IntCmp $3 $2 tok_a_end 0 tok_a_end
  StrCpy $4 $5 1 $3
  StrCmp $4 "." tok_a_dot
  IntOp $3 $3 + 1
  Goto tok_a_scan
  tok_a_dot:
  StrCpy $7 $5 $3 0
  IntOp $3 $3 + 1
  StrCpy $5 $5 "" $3
  Goto tok_b_init
  tok_a_end:
  StrCpy $7 $5
  StrCpy $5 ""

  tok_b_init:
  ; Extract next dot-separated token from $6 -> $8, advancing $6.
  StrLen $2 $6
  StrCpy $3 0
  tok_b_scan:
  IntCmp $3 $2 tok_b_end 0 tok_b_end
  StrCpy $4 $6 1 $3
  StrCmp $4 "." tok_b_dot
  IntOp $3 $3 + 1
  Goto tok_b_scan
  tok_b_dot:
  StrCpy $8 $6 $3 0
  IntOp $3 $3 + 1
  StrCpy $6 $6 "" $3
  Goto tok_compare
  tok_b_end:
  StrCpy $8 $6
  StrCpy $6 ""

  tok_compare:
  StrCmpS $7 $8 tok_next_check
  Push $7
  Call ${UN}IsAllDigits
  Pop $9
  Push $8
  Call ${UN}IsAllDigits
  Pop $2
  StrCmp $9 "1" 0 tok_a_alpha
  StrCmp $2 "1" 0 cmp_false
  Push $7
  Push $8
  Call ${UN}CompareUintStrings
  Pop $9
  IntCmp $9 2 tok_next_check cmp_false cmp_true

  tok_a_alpha:
  StrCmp $2 "1" cmp_true
  System::Call 'kernel32::CompareStringOrdinal(w r7, i -1, w r8, i -1, i 0) i .r9'
  IntCmp $9 2 tok_next_check cmp_false cmp_true

  tok_next_check:
  StrCmp $5 "" 0 pre_a_more
  StrCmp $6 "" cmp_tiebreak cmp_false
  pre_a_more:
  StrCmp $6 "" cmp_true pre_token_loop

  cmp_tiebreak:
  System::Call 'kernel32::CompareStringOrdinal(w r0, i -1, w r1, i -1, i 0) i .r9'
  IntCmp $9 3 cmp_true cmp_false cmp_true

  cmp_true:
  StrCpy $0 "1"
  Goto cmp_done

  cmp_false:
  StrCpy $0 "0"

  cmp_done:
  Pop $9
  Pop $8
  Pop $7
  Pop $6
  Pop $5
  Pop $4
  Pop $3
  Pop $2
  Exch $0
  Exch
  Pop $1
FunctionEnd
!macroend
!insertmacro COMPARE_APP_SEMVER_DIRS ""
!insertmacro COMPARE_APP_SEMVER_DIRS "un."

; Resolves the currently active version folder from $INSTDIR\current.json
; ("dir":"app-<version>"), validating that it is a single safe app-* folder
; name with an existing Linger.exe. When current.json is missing, truncated,
; corrupt, or points to a missing folder, falls back to scanning $INSTDIR\app-*
; for the highest valid SemVer folder containing Linger.exe (matching Go's
; ResolveActiveVersionDir), then to $INSTDIR for legacy flat installs, and
; finally to ${VERSION_DIR} for fresh installs.
!macro RESOLVE_ACTIVE_VERSION_DIR UN
Function ${UN}ResolveActiveVersionDir
  Push $4
  Push $5
  Push $6
  Push $7
  Push $8
  Push $9
  StrCpy $ActiveVersionDir "${VERSION_DIR}"
  IfFileExists "${CURRENT_POINTER}" read_pointer scan_app_dirs

  read_pointer:
  ClearErrors
  FileOpen $4 "${CURRENT_POINTER}" r
  IfErrors scan_app_dirs

  read_pointer_line:
  ClearErrors
  FileRead $4 $5
  IfErrors read_pointer_eof
  StrLen $6 $5
  StrCpy $7 0

  find_key:
  IntCmp $7 $6 read_pointer_line 0 read_pointer_line
  StrCpy $8 $5 5 $7
  StrCmpS $8 '"dir"' found_key
  IntOp $7 $7 + 1
  Goto find_key

  found_key:
  IntOp $7 $7 + 5
  skip_ws_colon:
  IntCmp $7 $6 read_pointer_eof 0 read_pointer_eof
  StrCpy $8 $5 1 $7
  StrCmp $8 " " +2
  StrCmp $8 "$\t" 0 check_colon
  IntOp $7 $7 + 1
  Goto skip_ws_colon

  check_colon:
  StrCmp $8 ":" 0 read_pointer_eof
  IntOp $7 $7 + 1

  skip_ws_val:
  IntCmp $7 $6 read_pointer_eof 0 read_pointer_eof
  StrCpy $8 $5 1 $7
  StrCmp $8 " " +2
  StrCmp $8 "$\t" 0 check_quote
  IntOp $7 $7 + 1
  Goto skip_ws_val

  check_quote:
  StrCmp $8 '"' 0 read_pointer_eof
  IntOp $7 $7 + 1
  StrCpy $9 ""

  read_val:
  IntCmp $7 $6 read_pointer_eof 0 read_pointer_eof
  StrCpy $8 $5 1 $7
  StrCmp $8 '"' got_val
  StrCmp $8 '\' read_pointer_eof
  StrCmp $8 '/' read_pointer_eof
  StrCpy $9 "$9$8"
  IntOp $7 $7 + 1
  Goto read_val

  got_val:
  ; Require a closing '}' before EOF so truncated current.json falls back.
  IntOp $7 $7 + 1
  find_close_brace_line:
  IntCmp $7 $6 read_close_brace_next 0 read_close_brace_next
  StrCpy $8 $5 1 $7
  StrCmp $8 "}" found_close_brace
  IntOp $7 $7 + 1
  Goto find_close_brace_line

  read_close_brace_next:
  ClearErrors
  FileRead $4 $5
  IfErrors read_pointer_eof
  StrLen $6 $5
  StrCpy $7 0
  Goto find_close_brace_line

  found_close_brace:
  FileClose $4
  StrCpy $8 $9 4
  StrCmpS $8 "app-" 0 scan_app_dirs
  StrLen $6 $9
  IntCmp $6 5 0 scan_app_dirs 0
  StrCpy $7 0

  check_dotdot:
  IntCmp $7 $6 check_pointer_exists 0 check_pointer_exists
  StrCpy $8 $9 2 $7
  StrCmp $8 ".." scan_app_dirs
  IntOp $7 $7 + 1
  Goto check_dotdot

  check_pointer_exists:
  IfFileExists "$INSTDIR\$9\Linger.exe" 0 scan_app_dirs
  StrCpy $ActiveVersionDir "$INSTDIR\$9"
  Goto resolve_done

  read_pointer_eof:
  FileClose $4

  scan_app_dirs:
  StrCpy $9 ""
  ClearErrors
  FindFirst $4 $5 "$INSTDIR\app-*"
  IfErrors scan_done

  scan_loop:
  StrCmp $5 "" scan_close
  IfFileExists "$INSTDIR\$5\Linger.exe" 0 scan_next
  Push $5
  Call ${UN}ParseAppSemver
  Pop $6
  StrCmp $6 "1" 0 scan_next
  StrCmp $9 "" 0 scan_compare
  StrCpy $9 $5
  Goto scan_next

  scan_compare:
  Push $5
  Push $9
  Call ${UN}CompareAppSemverDirs
  Pop $6
  StrCmp $6 "1" 0 scan_next
  StrCpy $9 $5

  scan_next:
  ClearErrors
  FindNext $4 $5
  IfErrors scan_close
  Goto scan_loop

  scan_close:
  FindClose $4

  scan_done:
  StrCmp $9 "" check_flat_fallback
  StrCpy $ActiveVersionDir "$INSTDIR\$9"
  Goto resolve_done

  check_flat_fallback:
  IfFileExists "$INSTDIR\Linger.exe" 0 resolve_done
  StrCpy $ActiveVersionDir "$INSTDIR"

  resolve_done:
  Pop $9
  Pop $8
  Pop $7
  Pop $6
  Pop $5
  Pop $4
FunctionEnd
!macroend
!insertmacro RESOLVE_ACTIVE_VERSION_DIR ""
!insertmacro RESOLVE_ACTIVE_VERSION_DIR "un."

; Non-destructively probes Linger.exe and bundled Computer helpers across
; $ActiveVersionDir, ${VERSION_DIR}, and every existing $INSTDIR\app-* folder.
; Pushes "1" if any executable is locked, otherwise "0".
!macro PROBE_APP_LOCKS UN
Function ${UN}ProbeAppLocks
  Push $0
  Push $3
  Push $4
  Push $5
  StrCpy $0 "0"

  ClearErrors
  IfFileExists "${CUA_DRIVER_EXE}" 0 +4
  FileOpen $3 "${CUA_DRIVER_EXE}" a
  IfErrors probe_locked
  FileClose $3
  IfFileExists "${COMPUTER_DAEMON_EXE}" 0 +4
  FileOpen $3 "${COMPUTER_DAEMON_EXE}" a
  IfErrors probe_locked
  FileClose $3
  IfFileExists "${VERSION_EXE}" 0 +4
  FileOpen $3 "${VERSION_EXE}" a
  IfErrors probe_locked
  FileClose $3
  IfFileExists "${VERSION_DIR}\Linger.exe" 0 +4
  FileOpen $3 "${VERSION_DIR}\Linger.exe" a
  IfErrors probe_locked
  FileClose $3

  ClearErrors
  FindFirst $4 $5 "$INSTDIR\app-*"
  IfErrors probe_done

  probe_loop:
  StrCmp $5 "" probe_find_done
  ClearErrors
  IfFileExists "$INSTDIR\$5\resources\cli\computer-tools\cua\cua-driver.exe" 0 +4
  FileOpen $3 "$INSTDIR\$5\resources\cli\computer-tools\cua\cua-driver.exe" a
  IfErrors probe_find_locked
  FileClose $3
  IfFileExists "$INSTDIR\$5\resources\computer\linger-computer-daemon.exe" 0 +4
  FileOpen $3 "$INSTDIR\$5\resources\computer\linger-computer-daemon.exe" a
  IfErrors probe_find_locked
  FileClose $3
  IfFileExists "$INSTDIR\$5\Linger.exe" 0 +4
  FileOpen $3 "$INSTDIR\$5\Linger.exe" a
  IfErrors probe_find_locked
  FileClose $3
  ClearErrors
  FindNext $4 $5
  IfErrors probe_find_done
  Goto probe_loop

  probe_find_locked:
  FindClose $4
  Goto probe_locked

  probe_find_done:
  FindClose $4
  Goto probe_done

  probe_locked:
  StrCpy $0 "1"

  probe_done:
  Pop $5
  Pop $4
  Pop $3
  Exch $0
FunctionEnd
!macroend
!insertmacro PROBE_APP_LOCKS ""
!insertmacro PROBE_APP_LOCKS "un."

!macro CLOSE_LINGER UN
Function ${UN}CloseLinger
  Call ${UN}ResolveActiveVersionDir
  retry:
  ClearErrors
  Call ${UN}ProbeAppLocks
  Pop $3
  StrCmp $3 "1" locked
  ClearErrors
  IfFileExists "$INSTDIR\Linger.exe" 0 done
  Delete "$INSTDIR\Linger.exe"
  IfErrors 0 done
  locked:
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "Linger is running. Quit it from its icon in the notification area, then select Retry." IDRETRY again
  Abort
  again:
!if "${UN}" == ""
  StrCpy $ForceFullStop 1
!endif
  Call ${UN}StopLinger
  Goto retry
  done:
FunctionEnd
!macroend
!insertmacro CLOSE_LINGER ""
!insertmacro CLOSE_LINGER "un."

; An install from before the rename lives in another folder: close it and
; remove that folder (the app's data is elsewhere), and carry "Open at login"
; over to the new app id and folder.
Function RemoveLegacyInstall
  retry:
  ClearErrors
  IfFileExists "${LEGACY_INSTDIR}\Linger.exe" 0 removed
  Delete "${LEGACY_INSTDIR}\Linger.exe"
  IfErrors 0 removed
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "Linger is running. Quit it from its icon in the notification area, then select Retry." IDRETRY retry
  Abort
  removed:
  RMDir /r "${LEGACY_INSTDIR}"
  ClearErrors
  ReadRegStr $0 HKCU "${RUN_KEY}" "${LEGACY_APP_ID}"
  IfErrors done
  WriteRegStr HKCU "${RUN_KEY}" "${APP_ID}" '"$INSTDIR\Linger.exe" --background'
  DeleteRegValue HKCU "${RUN_KEY}" "${LEGACY_APP_ID}"
  done:
FunctionEnd

; Uninstalling, and manual installs over an earlier release, stop what Linger
; runs so nothing keeps running or holds a file: a running Linger quits
; (index.ts), then an installer script, run by the app's own Node, stops the
; installation manager and the services of the local installation (TeamHub,
; web, node-services, LiveKit, PostgreSQL). Self-updates (/update) skip that
; initial --stop after --quit so warm external-Node services stay up for the
; new version's in-place resume; if Linger.exe is still locked after waiting
; (such as upgrading from an earlier release whose services ran on Linger.exe),
; StopLinger falls back once to --stop before CloseLinger prompts, and Retry
; always forces --stop. The script ends on its own after a time limit. An
; install goes on whatever it reports, and Linger starts the services again.
; An uninstall that cannot stop them asks to retry; cancelled (or silent), it
; fails with exit code 1 and removes nothing, so it can be run again. Data
; stays either way.
!define INSTALLER_SCRIPT "$INSTDIR\resources\app\dist\installer\installer.js"
; Written by every install since --quit and --stop: an earlier Linger.exe
; starts on --quit instead of quitting, and its script has no --stop.
!define STOP_MARKER "$INSTDIR\resources\stops-services"
; $R0 is the installer script that stops the services.
!macro STOP_LINGER UN
Function ${UN}StopLinger
  Call ${UN}ResolveActiveVersionDir
!if "${UN}" == ""
  StrCpy $2 0
!endif
  IfFileExists "$INSTDIR\Linger.exe" 0 done
  IfFileExists "${STOP_MARKER}" 0 stop
  ; Without a running Linger this exits at once. `--keep-services` keeps
  ; `/update` services warm and avoids racing setup/uninstaller `--stop`;
  ; earlier releases without `--keep-services` still match `--quit`.
  ExecWait '"$INSTDIR\Linger.exe" --quit --keep-services'
!if "${UN}" == ""
  StrCmp $Updating 1 0 stop
  StrCmp $ForceFullStop 1 stop 0
  StrCpy $2 1
  DetailPrint "Waiting for Linger to close before updating..."
  Goto wait_start
!endif
  stop:
  IfFileExists "$R0" 0 stopped
  DetailPrint "Stopping Linger on this computer..."
  System::Call 'Kernel32::SetEnvironmentVariable(t "ELECTRON_RUN_AS_NODE", t "1")'
  nsExec::ExecToLog '"$INSTDIR\Linger.exe" "$R0" --instance desktop --stop'
  Pop $0
  System::Call 'Kernel32::SetEnvironmentVariable(t "ELECTRON_RUN_AS_NODE", n)'
  StrCmp $0 "0" stopped
  DetailPrint "Some of Linger's services may still be running."
!if "${UN}" == "un."
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "Linger couldn't stop all of its services. Close Linger and try again." /SD IDCANCEL IDRETRY stop
  SetErrorLevel 1
  Abort
!endif
  stopped:
  ; Only a release that was asked to quit is waited for; a running earlier
  ; one never exits on its own and CloseLinger asks at once.
  IfFileExists "${STOP_MARKER}" 0 done
!if "${UN}" == ""
  wait_start:
!endif
  ; The app takes a moment to quit; CloseLinger asks after that. Probe bundled
  ; helpers non-destructively first so Linger.exe and helpers stay intact if
  ; fallback --stop runs or the user cancels.
  StrCpy $1 0
  wait:
  ClearErrors
  Call ${UN}ProbeAppLocks
  Pop $3
  StrCmp $3 "1" wait_locked
  ClearErrors
  Delete "$INSTDIR\Linger.exe"
  IfErrors 0 done
  wait_locked:
  IntOp $1 $1 + 1
!if "${UN}" == ""
  IntCmp $1 20 wait_expired
!else
  IntCmp $1 20 done
!endif
  Sleep 500
  Goto wait
!if "${UN}" == ""
  wait_expired:
  ; Self-update skipped the full stop so warm services stay up; if
  ; Linger.exe is still locked (for example upgrading from an earlier
  ; release whose services ran on Linger.exe), fall back once to the full
  ; stop before CloseLinger prompts the user.
  StrCmp $2 1 0 done
  StrCpy $2 0
  StrCpy $ForceFullStop 1
  DetailPrint "Linger is still in use; stopping local services before updating..."
  Goto stop
!endif
  done:
FunctionEnd
!macroend
!insertmacro STOP_LINGER ""
!insertmacro STOP_LINGER "un."

; An earlier release's services are stopped by this release's script, run
; by that release's Linger.exe: an earlier script may not stop them (one
; before --stop has none; 0.1.2's left TeamHub, web and node-services
; running). A running app of a release without the marker is left to
; CloseLinger.
Function StopEarlierLinger
  IfFileExists "$INSTDIR\Linger.exe" 0 done
  Call ResolveActiveVersionDir
  InitPluginsDir
  File "/oname=$PLUGINSDIR\stop.mjs" "${STAGE}\resources\app\dist\installer\installer.js"
  ; The temporary script reads distribution.json beside itself. Use the
  ; installed release's pins, since those are the tools it started.
  IfFileExists "$ActiveVersionDir\resources\app\dist\installer\distribution.json" 0 check_flat_dist
  CopyFiles /SILENT "$ActiveVersionDir\resources\app\dist\installer\distribution.json" "$PLUGINSDIR"
  Goto run_stop
  check_flat_dist:
  IfFileExists "$INSTDIR\resources\app\dist\installer\distribution.json" 0 +2
  CopyFiles /SILENT "$INSTDIR\resources\app\dist\installer\distribution.json" "$PLUGINSDIR"
  run_stop:
  StrCpy $R0 "$PLUGINSDIR\stop.mjs"
  Call StopLinger
  done:
FunctionEnd

Section "Linger"
  SetOutPath "$INSTDIR"
  Call StopEarlierLinger
  Call CloseLinger
  Call RemoveLegacyInstall
  ; Install into a versioned app-<version> folder so open handles inside older
  ; versions or legacy flat directories never block upgrades.
  StrCpy $Replacing 1
  RMDir /r "${VERSION_DIR}"
  SetOutPath "${VERSION_DIR}"
  ; Exclude pre-compressed archives from zlib compression so packaging and
  ; install avoid wasting CPU re-compressing and re-inflating them.
  File /r /x *.tar.gz /x *.tar.zst /x *.tgz /x *.zip "${STAGE}\*"
  SetOutPath "${VERSION_DIR}"
  SetCompress off
  File /nonfatal /r "${STAGE}\*.tar.gz"
  File /nonfatal /r "${STAGE}\*.tar.zst"
  File /nonfatal /r "${STAGE}\*.tgz"
  File /nonfatal /r "${STAGE}\*.zip"
  SetCompress auto
  ; Place the outer thin launcher and point current.json at app-${VERSION}.
  SetOutPath "$INSTDIR"
  CopyFiles /SILENT /FILESONLY "${VERSION_DIR}\resources\launcher\Linger.exe" "$INSTDIR\Linger.exe"
  FileOpen $0 "${CURRENT_POINTER}" w
  FileWrite $0 '{"schema":1,"version":"${VERSION}","dir":"${APP_DIR_NAME}"}$\n'
  FileClose $0
  ; Preserve root compatibility markers for legacy uninstallers and --quit probing.
  CreateDirectory "$INSTDIR\resources"
  FileOpen $0 "${STOP_MARKER}" w
  FileClose $0
  CreateDirectory "$INSTDIR\resources\app\dist\installer"
  FileOpen $0 "${INSTALLER_SCRIPT}" w
  FileWrite $0 '// Forwarded by Linger thin launcher to active app-<version>.$\n'
  FileClose $0
  ; Best-effort sweep of legacy flat runtime leftovers; locked files stay for
  ; idle startup GC without aborting installation.
  RMDir /r "$INSTDIR\locales"
  RMDir /r "$INSTDIR\resources\cli"
  RMDir /r "$INSTDIR\resources\computer"
  RMDir /r "$INSTDIR\resources\runtime"
  Delete "$INSTDIR\*.dll"
  Delete "$INSTDIR\*.pak"
  Delete "$INSTDIR\*.bin"
  Delete "$INSTDIR\*.dat"
  Delete "$INSTDIR\vk_swiftshader_icd.json"
  Delete "$INSTDIR\LICENSE"
  ClearErrors
  WriteUninstaller "$INSTDIR\Uninstall Linger.exe"
  ; The app writes its notification id into this shortcut (index.ts).
  CreateShortcut "$SMPROGRAMS\Linger.lnk" "$INSTDIR\Linger.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "Linger"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "Publisher" "Linger"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\Linger.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\Uninstall Linger.exe"'
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
SectionEnd

; Neither a silent install nor an update shows the finish page to start
; Linger from.
Function .onInstSuccess
  StrCmp $Relaunch 1 0 done
  Exec '"$INSTDIR\Linger.exe"'
  done:
FunctionEnd

; Runs after Cancel on a question, or Abort on a file that could not be
; written, once the person closes the window. An update that stopped before
; replacing files starts the earlier app again, which offers the update again;
; otherwise only this setup can bring Linger back.
Function .onInstFailed
  StrCmp $Updating 1 0 done
  StrCmp $Replacing 1 rerun
  IfFileExists "$INSTDIR\Linger.exe" 0 rerun
  MessageBox MB_OK|MB_ICONEXCLAMATION "Linger was not updated. It will start again and offer the update again." /SD IDOK
  StrCmp $Relaunch 1 0 done
  Exec '"$INSTDIR\Linger.exe"'
  Goto done
  rerun:
  MessageBox MB_OK|MB_ICONEXCLAMATION "Linger was not updated and cannot start until it is. Run this setup again to finish the update:$\r$\n$EXEPATH" /SD IDOK
  done:
FunctionEnd

Section "Uninstall"
  ; Settings, sign-in and logs stay in %APPDATA%\Linger, and the local
  ; installation (%USERPROFILE%\.simplexai) with its data.
  StrCpy $R0 "${INSTALLER_SCRIPT}"
  Call un.StopLinger
  Call un.CloseLinger
  Delete "$SMPROGRAMS\Linger.lnk"
  RMDir /r "$INSTDIR"
  DeleteRegKey HKCU "${UNINSTALL_KEY}"
  ; "Open at login", named after the app id (index.ts).
  DeleteRegValue HKCU "${RUN_KEY}" "${APP_ID}"
SectionEnd
