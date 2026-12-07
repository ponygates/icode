@echo off
REM ============================================================
REM  iCode Build Script - single binary (CLI + desktop combined)
REM ============================================================
REM
REM  IMPORTANT: keep this file pure ASCII. cmd decodes .bat line by line
REM  using the OEM code page (936 on Chinese Windows), so UTF-8 Chinese
REM  comments get split into bogus commands and the build prints
REM  "'x' is not recognized as an internal or external command" over and
REM  over. Chinese docs live in ICODE.md / CHANGELOG.md instead.
REM
REM  Usage:
REM    build.bat              - full build (frontend + Go binary)
REM    build.bat --cli        - CLI only
REM    build.bat --desktop    - build including the desktop frontend
REM    build.bat --all        - every artifact (adds icode-desktop.exe + bin copy)
REM
REM  Output:
REM    icode.exe              - single binary (CLI + desktop)
REM      -> icode desktop     start desktop mode (native WebView2 window)
REM      -> icode             start the CLI
REM      -> double-click      start the enhanced TUI
REM      -> use "icode desktop" or icode-desktop.exe for the desktop app
REM
REM    extra artifacts with --all:
REM      icode-desktop.exe    - desktop-only launcher (desktop_only + windowsgui)
REM      bin\icode-cli.exe    - 1:1 copy of icode.exe (for PATH)
REM
REM  2026-07-14: desktop launcher merged into the main CLI; desktop-launcher.exe
REM              is no longer produced.
REM  2026-12-07: added --all; the build now self-checks the PE subsystem
REM              (the CLI must stay console - see ICODE.md).
REM ============================================================
setlocal enabledelayedexpansion

set "ROOT=%~dp0"
cd /d "%ROOT%"

echo.
echo   ======================================
echo   iCode Build Script
echo   single binary (CLI + desktop)
echo   ======================================
echo.

REM -- Parse flags --------------------------------
set "BUILD_CLI=1"
set "BUILD_DESKTOP=1"
set "BUILD_ALL=0"
if /I "%1"=="--cli" set "BUILD_DESKTOP=0"
if /I "%1"=="--desktop" set "BUILD_CLI=0"
if /I "%1"=="--all" set "BUILD_ALL=1"
REM --all still needs the frontend (icode.exe embeds the UI), so BUILD_DESKTOP
REM stays 1.

REM -- 1. Desktop Frontend ------------------------
if "%BUILD_DESKTOP%"=="1" (
    echo   [1/3] Building Desktop Frontend...
    cd /d "%ROOT%desktop"
    if not exist "node_modules" (
        echo   Installing dependencies...
        call npm install --no-audit --no-fund 2>nul
        if errorlevel 1 (
            echo   WARNING: npm install failed. Trying anyway...
        )
    )
    echo   Building Vite frontend...
    REM Call the local vite directly instead of "npx": on this machine npx
    REM resolves to a pnpm shim (pnpm dlx) whose flags/behaviour differ from
    REM npm's npx. node_modules\.bin\vite.cmd is what npm install produced,
    REM so it always matches the installed deps. No 2^>nul either - build
    REM errors must be visible, not silently replaced by "stale frontend".
    set "FRONTEND_OK=1"
    if exist "node_modules\.bin\vite.cmd" (
        call "node_modules\.bin\vite.cmd" build
    ) else (
        echo   ERROR: node_modules\.bin\vite.cmd not found - did npm install fail?
        set "FRONTEND_OK=0"
    )
    if errorlevel 1 set "FRONTEND_OK=0"
    REM NOTE: must use delayed expansion (!FRONTEND_OK!) here - this whole
    REM block lives inside the outer "if BUILD_DESKTOP" parenthesized block,
    REM and cmd expands %VAR% for the ENTIRE block at parse time, so
    REM %FRONTEND_OK% would expand to its pre-block value (empty) and this
    REM test could never see the vite result. !VAR! evaluates at run time.
    if "!FRONTEND_OK!"=="1" (
        echo   Frontend built.
        REM Copy frontend dist for Go embed.
        REM  /MIR (mirror), NOT /E: Vite names its bundles by content hash, so a
        REM  plain copy leaves every previous build's chunks behind in the
        REM  destination and go:embed then bakes all of them into the binary
        REM  (24 stale files / ~1.4 MB per executable, measured 2026-09-01).
        REM  /MIR purges files in the destination that no longer exist here.
        if exist "dist" (
            robocopy "dist" "%ROOT%internal\embedded\dist" /MIR /NFL /NDL /NJH /NJS /NP >nul
            echo   Frontend mirrored to embedded ^(stale chunks purged^).
        )
    ) else (
        echo   WARNING: Vite build failed. Building with -tags noembedded:
        echo   this binary will have NO embedded desktop UI until the
        echo   frontend builds again ^(icode desktop will not work^).
    )
    cd /d "%ROOT%"
)

REM -- 2. Go Build --------------------------------
echo.
echo   [2/3] Building icode.exe (single binary)...

