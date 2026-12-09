@echo off
rem ============================================================
rem  DockFerry - development build script
rem
rem  Usage:
rem    build.bat              build for Windows (default)
rem    build.bat windows      bin\dockferry-core.exe
rem    build.bat linux        bin\dockferry-core-linux-amd64   (NAS)
rem    build.bat linux-arm64  bin\dockferry-core-linux-arm64
rem    build.bat all          all of the above
rem    build.bat clean        remove bin\
rem
rem  Version comes from internal/buildinfo; the commit hash and
rem  build time are injected with -ldflags. Dev builds keep debug
rem  symbols (no -s -w) so they can be debugged with Delve.
rem ============================================================
setlocal EnableExtensions EnableDelayedExpansion
cd /d "%~dp0"

set "TARGET=%~1"
if "%TARGET%"=="" set "TARGET=windows"

if /i "%TARGET%"=="clean" (
    if exist bin rmdir /s /q bin
    echo [OK] bin\ removed
    exit /b 0
)

where go >nul 2>nul
if errorlevel 1 (
    echo [ERROR] Go was not found in PATH. Install Go 1.25+ first.
    exit /b 1
)

rem ---- build metadata -----------------------------------------
set "COMMIT=unknown"
set "DIRTY="
where git >nul 2>nul
if not errorlevel 1 (
    for /f "delims=" %%i in ('git rev-parse HEAD 2^>nul') do set "COMMIT=%%i"
    for /f "delims=" %%i in ('git status --porcelain 2^>nul') do set "DIRTY=1"
)
set "SHORT=%COMMIT:~0,8%"
for /f "delims=" %%i in ('powershell -NoProfile -Command "(Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')"') do set "BUILDTIME=%%i"

set "PKG=dockferry.local/core/internal/buildinfo"
set "LDFLAGS=-X %PKG%.Commit=%COMMIT% -X %PKG%.BuildTime=%BUILDTIME%"

echo ============================================================
echo  DockFerry dev build
echo  commit : %SHORT%
if defined DIRTY echo  note   : working tree has uncommitted changes (dirty build)
echo  time   : %BUILDTIME%
echo  target : %TARGET%
echo ============================================================

if not exist bin mkdir bin

if /i "%TARGET%"=="windows"     ( call :build windows amd64 bin\dockferry-core.exe           || exit /b 1 & goto :done )
if /i "%TARGET%"=="linux"       ( call :build linux   amd64 bin\dockferry-core-linux-amd64   || exit /b 1 & goto :done )
if /i "%TARGET%"=="linux-arm64" ( call :build linux   arm64 bin\dockferry-core-linux-arm64   || exit /b 1 & goto :done )
if /i "%TARGET%"=="all" (
    call :build windows amd64 bin\dockferry-core.exe         || exit /b 1
    call :build linux   amd64 bin\dockferry-core-linux-amd64 || exit /b 1
    call :build linux   arm64 bin\dockferry-core-linux-arm64 || exit /b 1
    goto :done
)

echo [ERROR] Unknown target "%TARGET%". Use: windows ^| linux ^| linux-arm64 ^| all ^| clean
exit /b 1

:done
echo.
if exist bin\dockferry-core.exe (
    echo Version check:
    bin\dockferry-core.exe --version
)
echo [OK] Build finished. Output is in bin\
exit /b 0

rem ---- :build GOOS GOARCH OUTPUT ------------------------------
:build
echo.
echo [BUILD] %~1/%~2  -^>  %~3
set "GOOS=%~1"
set "GOARCH=%~2"
set "CGO_ENABLED=0"
go build -trimpath -ldflags "%LDFLAGS%" -o "%~3" .
if errorlevel 1 (
    echo [ERROR] Build failed for %~1/%~2
    exit /b 1
)
for %%f in ("%~3") do echo [OK]    %%~zf bytes
exit /b 0
