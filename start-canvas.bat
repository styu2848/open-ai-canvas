@echo off
rem NOTE: keep this file pure ASCII. Non-ASCII bytes inside a .bat break
rem cmd's parser once the console codepage is switched, so all Chinese
rem guidance lives in docs/content/docs/backend/local-development.mdx.
setlocal EnableExtensions EnableDelayedExpansion
title YingCe Launcher

rem =====================================================================
rem  YingCe (open-ai-canvas) - one-click host (Windows) launcher
rem ---------------------------------------------------------------------
rem  Follows the README "host startup" section and fixes the local traps:
rem    1) Detects Go, Bun and a C compiler (the backend SQLite driver
rem       mattn/go-sqlite3 needs CGO, so gcc / clang is required).
rem    2) Installs frontend and Go module dependencies on first run.
rem    3) Keeps the dev database and Go caches inside the git-ignored
rem       .local folder. CANVAS_BACKEND_DATA_DIR must be RELATIVE
rem       (../.local/...): go-sqlite3 opens the DSN as a URI, so an
rem       absolute "D:\..." path fails with "unable to open database
rem       file". GOCACHE / GOMODCACHE must be the opposite - absolute.
rem    4) Picks the next free frontend port when 3001 is taken.
rem    5) Opens one console window per service, waits for the health
rem       endpoint and then opens the browser.
rem
rem  Usage:
rem    start-canvas.bat                 default (frontend 3001, auto next)
rem    start-canvas.bat 3100            force the frontend port
rem    start-canvas.bat --no-browser    start without opening a browser
rem =====================================================================

set "REPO_ROOT=%~dp0"
if "%REPO_ROOT:~-1%"=="\" set "REPO_ROOT=%REPO_ROOT:~0,-1%"

if /i "%~1"=="--backend" goto :run_backend
if /i "%~1"=="--web" goto :run_web

rem --------------------------------------------------------------------
rem 1. toolchain detection
rem --------------------------------------------------------------------
set "GO_EXE="
for /f "delims=" %%i in ('where go 2^>nul') do if not defined GO_EXE set "GO_EXE=%%i"
if not defined GO_EXE (
    for %%d in (C D E F) do (
        if not defined GO_EXE if exist "%%d:\AIAgent\tools\go\bin\go.exe" set "GO_EXE=%%d:\AIAgent\tools\go\bin\go.exe"
        if not defined GO_EXE if exist "%%d:\Go\bin\go.exe" set "GO_EXE=%%d:\Go\bin\go.exe"
        if not defined GO_EXE if exist "%%d:\Program Files\Go\bin\go.exe" set "GO_EXE=%%d:\Program Files\Go\bin\go.exe"
    )
)
if not defined GO_EXE if exist "%LOCALAPPDATA%\Programs\Go\bin\go.exe" set "GO_EXE=%LOCALAPPDATA%\Programs\Go\bin\go.exe"
if not defined GO_EXE if exist "%USERPROFILE%\go\bin\go.exe" set "GO_EXE=%USERPROFILE%\go\bin\go.exe"

set "GCC_EXE="
for /f "delims=" %%i in ('where gcc 2^>nul') do if not defined GCC_EXE set "GCC_EXE=%%i"
if not defined GCC_EXE (
    for %%d in (C D E F) do (
        if not defined GCC_EXE if exist "%%d:\msys64\ucrt64\bin\gcc.exe" set "GCC_EXE=%%d:\msys64\ucrt64\bin\gcc.exe"
        if not defined GCC_EXE if exist "%%d:\msys64\mingw64\bin\gcc.exe" set "GCC_EXE=%%d:\msys64\mingw64\bin\gcc.exe"
        if not defined GCC_EXE if exist "%%d:\mingw64\bin\gcc.exe" set "GCC_EXE=%%d:\mingw64\bin\gcc.exe"
        if not defined GCC_EXE if exist "%%d:\MinGW\bin\gcc.exe" set "GCC_EXE=%%d:\MinGW\bin\gcc.exe"
    )
)