REM Determine build flags
REM Console subsystem (NOT -H windowsgui): a GUI-subsystem binary breaks the
REM console IME bridge on Windows - the conhost/ConPTY input path treats GUI
REM clients differently, so Chinese IME composition leaks raw pinyin letters
REM into the app AND the IME commit string gets echoed straight into the
REM screen buffer (the "text and garbage appear above the input box" bug,
REM confirmed via ~/.icode/screen-dump.txt + cli.log). A console-subsystem
REM exe double-clicked in Explorer simply opens its own terminal window and
REM runs the TUI there - which is the desired behaviour anyway.
set "LDFLAGS=-s -w"
REM Embed the short commit so a binary can be traced back to a revision
REM (`icode version`). Falls back to "unknown" outside a git checkout.
set "GITCOMMIT=unknown"
for /f "delims=" %%H in ('git rev-parse --short HEAD 2^>nul') do set "GITCOMMIT=%%H"
set "LDFLAGS=%LDFLAGS% -X main.GitCommit=%GITCOMMIT%"
set "BUILD_TAGS="
REM noembedded used to be a dead tag: embed.go had no build guard, so a
REM "CLI-only" build silently embedded the frontend anyway. embed.go is now
REM guarded by //go:build !noembedded (nil-Frontend stub in embed_stub.go),
REM and the tag is also applied when a desktop build was requested but the
REM frontend failed - never bake a stale UI into a "fresh" binary.
if "%BUILD_DESKTOP%"=="0" set "BUILD_TAGS=-tags noembedded"
if "%BUILD_DESKTOP%"=="1" if not "%FRONTEND_OK%"=="1" set "BUILD_TAGS=-tags noembedded"

go build -ldflags="%LDFLAGS%" -o icode.exe %BUILD_TAGS% .
if errorlevel 1 (
    echo   ERROR: Go build failed.
    exit /b 1
)
for %%A in (icode.exe) do echo   Done: %%~zA bytes

REM -- 2b. Desktop-only launcher (--all only) -----
if "%BUILD_ALL%"=="1" (
    echo.
    echo   [2b] Building icode-desktop.exe ^(desktop_only + windowsgui^)...
    REM Linking this target on a 4 GB machine can run out of memory
    REM (errno=1455, commit limit reached): drop parallelism and the GC
    REM threshold. Write to .new.exe and only then replace it, so a failed
    REM link never destroys the previous binary.
    set "GOGC=20"
    set "DTAGS=desktop_only"
    if not "%FRONTEND_OK%"=="1" set "DTAGS=desktop_only noembedded"
    go build -p 1 -ldflags="%LDFLAGS% -H windowsgui" -tags "!DTAGS!" -o icode-desktop.new.exe .
    if errorlevel 1 (
        echo   ERROR: desktop build failed. If it was a linker OOM, close apps and retry.
        del /q icode-desktop.new.exe 2>nul
    ) else (
        move /y icode-desktop.new.exe icode-desktop.exe >nul
        for %%A in (icode-desktop.exe) do echo   Done: %%~zA bytes
    )
    set "GOGC="
    if not exist bin mkdir bin
    copy /y icode.exe bin\icode-cli.exe >nul
    echo   bin\icode-cli.exe refreshed ^(copy of icode.exe^).
)

REM -- 3. Verify ----------------------------------
echo.
echo   [3/3] Verification...
icode.exe version 2>nul || echo   Version check: N/A (expected pre-v1.0)

REM PE subsystem self-check: a GUI subsystem tears apart the conhost input
REM channel used by the Chinese IME (the "never add -H windowsgui to the CLI"
REM rule pinned in ICODE.md). Let the build prove it instead of trusting luck.
call :SubsystemOf icode.exe
set "SUB_CLI=%SUBSYS%"
if "%SUB_CLI%"=="3" (
    echo   PE: icode.exe subsystem=3 ^(console^) OK
) else (
    echo   [WARN] icode.exe subsystem=%SUB_CLI% - expected 3 ^(console^)
    set "PE_BAD=1"
)
if "%BUILD_ALL%"=="1" (
    call :SubsystemOf icode-desktop.exe
    if "!SUBSYS!"=="2" (
        echo   PE: icode-desktop.exe subsystem=2 ^(windowsgui^) OK
    ) else (
        echo   [WARN] icode-desktop.exe subsystem=!SUBSYS! - expected 2 ^(windowsgui^)
        set "PE_BAD=1"
    )
)
if "%PE_BAD%"=="1" (
    echo.
    echo   [WARN] PE subsystem mismatch: this binary may not accept Chinese input.
)

echo.
echo   ======================================
echo   Build complete!
echo.
echo   icode.exe (single binary, CLI + desktop)
echo.
echo   Usage:
echo     icode                  - start the CLI
echo     icode desktop          - start the desktop app
echo     icode exec -p "..."    - one-shot run
echo     double-click           - enhanced TUI
echo.
echo   desktop-launcher.exe is deprecated: desktop mode is merged in icode.exe
echo   ======================================
echo.
pause
goto :eof

REM -- subroutines --------------------------------
:SubsystemOf
REM Read the PE optional header subsystem field: 3=console, 2=windowsgui.
REM e_lfanew(0x3C) + 4("PE\0\0") + 20(COFF header) + 68 = offset 92.
REM A single quote in the path would break the PowerShell literal below.
set "SUBSYS="
for /f "delims=" %%S in ('powershell -NoProfile -Command "$f=[IO.File]::OpenRead('%~1');$b=New-Object IO.BinaryReader($f);$f.Position=0x3C;$o=$b.ReadInt32();$f.Position=$o+92;$s=$b.ReadUInt16();$b.Close();$f.Close();Write-Output $s"') do set "SUBSYS=%%S"
goto :eof
