@echo off
setlocal
chcp 65001 >nul

for %%I in ("%~dp0..") do set "ROOT=%%~fI"
pushd "%ROOT%"

if not exist "dist\phonebridge.exe" (
  call "%ROOT%\tools\build-go.bat"
  if errorlevel 1 (
    popd
    exit /b 1
  )
)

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

set "RULE=PhoneAudioBridge-Go-%PORT%"
netsh advfirewall firewall show rule name="%RULE%" >nul 2>&1
if errorlevel 1 (
  netsh advfirewall firewall add rule name="%RULE%" dir=in action=allow protocol=TCP localport=%PORT% profile=private >nul 2>&1
  if errorlevel 1 (
    echo 需要管理员权限才能放行防火墙，手机可能连不上。
  ) else (
    echo 已放行防火墙端口 %PORT%。
  )
) else (
  echo 防火墙规则已存在。
)

set "UDP_RULE=PhoneAudioBridge-Go-WebRTC"
netsh advfirewall firewall show rule name="%UDP_RULE%" >nul 2>&1
if errorlevel 1 (
  netsh advfirewall firewall add rule name="%UDP_RULE%" dir=in action=allow protocol=UDP localport=50000-50100 profile=private >nul 2>&1
  if errorlevel 1 (
    echo 需要管理员权限才能放行 WebRTC UDP 50000-50100，届时会回退 WSS。
  ) else (
    echo 已放行 WebRTC UDP 端口 50000-50100。
  )
) else (
  echo WebRTC UDP 防火墙规则已存在。
)

echo 启动 Go 服务端...
"%ROOT%\dist\phonebridge.exe" --data-dir "%ROOT%" %*
set "CODE=%ERRORLEVEL%"
popd
endlocal & exit /b %CODE%