set "BUN_EXE="
for /f "delims=" %%i in ('where bun 2^>nul') do if not defined BUN_EXE set "BUN_EXE=%%i"
if not defined BUN_EXE if exist "%USERPROFILE%\.bun\bin\bun.exe" set "BUN_EXE=%USERPROFILE%\.bun\bin\bun.exe"

set "CURL_EXE="
for /f "delims=" %%i in ('where curl 2^>nul') do if not defined CURL_EXE set "CURL_EXE=%%i"

echo.
echo ================= YingCe open-ai-canvas host startup =================
if not defined GO_EXE (
    echo   [missing] Go: install Go 1.25+ from https://go.dev/dl/
    goto :fail
)
echo   [ok] go  : !GO_EXE!
if not defined GCC_EXE (
    echo   [missing] C compiler: the backend SQLite driver needs CGO.
    echo             Install the MSYS2 ucrt64 toolchain or MinGW-w64, then retry.
    goto :fail
)
echo   [ok] cgo : !GCC_EXE!
if not defined BUN_EXE (
    echo   [missing] Bun: install from https://bun.sh
    goto :fail
)
echo   [ok] bun : !BUN_EXE!
"!GO_EXE!" version

rem --------------------------------------------------------------------
rem 2. local data / cache directories (.local is git-ignored)
rem --------------------------------------------------------------------
set "DATA_REL=../.local/project-workbench-debug"
set "GOCACHE_DIR=%REPO_ROOT%\.local\cache\go-build"
set "GOMODCACHE_DIR=%REPO_ROOT%\.local\cache\go-mod"
if not exist "%REPO_ROOT%\.local\project-workbench-debug" mkdir "%REPO_ROOT%\.local\project-workbench-debug"
if not exist "!GOCACHE_DIR!" mkdir "!GOCACHE_DIR!"
if not exist "!GOMODCACHE_DIR!" mkdir "!GOMODCACHE_DIR!"

rem --------------------------------------------------------------------
rem 3. ports
rem --------------------------------------------------------------------
set "BACKEND_PORT=8080"
set "WEB_REQUEST="
set "NO_BROWSER="
for %%a in (%*) do (
    if /i "%%~a"=="--no-browser" set "NO_BROWSER=1"
    if /i not "%%~a"=="--no-browser" (
        set "candidate=%%~a"
        if not defined WEB_REQUEST (
            echo !candidate!|findstr /r "^[0-9][0-9]*$" >nul && set "WEB_REQUEST=!candidate!"
        )
    )
)

set "BACKEND_RUNNING="
rem reuse check must match OUR body, not any status: a neighboring Next.js dev
rem server on 3000 also answers /api/health/ready with 200 and fakes the check
set "CAND_PORT=3001"
if defined WEB_REQUEST set "CAND_PORT=!WEB_REQUEST!"
call :probe_body "http://127.0.0.1:!CAND_PORT!/api/health/ready" yingceCurrent app_probe
if "!app_probe!"=="ok" (
    echo   [info] the YingCe app is already serving on port !CAND_PORT! - opening it.
    if not defined NO_BROWSER start "" "http://localhost:!CAND_PORT!/"
    exit /b 0
)
call :probe "http://127.0.0.1:%BACKEND_PORT%/api/health/live" backend_probe
if "!backend_probe!"=="ok" set "BACKEND_RUNNING=1"
if defined BACKEND_RUNNING (
    echo   [info] a YingCe backend is already serving on %BACKEND_PORT%, reusing it.
) else (
    call :port_free %BACKEND_PORT% backend_free
    if not "!backend_free!"=="free" (
        echo   [error] port %BACKEND_PORT% is occupied by another process.
        goto :fail
    )
)

if defined WEB_REQUEST (
    call :port_free !WEB_REQUEST! web_free
    if not "!web_free!"=="free" (
        echo   [error] requested frontend port !WEB_REQUEST! is occupied.
        goto :fail
    )
    set "WEB_PORT=!WEB_REQUEST!"
    goto :web_port_done
)
rem no explicit port: walk up from 3001 until a free one is found
set "WEB_PORT=3001"
:web_port_try
call :port_free !WEB_PORT! web_state
if "!web_state!"=="free" goto :web_port_done
echo   [info] port !WEB_PORT! is busy, trying the next one.
set /a WEB_PORT+=1
if !WEB_PORT! geq 3100 (
    echo   [error] no free port in 3001-3099 - pass a frontend port explicitly.
    goto :fail
)
goto :web_port_try
:web_port_done
echo   [port] frontend !WEB_PORT! / backend %BACKEND_PORT%

