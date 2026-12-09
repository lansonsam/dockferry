@echo off
rem ============================================================
rem  DockFerry - local dev launcher (Windows), counterpart of dev.sh
rem
rem  Usage:
rem    dev.bat          start Go backend + Next frontend (default)
rem    dev.bat core     backend only
rem    dev.bat web      frontend only, proxying to a running backend
rem    dev.bat mock     frontend only, mock mode (no backend needed)
rem
rem  Settings come from conf.yaml (copied from conf.example.yaml if
rem  missing); environment variables win. The frontend proxy target
rem  and port follow addr / origin in conf.yaml.
rem  This is a BARE-METAL dev helper for UI/API work only - production
rem  deployment is Docker containers (see docs/backend-design.md).
rem  The backend runs hidden with logs in dockferry-core.log; we track
rem  its exact PID so stopping never kills other dev.bat instances.
rem  Kept ASCII-only: cmd misparses multi-byte UTF-8 lines in .bat files.
rem ============================================================
setlocal EnableExtensions EnableDelayedExpansion
cd /d "%~dp0"

set "MODE=%~1"
if "%MODE%"=="" set "MODE=all"
set "OK="
for %%m in (all core web mock) do if /i "%MODE%"=="%%m" set "OK=1"
if not defined OK (
    echo Usage: dev.bat [all^|core^|web^|mock] 1>&2
    exit /b 1
)

rem ---- config -------------------------------------------------
if not defined DOCKFERRY_CONFIG if not exist conf.yaml (
    copy /y conf.example.yaml conf.yaml >nul
    echo [dev] conf.yaml not found, copied from conf.example.yaml
)
set "CONF=%DOCKFERRY_CONFIG%"
if not defined CONF set "CONF=conf.yaml"

set "ADDR=%DOCKFERRY_ADDR%"
if not defined ADDR call :conf_get addr ADDR
if not defined ADDR set "ADDR=127.0.0.1:8080"
set "ORIGIN=%DOCKFERRY_WEB_ORIGIN%"
if not defined ORIGIN call :conf_get origin ORIGIN
if not defined ORIGIN set "ORIGIN=http://localhost:3000"

rem origin = scheme://host[:port]; the frontend listens on that host and port.
set "REST=!ORIGIN:*://=!"
set "WEB_HOST="
set "WEB_PORT="
for /f "tokens=1,2 delims=:/" %%h in ("!REST!") do (
    set "WEB_HOST=%%h"
    set "WEB_PORT=%%i"
)
if not defined WEB_PORT set "WEB_PORT=3000"
set "CORE_PORT=%ADDR%"
:strip_port
if not "!CORE_PORT:*:=!"=="!CORE_PORT!" (
    set "CORE_PORT=!CORE_PORT:*:=!"
    goto :strip_port
)

rem ---- checks -------------------------------------------------
if /i not "%MODE%"=="web" if /i not "%MODE%"=="mock" (
    call :need go || exit /b 1
    call :port_free !CORE_PORT! "backend addr: !ADDR!" || exit /b 1
)
if /i not "%MODE%"=="core" (
    call :need npm || exit /b 1
    call :port_free !WEB_PORT! "frontend origin: !ORIGIN!" || exit /b 1
    if not exist web\node_modules (
        echo [dev] First run, installing frontend dependencies - npm ci ...
        call npm --prefix web ci --no-audit --no-fund
        if errorlevel 1 exit /b 1
    )
)

rem ---- start --------------------------------------------------
if /i "%MODE%"=="all" (
    call :build_core || exit /b 1
    rem Save the start time as well as the PID so a recycled PID cannot match.
    rem Run PowerShell outside FOR /F capture: a child can keep the capture pipe open.
    set "DF_DEV_CORE_PID="
    set "DF_DEV_CORE_STARTED="
    set "DF_DEV_CORE_RECEIPT=%TEMP%\dockferry-dev-!RANDOM!-!RANDOM!.pid"
    powershell -NoProfile -Command "$ErrorActionPreference = 'Stop'; $p = Start-Process -PassThru -WindowStyle Hidden -FilePath bin\dockferry-dev.exe -RedirectStandardOutput dockferry-core.log -RedirectStandardError dockferry-core.err.log; try { [IO.File]::WriteAllText($env:DF_DEV_CORE_RECEIPT, ('{0},{1}' -f $p.Id,$p.StartTime.ToFileTimeUtc())) } catch { if (-not $p.HasExited) { $p.Kill() }; throw }"
    for /f "usebackq tokens=1,2 delims=," %%p in ("!DF_DEV_CORE_RECEIPT!") do (
        set "DF_DEV_CORE_PID=%%p"
        set "DF_DEV_CORE_STARTED=%%q"
    )
    if exist "!DF_DEV_CORE_RECEIPT!" del "!DF_DEV_CORE_RECEIPT!"
    if not defined DF_DEV_CORE_STARTED (
        echo [dev] Could not start the backend - see dockferry-core.err.log 1>&2
        exit /b 1
    )
    call :wait_core
    set "DEV_EXIT=!errorlevel!"
    if not "!DEV_EXIT!"=="0" goto :stop
    call :banner
    call :run_web 0
    set "DEV_EXIT=!errorlevel!"
    goto :stop
)
if /i "%MODE%"=="core" (
    call :build_core || exit /b 1
    call :banner
    bin\dockferry-dev.exe
    exit /b !errorlevel!
)
if /i "%MODE%"=="web" (
    call :banner
    call :run_web 0
    exit /b !errorlevel!
)
if /i "%MODE%"=="mock" (
    call :banner
    call :run_web 1
    exit /b !errorlevel!
)

