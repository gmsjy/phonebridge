# Legacy Python Implementation

This directory contains the early Python implementation of the computer-side
service. It is kept as a protocol and behavior reference only.

The current implementation is the Go service under `goserver/` and the default
entry points are:

```powershell
.\tools\build-go.bat
.\tools\start-go.bat
```

The Python version uses `requirements.txt` and `tools/start.bat`. It does not
have full feature parity with the Go version, including computer-side noise
reduction and the desktop device status page.