rem --------------------------------------------------------------------
rem 4. dependency installation (first run only)
rem --------------------------------------------------------------------
if not exist "%REPO_ROOT%\web\node_modules\.bin\vite.cmd" (
    echo.
    echo   installing frontend deps: bun install --frozen-lockfile
    pushd "%REPO_ROOT%\web"
    "!BUN_EXE!" install --frozen-lockfile
    set "install_rc=!errorlevel!"
    popd
    if not "!install_rc!"=="0" (
        echo   [error] frontend dependency install failed - check network or proxy.
        goto :fail
    )
)

if not exist "!GOMODCACHE_DIR!\github.com" (
    echo.
    echo   downloading Go modules: go mod download
    pushd "%REPO_ROOT%\backend"
    set "GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct"
    "!GO_EXE!" mod download
    set "mod_rc=!errorlevel!"
    set "GOPROXY="
    popd
    if not "!mod_rc!"=="0" (
        echo   [error] Go module download failed - check network or proxy.
        goto :fail
    )
)

rem --------------------------------------------------------------------
rem 5. spawn the two service windows
rem --------------------------------------------------------------------
set "CANVAS_GO_EXE=!GO_EXE!"
rem derive the compiler directory for PATH; the for-set must be expanded at
rem parse time, delayed expansion here would swallow the backslashes
set "GCC_PATH=!GCC_EXE!"
for %%f in ("%GCC_PATH%") do set "CANVAS_GCC_DIR=%%~dpf"
set "CANVAS_BUN_EXE=!BUN_EXE!"
set "CANVAS_REPO_ROOT=%REPO_ROOT%"
set "CANVAS_DATA_REL=%DATA_REL%"
set "CANVAS_GOCACHE=!GOCACHE_DIR!"
set "CANVAS_GOMODCACHE=!GOMODCACHE_DIR!"
set "CANVAS_BACKEND_PORT=%BACKEND_PORT%"
set "CANVAS_WEB_PORT=!WEB_PORT!"

if not defined BACKEND_RUNNING start "YingCe Backend :%BACKEND_PORT%" cmd /k call "%~f0" --backend
start "YingCe Web :!WEB_PORT!" cmd /k call "%~f0" --web

echo.
echo   service windows opened. The first Go compile takes 1-3 minutes.

rem --------------------------------------------------------------------
rem 6. health check + browser
rem --------------------------------------------------------------------
set "READY_URL=http://127.0.0.1:!WEB_PORT!/api/health/ready"
set "APP_URL=http://localhost:!WEB_PORT!/"
set /a WAITED=0
:health_loop
call :probe "!READY_URL!" health_probe
if "!health_probe!"=="ok" goto :health_ok
set /a WAITED+=4
if !WAITED! geq 300 goto :health_timeout
rem ping is used instead of "timeout" because timeout fails when stdin is redirected
ping /n 5 127.0.0.1 >nul
goto :health_loop

:health_ok
echo.
echo   [ready] /api/health/ready passed after !WAITED!s
echo   open    : !APP_URL!
if not defined NO_BROWSER start "" "!APP_URL!"
echo.
echo   first run: register the admin account, then configure model channels.
echo   model services on this host / LAN (e.g. ComfyUI) need, before starting:
echo       set CANVAS_ALLOWED_PRIVATE_UPSTREAM_HOSTS=127.0.0.1
echo   stop: press Ctrl+C in the service windows, or close them.
echo =========================================================================
exit /b 0

:health_timeout
echo.
echo   [warn] health check did not pass within 5 minutes - read the log windows.
echo          usual causes: first Go compile still running, port conflict,
echo          missing dependencies or blocked network.
if not defined NO_BROWSER start "" "!APP_URL!"
exit /b 2