:stop
echo.
echo [dev] Stopping...
powershell -NoProfile -Command "try { $p = Get-Process -Id $env:DF_DEV_CORE_PID -ErrorAction Stop; if ($p.StartTime.ToFileTimeUtc() -eq [long]$env:DF_DEV_CORE_STARTED) { $p.Kill(); [void]$p.WaitForExit(5000) } } catch { if (Get-Process -Id $env:DF_DEV_CORE_PID -ErrorAction SilentlyContinue) { Write-Error $_ } }"
echo [dev] Stopped
exit /b !DEV_EXIT!

rem ---- subroutines --------------------------------------------

rem :conf_get KEY OUTVAR  read a top-level scalar (simple "key: value" lines only).
:conf_get
if not exist "%CONF%" exit /b 0
set "OUT=%~2"
set "V="
for /f "tokens=1,* delims=: " %%a in ('findstr /b /c:"%~1:" "%CONF%"') do (
    set "V=%%b"
    goto :conf_got
)
exit /b 0
:conf_got
rem Plain FOR splits on spaces/tabs (drops a trailing "# comment") and %%~x strips double quotes.
set "V=!V:'=!"
for %%x in (!V!) do (
    set "%OUT%=%%~x"
    exit /b 0
)
exit /b 0

:need
where %1 >nul 2>nul
if errorlevel 1 (
    echo [dev] %1 not found in PATH, please install it first 1>&2
    exit /b 1
)
exit /b 0

rem :port_free PORT DESC  fail and show the owner if PORT is already listening.
:port_free
set "PORTLOG=%TEMP%\dockferry-port-%RANDOM%.txt"
powershell -NoProfile -Command "$c = Get-NetTCPConnection -State Listen -LocalPort %1 -ErrorAction SilentlyContinue; if (-not $c) { exit 0 }; $c | Select-Object -Unique OwningProcess | ForEach-Object { $p = Get-Process -Id $_.OwningProcess -ErrorAction SilentlyContinue; '  PID {0}  {1}' -f $_.OwningProcess, $p.ProcessName }; exit 1" > "%PORTLOG%"
if errorlevel 1 (
    echo [dev] Port %1 is already in use - %~2 1>&2
    type "%PORTLOG%" 1>&2
    del "%PORTLOG%" >nul 2>nul
    exit /b 1
)
del "%PORTLOG%" >nul 2>nul
exit /b 0

:build_core
echo [dev] Building backend...
if not exist bin mkdir bin
go build -o bin\dockferry-dev.exe .
if errorlevel 1 (
    echo [dev] Backend build failed 1>&2
    exit /b 1
)
exit /b 0

rem Wait until the backend answers so the frontend's first request succeeds;
rem fail early if the backend process has already exited.
:wait_core
powershell -NoProfile -Command "for ($i = 0; $i -lt 50; $i++) { try { $p = Get-Process -Id $env:DF_DEV_CORE_PID -ErrorAction Stop; if ($p.StartTime.ToFileTimeUtc() -ne [long]$env:DF_DEV_CORE_STARTED) { exit 2 } } catch { exit 2 }; try { Invoke-WebRequest -UseBasicParsing -TimeoutSec 1 'http://%ADDR%/healthz' | Out-Null; exit 0 } catch {}; Start-Sleep -Milliseconds 200 }; exit 1"
if errorlevel 2 (
    echo [dev] Backend failed to start - see dockferry-core.err.log 1>&2
    exit /b 1
)
if errorlevel 1 echo [dev] Backend not ready within 10s - http://%ADDR%/healthz - starting frontend anyway 1>&2
exit /b 0

rem :run_web MOCK  run next dev in the foreground until it exits.
:run_web
setlocal
if "%~1"=="1" (
    set "NEXT_PUBLIC_USE_MOCK=1"
    set "GATEWAY_CORE_URL="
) else (
    set "NEXT_PUBLIC_USE_MOCK=0"
    set "GATEWAY_CORE_URL=http://%ADDR%"
)
pushd web
call npm run dev -- --hostname %WEB_HOST% --port %WEB_PORT%
set "WEB_EXIT=!errorlevel!"
popd
endlocal & exit /b %WEB_EXIT%

:banner
echo [dev] ------------------------------------------------------------
if /i "%MODE%"=="all"  echo [dev] Backend   http://%ADDR%  (log: dockferry-core.log)
if /i "%MODE%"=="core" echo [dev] Backend   http://%ADDR%
if /i "%MODE%"=="all"  echo [dev] Panel     %ORIGIN%
if /i "%MODE%"=="web"  echo [dev] Panel     %ORIGIN%
if /i "%MODE%"=="mock" echo [dev] Panel     %ORIGIN%  [mock mode]
if /i "%MODE%"=="all"  echo [dev] Debug     %ORIGIN%/api/v1/_debug  [needs dev: true in conf.yaml]
if /i "%MODE%"=="web"  echo [dev] Debug     %ORIGIN%/api/v1/_debug  [needs dev: true in conf.yaml]
echo [dev] Press Ctrl+C to stop
echo [dev] ------------------------------------------------------------
exit /b 0
