; Minimal NSIS helpers for Windows versioned `app-<version>` installations.
;
; Kept intentionally lightweight (no hand-rolled SemVer parser in NSIS):
;   - `ResolveActiveVersionDir` reads `$INSTDIR\current.json` (validating
;     `"schema":1` and a safe single-segment `"dir":"app-..."`) and falls back
;     to the first valid `$INSTDIR\app-*` directory containing `Linger.exe` (or
;     flat `$INSTDIR`) solely so `StopEarlierLinger` can find the previous
;     release's `distribution.json`.
;   - `ProbeAppLocks` scans every `$INSTDIR\app-*` directory plus flat
;     `$INSTDIR` so locked helpers in any installed version are always caught.

Var ActiveVersionDir

; Helper: verify a candidate directory name from current.json starts with
; `app-`, contains no path separators or `..`, and exists with `Linger.exe`.
Function ResolveActiveVersionDir
  Push $0
  Push $1
  Push $2
  Push $3
  Push $4
  Push $5
  Push $6

  StrCpy $ActiveVersionDir "$INSTDIR"
  StrCpy $5 "" ; schema validated flag ("1" when `"schema":1` seen)
  StrCpy $6 "" ; candidate dir name extracted from `"dir":"..."`

  IfFileExists "$INSTDIR\current.json" 0 scan_fallback
  ClearErrors
  FileOpen $0 "$INSTDIR\current.json" r
  IfErrors scan_fallback

  read_line:
    ClearErrors
    FileRead $0 $1
    IfErrors read_done

    ; Check for `"schema"` followed by optional whitespace, `:`, whitespace, `1`.
    StrCmp $5 "1" check_dir
    StrLen $2 $1
    StrCpy $3 0
    find_schema:
      IntCmp $3 $2 check_dir 0 check_dir
      StrCpy $4 $1 8 $3
      StrCmp $4 '"schema"' found_schema
      IntOp $3 $3 + 1
      Goto find_schema
    found_schema:
      IntOp $3 $3 + 8
      skip_schema_ws1:
        StrCpy $4 $1 1 $3
        StrCmp $4 " " 0 +3
        IntOp $3 $3 + 1
        Goto skip_schema_ws1
        StrCmp $4 "$\t" 0 +3
        IntOp $3 $3 + 1
        Goto skip_schema_ws1
      StrCmp $4 ":" 0 check_dir
      IntOp $3 $3 + 1
      skip_schema_ws2:
        StrCpy $4 $1 1 $3
        StrCmp $4 " " 0 +3
        IntOp $3 $3 + 1
        Goto skip_schema_ws2
        StrCmp $4 "$\t" 0 +3
        IntOp $3 $3 + 1
        Goto skip_schema_ws2
      StrCmp $4 "1" 0 check_dir
      IntOp $3 $3 + 1
      StrCpy $4 $1 1 $3
      ; Reject multi-digit numbers like `10` or `12`.
      StrCmp $4 "," schema_ok
      StrCmp $4 "}" schema_ok
      StrCmp $4 " " schema_ok
      StrCmp $4 "$\t" schema_ok
      StrCmp $4 "$\r" schema_ok
      StrCmp $4 "$\n" schema_ok
      StrCmp $4 "" schema_ok
      Goto check_dir
      schema_ok:
        StrCpy $5 "1"

    check_dir:
    StrCmp $6 "" 0 read_line
    StrLen $2 $1
    StrCpy $3 0
    find_dir:
      IntCmp $3 $2 read_line 0 read_line
      StrCpy $4 $1 5 $3
      StrCmp $4 '"dir"' found_dir
      IntOp $3 $3 + 1
      Goto find_dir
    found_dir:
      IntOp $3 $3 + 5
      skip_dir_ws1:
        StrCpy $4 $1 1 $3
        StrCmp $4 " " 0 +3
        IntOp $3 $3 + 1
        Goto skip_dir_ws1
        StrCmp $4 "$\t" 0 +3
        IntOp $3 $3 + 1
        Goto skip_dir_ws1
      StrCmp $4 ":" 0 read_line
      IntOp $3 $3 + 1
      skip_dir_ws2:
        StrCpy $4 $1 1 $3
        StrCmp $4 " " 0 +3
        IntOp $3 $3 + 1
        Goto skip_dir_ws2
        StrCmp $4 "$\t" 0 +3
        IntOp $3 $3 + 1
        Goto skip_dir_ws2
      StrCmp $4 '"' 0 read_line
      IntOp $3 $3 + 1
      StrCpy $6 ""
      read_dir_chars:
        IntCmp $3 $2 dir_unterminated 0 dir_unterminated
        StrCpy $4 $1 1 $3
        StrCmp $4 '"' dir_done
        ; Reject slashes, backslashes, or control escapes in single segment.
        StrCmp $4 "\" dir_invalid
        StrCmp $4 "/" dir_invalid
        StrCpy $6 "$6$4"
        IntOp $3 $3 + 1
        Goto read_dir_chars
      dir_unterminated:
      dir_invalid:
        StrCpy $6 ""
        Goto read_line
      dir_done:
        Goto read_line

  read_done:
    FileClose $0

  ; Require both validated `"schema":1` and a safe `app-*` dir segment.
  StrCmp $5 "1" 0 scan_fallback
  StrCmp $6 "" scan_fallback
  StrCpy $4 $6 4
  StrCmp $4 "app-" 0 scan_fallback
  ; Reject parent traversal (`..`) inside the extracted segment.
  StrLen $2 $6
  StrCpy $3 0
  check_dotdot:
    IntCmp $3 $2 pointer_path_ok 0 pointer_path_ok
    StrCpy $4 $6 2 $3
    StrCmp $4 ".." scan_fallback
    IntOp $3 $3 + 1
    Goto check_dotdot
  pointer_path_ok:
    IfFileExists "$INSTDIR\$6\Linger.exe" 0 scan_fallback
    StrCpy $ActiveVersionDir "$INSTDIR\$6"
    Goto resolved

  ; Fallback when current.json is absent or corrupt: pick the first app-*
  ; folder containing Linger.exe, or keep flat $INSTDIR if none exist.
  scan_fallback:
    ClearErrors
    FindFirst $0 $1 "$INSTDIR\app-*"
    IfErrors resolved
  scan_loop:
    StrCmp $1 "" scan_done
    IfFileExists "$INSTDIR\$1\Linger.exe" 0 scan_next
    StrCpy $ActiveVersionDir "$INSTDIR\$1"
    Goto scan_done
  scan_next:
    ClearErrors
    FindNext $0 $1
    IfErrors scan_done
    Goto scan_loop
  scan_done:
    FindClose $0

  resolved:
    ClearErrors
    Pop $6
    Pop $5
    Pop $4
    Pop $3
    Pop $2
    Pop $1
    Pop $0
