@echo off
setlocal
chcp 65001 >nul

for %%I in ("%~dp0..") do set "ROOT=%%~fI"
pushd "%ROOT%"

set "GO=go"
if exist "%ROOT%\.tools\go\bin\go.exe" (
  set "GO=%ROOT%\.tools\go\bin\go.exe"
  set "GOROOT=%ROOT%\.tools\go"
  set "GOPATH=%ROOT%\.gopath"
  set "GOMODCACHE=%ROOT%\.gopath\pkg\mod"
  set "GOCACHE=%ROOT%\.gocache"
)
set "CGO_ENABLED=0"
set "GOTOOLCHAIN=local"

if not exist "dist" mkdir "dist"

echo 正在构建 Go 服务端...
"%GO%" build -trimpath -ldflags "-s -w" -o "dist\phonebridge.exe" ./goserver
if errorlevel 1 (
  echo 构建失败。
  popd
  exit /b 1
)

echo 已生成：%ROOT%\dist\phonebridge.exe
popd
endlocal
