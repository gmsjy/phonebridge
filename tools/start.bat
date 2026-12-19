@echo off
chcp 65001 >nul
setlocal

set "ROOT=%~dp0.."
pushd "%ROOT%"

if not exist ".venv\Scripts\python.exe" (
  echo [1/4] 正在创建虚拟环境...
  python -m venv .venv
  ".venv\Scripts\python.exe" -m pip install --upgrade pip
) else (
  echo [1/4] 虚拟环境已就绪
)

echo [2/4] 安装/校验依赖...
".venv\Scripts\python.exe" -m pip install -r requirements.txt

set "PORT=8443"
:parse_args
if "%~1"=="" goto after_parse
if /i "%~1"=="--port" (
  if not "%~2"=="" set "PORT=%~2"
  shift
  shift
  goto parse_args
)
shift
goto parse_args
:after_parse

set "RULE=PhoneAudioBridge-%PORT%"
echo [3/4] 放行防火墙端口 %PORT%...
netsh advfirewall firewall show rule name="%RULE%" >nul 2>&1
if errorlevel 1 (
  netsh advfirewall firewall add rule name="%RULE%" dir=in action=allow protocol=TCP localport=%PORT% profile=private >nul 2>&1
  if errorlevel 1 (
    echo     需要管理员权限才能放行防火墙，手机可能连不上。
  ) else (
    echo     已放行。
  )
) else (
  echo     规则已存在。
)

echo [4/4] 启动服务...
echo.
".venv\Scripts\python.exe" server\pc_server.py %*

popd
endlocal
