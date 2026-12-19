## wasapi
[![Status](https://github.com/gen2brain/wasapi/actions/workflows/test.yml/badge.svg)](https://github.com/gen2brain/wasapi/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/gen2brain/wasapi.svg)](https://pkg.go.dev/github.com/gen2brain/wasapi)

`wasapi` provides audio playback, capture and mixer controls on Windows through
[WASAPI](https://learn.microsoft.com/en-us/windows/win32/coreaudio/wasapi), in pure Go. No CGo, no
dependencies.

### Usage

Playback, on the default device when the ID is empty:

```go
s, err := wasapi.OpenPlayback("", wasapi.Config{Rate: 44100, Channels: 2, Format: wasapi.S16})
defer s.Close()

_, err = s.Write(pcm)
err = s.Drain()
```

Capture from a microphone, or loopback capture of what a render device plays:

```go
s, err := wasapi.OpenCapture("", wasapi.Config{Rate: 48000, Channels: 1, Format: wasapi.F32})
s, err := wasapi.OpenLoopback("", wasapi.Config{})

_, err = s.Read(buf)
```

Devices and the mixer:

```go
devs, err := wasapi.Devices(wasapi.Render, wasapi.StateActive)

m, err := wasapi.OpenMixer(devs[0].ID, wasapi.Render)
err = m.SetVolume(0.5)
sessions, err := m.Sessions()
events, err := m.Watch()
```

See [cmd](cmd/) and the tests for complete examples.

### Notes

In shared mode the audio engine converts any rate, channel count and sample format to the device
format. Exclusive mode needs a format the device supports, which `IsSupported` reports.

A stream whose device goes away, is taken over in exclusive mode, or loses the audio service
returns `ErrDeviceInvalidated`; open it again to continue. `WatchDevices` reports endpoint
changes.