rem ======================================================================
rem child window: backend
rem ======================================================================
:run_backend
title YingCe Backend :%CANVAS_BACKEND_PORT%
rem cgo only accepts a compiler resolvable by name, so put the compiler
rem directory on PATH instead of pointing CC at an absolute gcc.exe.
set "PATH=%CANVAS_GCC_DIR%;%PATH%"
set "CANVAS_BACKEND_ADDR=127.0.0.1:%CANVAS_BACKEND_PORT%"
set "CANVAS_BACKEND_DATA_DIR=%CANVAS_DATA_REL%"
set "GOCACHE=%CANVAS_GOCACHE%"
set "GOMODCACHE=%CANVAS_GOMODCACHE%"
set "CGO_ENABLED=1"
echo YingCe backend  http://127.0.0.1:%CANVAS_BACKEND_PORT%
echo data dir        %CANVAS_DATA_REL%  (relative to the backend process cwd)
pushd "%CANVAS_REPO_ROOT%\backend"
"!CANVAS_GO_EXE!" run ./cmd/server
set "BACKEND_RC=!errorlevel!"
popd
echo.
echo [backend exited code !BACKEND_RC!] - scroll up for the cause, then close this window.
exit /b 0

rem ======================================================================
rem child window: web
rem ======================================================================
:run_web
title YingCe Web :%CANVAS_WEB_PORT%
set "VITE_API_PROXY_TARGET=http://127.0.0.1:%CANVAS_BACKEND_PORT%"
echo YingCe frontend http://localhost:%CANVAS_WEB_PORT%/   proxy /api -^> !VITE_API_PROXY_TARGET!
pushd "%CANVAS_REPO_ROOT%\web"
"!CANVAS_BUN_EXE!" run dev -- --port %CANVAS_WEB_PORT% --strictPort
set "WEB_RC=!errorlevel!"
popd
echo.
echo [frontend exited, code !WEB_RC!]
exit /b 0

rem ======================================================================
rem helpers
rem ======================================================================
:port_free
rem %1=port  %2=result variable name (free / busy)
set "pfc_port=%~1"
set "pfc_res=%~2"
set "pfc_state=free"
netstat -ano -p tcp | findstr /C:":%pfc_port% " | findstr /I "LISTENING" >nul
if not errorlevel 1 set "pfc_state=busy"
netstat -ano -p tcpv6 2>nul | findstr /C:":%pfc_port% " | findstr /I "LISTENING" >nul
if not errorlevel 1 set "pfc_state=busy"
set "%pfc_res%=!pfc_state!"
exit /b 0

:probe
rem %1=url  %2=result variable name (ok / err)
set "pr_url=%~1"
set "pr_res=%~2"
set "pr_state=err"
if defined CURL_EXE (
    "!CURL_EXE!" -fsS -m 4 -o nul "!pr_url!" 2>nul && set "pr_state=ok"
) else (
    powershell -NoProfile -Command "try { if ((Invoke-WebRequest -Uri '%pr_url%' -UseBasicParsing -TimeoutSec 4).StatusCode -lt 400) { exit 0 } else { exit 1 } } catch { exit 1 }" && set "pr_state=ok"
)
set "%pr_res%=!pr_state!"
exit /b 0

:probe_body
rem %1=url  %2=required substring in body  %3=result variable name (ok / err)
set "pbb_url=%~1"
set "pbb_needle=%~2"
set "pbb_res=%~3"
set "pbb_state=err"
if defined CURL_EXE (
    "!CURL_EXE!" -fsS -m 4 "!pbb_url!" 2>nul | findstr /C:"!pbb_needle!" >nul && set "pbb_state=ok"
) else (
    powershell -NoProfile -Command "try { if ((Invoke-WebRequest -Uri '%pbb_url%' -UseBasicParsing -TimeoutSec 4).Content -match '%pbb_needle%') { exit 0 } else { exit 1 } } catch { exit 1 }" && set "pbb_state=ok"
)
set "%pbb_res%=!pbb_state!"
exit /b 0

:fail
echo =========================================================================
echo   pre-flight check failed, fix the items above and run this script again.
pause
exit /b 1