FunctionEnd

; Probe running app and helper binaries non-destructively (append-mode open
; fails on active Windows executables without deleting them). Scans every
; `$INSTDIR\app-*` version directory as well as legacy flat `$INSTDIR`.
; Pushes `"1"` if any binary is locked, `"0"` otherwise.
!macro PROBE_APP_LOCKS UN
Function ${UN}ProbeAppLocks
  Push $0
  Push $1
  Push $2
  Push $3
  StrCpy $2 "0"

  ; 1. Probe every versioned app-* directory.
  ClearErrors
  FindFirst $0 $1 "$INSTDIR\app-*"
  IfErrors probe_flat
  probe_version_loop:
    StrCmp $1 "" probe_version_done
    ClearErrors
    IfFileExists "$INSTDIR\$1\resources\cli\computer-tools\cua\cua-driver.exe" 0 +4
    FileOpen $3 "$INSTDIR\$1\resources\cli\computer-tools\cua\cua-driver.exe" a
    IfErrors mark_locked
    FileClose $3

    IfFileExists "$INSTDIR\$1\resources\computer\linger-computer-daemon.exe" 0 +4
    FileOpen $3 "$INSTDIR\$1\resources\computer\linger-computer-daemon.exe" a
    IfErrors mark_locked
    FileClose $3

    IfFileExists "$INSTDIR\$1\resources\skydive\native\skydive-helper.exe" 0 +4
    FileOpen $3 "$INSTDIR\$1\resources\skydive\native\skydive-helper.exe" a
    IfErrors mark_locked
    FileClose $3

    IfFileExists "$INSTDIR\$1\Linger.exe" 0 +4
    FileOpen $3 "$INSTDIR\$1\Linger.exe" a
    IfErrors mark_locked
    FileClose $3

    ClearErrors
    FindNext $0 $1
    IfErrors probe_version_done
    Goto probe_version_loop
  probe_version_done:
    FindClose $0

  ; 2. Probe legacy flat helpers in $INSTDIR.
  probe_flat:
    ClearErrors
    IfFileExists "$INSTDIR\resources\cli\computer-tools\cua\cua-driver.exe" 0 +4
    FileOpen $3 "$INSTDIR\resources\cli\computer-tools\cua\cua-driver.exe" a
    IfErrors mark_locked_flat
    FileClose $3

    IfFileExists "$INSTDIR\resources\computer\linger-computer-daemon.exe" 0 +4
    FileOpen $3 "$INSTDIR\resources\computer\linger-computer-daemon.exe" a
    IfErrors mark_locked_flat
    FileClose $3

    IfFileExists "$INSTDIR\resources\skydive\native\skydive-helper.exe" 0 +4
    FileOpen $3 "$INSTDIR\resources\skydive\native\skydive-helper.exe" a
    IfErrors mark_locked_flat
    FileClose $3
    Goto probe_done

  mark_locked:
    FindClose $0
  mark_locked_flat:
    StrCpy $2 "1"

  probe_done:
    ClearErrors
    Pop $3
    Exch $2
    Exch
    Pop $1
    Exch
    Pop $0
FunctionEnd
!macroend

!insertmacro PROBE_APP_LOCKS ""
!insertmacro PROBE_APP_LOCKS "un."
