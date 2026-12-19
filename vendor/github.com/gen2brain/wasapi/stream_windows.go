package wasapi

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const defaultBuffer = 50 * time.Millisecond

var (
	procSetEvent = kernel32.NewProc("SetEvent")
)

// Stream is an open playback or capture stream.
type Stream struct {
	io      sync.Mutex
	mu      sync.Mutex
	closing atomic.Bool
	discont atomic.Int64

	cfg      Config
	flow     Flow
	loopback bool

	client  *audioClient
	render  *renderClient
	capture *captureClient
	clock   *audioClock
	volume  *simpleVolume

	event     syscall.Handle
	frames    uint32
	frameSize int
	freq      uint64
	started   bool
	closed    bool
	pend      []byte
	xbuf      []byte
}

// OpenPlayback opens a render stream, on the default device when id is empty.
func OpenPlayback(id string, c Config) (*Stream, error) {
	return open(id, c, Render, false)
}

// OpenCapture opens a capture stream, on the default device when id is empty.
func OpenCapture(id string, c Config) (*Stream, error) {
	return open(id, c, Capture, false)
}

// OpenLoopback captures what a render device plays; Read waits while nothing plays.
func OpenLoopback(id string, c Config) (*Stream, error) {
	return open(id, c, Render, true)
}

// IsSupported reports whether a device supports c in exclusive mode.
func IsSupported(id string, flow Flow, c Config) (bool, error) {
	w, err := c.waveFormat()
	if err != nil {
		return false, err
	}

	var ok bool

	err = com.do(func() error {
		client, err := activateClient(id, flow)
		if err != nil {
			return err
		}
		defer client.release()

		ok, err = client.isExclusiveFormatSupported(w)

		return err
	})

	return ok, err
}

// MixFormat returns the shared-mode engine format of a device.
func MixFormat(id string, flow Flow) (Config, error) {
	var c Config

	err := com.do(func() error {
		client, err := activateClient(id, flow)
		if err != nil {
			return err
		}
		defer client.release()

		c, err = client.mixFormat()

		return err
	})

	return c, err
}

func activateClient(id string, flow Flow) (*audioClient, error) {
	e, err := newEnumerator()
	if err != nil {
		return nil, err
	}
	defer e.release()

	var d *mmDevice

	if id == "" {
		d, err = e.defaultAudioEndpoint(flow, Console)
	} else {
		d, err = e.device(id)
	}

	if err != nil {
		return nil, err
	}
	defer d.release()

	p, err := d.activate(&iidIAudioClient)
	if err != nil {
		return nil, err
	}

	return (*audioClient)(p), nil
}

func open(id string, c Config, flow Flow, loopback bool) (*Stream, error) {
	s := &Stream{flow: flow, loopback: loopback}

	err := com.do(func() error {
		err := s.init(id, c)
		if err != nil {
			s.releaseAll()
		}

		return err
	})
	if err != nil {
		return nil, err
	}

	return s, nil
}

func (s *Stream) init(id string, c Config) error {
	client, err := activateClient(id, s.flow)
	if err != nil {
		return err
	}

	s.client = client

	mix, err := client.mixFormat()
	if err != nil {
		return err
	}

	mix.Buffer = 0

	if c.Rate == 0 {
		c.Rate = mix.Rate
	}

	if c.Channels == 0 {
		c.Channels = mix.Channels
	}

	if c.Format == FormatUnknown {
		c.Format = mix.Format
	}

	w, err := c.waveFormat()
	if err != nil {
		return err
	}

	flags := uint32(streamFlagsEventCallback | streamFlagsNoPersist)

	if s.loopback {
		flags |= streamFlagsLoopback
	}

	switch {
	case c.Exclusive:
		if err := s.initExclusive(id, &c, w, flags); err != nil {
			return err
		}
	case c.LowLatency:
		if err := s.initLowLatency(&c, mix, w, flags); err != nil {
			return err
		}
	default:
		if c.Buffer <= 0 {
			c.Buffer = defaultBuffer
		}

		flags |= streamFlagsAutoConvertPCM | streamFlagsSrcDefaultQuality

		if err := client.initialize(shareModeShared, flags, int64(c.Buffer/100), 0, w); err != nil {
			return err
		}
	}

	client = s.client

	if s.frames, err = client.bufferSize(); err != nil {
		return err
	}

	if !c.Exclusive && !c.LowLatency {
		c.Buffer = time.Duration(s.frames) * time.Second / time.Duration(c.Rate)
	}

	h, _, e := procCreateEventW.Call(0, 0, 0, 0)
	if h == 0 {
		return e
	}

	s.event = syscall.Handle(h)

	if err := client.setEventHandle(s.event); err != nil {
		return err
	}

	if s.flow == Render && !s.loopback {
		p, err := client.service(&iidIAudioRenderClient)
		if err != nil {
			return err
		}

		s.render = (*renderClient)(p)
	} else {
		p, err := client.service(&iidIAudioCaptureClient)
		if err != nil {
			return err
		}

		s.capture = (*captureClient)(p)
	}

	p, err := client.service(&iidIAudioClock)
	if err != nil {
		return err
	}

	s.clock = (*audioClock)(p)

	if p, err := client.service(&iidISimpleAudioVolume); err == nil {
		s.volume = (*simpleVolume)(p)
	}

	if s.freq, err = s.clock.frequency(); err != nil {
		return err
	}

	s.cfg = c
	s.frameSize = c.FrameSize()

	return nil
}

func (s *Stream) initExclusive(id string, c *Config, w *waveFormatExtensible, flags uint32) error {
	def, minimum, err := s.client.devicePeriod()
	if err != nil {
		return err
	}

	hns := int64(c.Buffer / 100)
	if hns <= 0 {
		hns = def
	}

	hns = max(hns, minimum)

	for try := 0; ; try++ {
		err := s.client.initialize(shareModeExclusive, flags, hns, hns, w)
		if err == nil {
			c.Buffer = time.Duration(hns) * 100

			return nil
		}

		switch {
		case try == 7:
			return err
		case errors.Is(err, HRESULT(audclntEBufferSizeNotAligned)):
			frames, ferr := s.client.bufferSize()
			if ferr != nil {
				return ferr
			}

			hns = int64(1e7*float64(frames)/float64(c.Rate) + .5)
		case errors.Is(err, HRESULT(audclntEInvalidDevicePeriod)) && hns < 5000000:
			hns *= 2
		default:
			return err
		}

		s.client.release()
		s.client = nil

		if s.client, err = activateClient(id, s.flow); err != nil {
			return err
		}
	}
}

func (s *Stream) initLowLatency(c *Config, mix Config, w *waveFormatExtensible, flags uint32) error {
	want := mix
	want.Exclusive, want.LowLatency, want.Buffer = c.Exclusive, c.LowLatency, c.Buffer

	if *c != want {
		return ErrUnsupportedFormat
	}

	p, err := queryInterface(unsafe.Pointer(s.client), &iidIAudioClient3)
	if err != nil {
		return err
	}

	c3 := (*audioClient)(p)
	defer c3.release()

	_, fund, minimum, maximum, err := c3.sharedModeEnginePeriod(w)
	if err != nil {
		return err
	}

	period := minimum
	if c.Buffer > 0 {
		period = uint32(int64(c.Buffer) * int64(c.Rate) / int64(time.Second))
		period = min(max(period/fund*fund, minimum), maximum)
	}

	if err := c3.initializeSharedAudioStream(flags&^streamFlagsNoPersist, period, w); err != nil {
		return err
	}

	c.Buffer = time.Duration(period) * time.Second / time.Duration(c.Rate)

	return nil
}

func (s *Stream) releaseAll() {
	if s.render != nil {
		s.render.release()
		s.render = nil
	}

	if s.capture != nil {
		s.capture.release()
		s.capture = nil
	}

	if s.clock != nil {
		s.clock.release()
		s.clock = nil
	}

	if s.volume != nil {
		s.volume.release()
		s.volume = nil
	}

	if s.client != nil {
		s.client.release()
		s.client = nil
	}

	if s.event != 0 {
		_ = syscall.CloseHandle(s.event)
		s.event = 0
	}
}

// Config is the stream's format and buffer duration.
func (s *Stream) Config() Config { return s.cfg }

// BufferFrames is the size of the endpoint buffer in frames.
func (s *Stream) BufferFrames() int { return int(s.frames) }

// Latency is the maximum stream latency reported by the engine.
func (s *Stream) Latency() (time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return 0, ErrClosed
	}

	t, err := s.client.streamLatency()

	return time.Duration(t) * 100, err
}

// Position is the number of frames played or captured since the start.
func (s *Stream) Position() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return 0, ErrClosed
	}

	p, err := s.clock.position()
	if err != nil || s.freq == 0 {
		return 0, err
	}

	return p * uint64(s.cfg.Rate) / s.freq, nil
}

func (s *Stream) sessionVolume() (*simpleVolume, error) {
	if s.closed {
		return nil, ErrClosed
	}

	if s.volume == nil {
		return nil, HRESULT(eNoInterface)
	}

	return s.volume, nil
}

// Volume is the volume of the stream's session as a scalar from 0 to 1.
func (s *Stream) Volume() (float32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	v, err := s.sessionVolume()
	if err != nil {
		return 0, err
	}

	return v.volume()
}

// SetVolume sets the volume of the stream's session as a scalar from 0 to 1.
func (s *Stream) SetVolume(f float32) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	v, err := s.sessionVolume()
	if err != nil {
		return err
	}

	return v.setVolume(f)
}

// Mute reports whether the stream's session is muted.
func (s *Stream) Mute() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	v, err := s.sessionVolume()
	if err != nil {
		return false, err
	}

	return v.mute()
}

// SetMute mutes or unmutes the stream's session.
func (s *Stream) SetMute(m bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	v, err := s.sessionVolume()
	if err != nil {
		return err
	}

	return v.setMute(m)
}

// Discontinuities is the number of capture packets the engine flagged as following a gap.
func (s *Stream) Discontinuities() int {
	return int(s.discont.Load())
}

// Start starts the stream.
func (s *Stream) Start() error {
	s.io.Lock()
	defer s.io.Unlock()

	return s.start()
}

func (s *Stream) start() error {
	if s.closed {
		return ErrClosed
	}

	if s.started {
		return nil
	}

	if err := s.client.start(); err != nil {
		return err
	}

	s.started = true

	return nil
}

// Stop stops the stream and discards buffered audio.
func (s *Stream) Stop() error {
	s.io.Lock()
	defer s.io.Unlock()

	return s.stop()
}

func (s *Stream) stop() error {
	if s.closed {
		return ErrClosed
	}

	s.pend = s.pend[:0]
	s.xbuf = s.xbuf[:0]

	if s.started {
		if err := s.client.stop(); err != nil {
			return err
		}

		s.started = false
	}

	return s.client.reset()
}

func (s *Stream) wait() (bool, error) {
	ms := uint32(2*s.cfg.Buffer/time.Millisecond) + 100

	ev, err := syscall.WaitForSingleObject(s.event, ms)
	if err != nil {
		return false, err
	}

	if s.closing.Load() {
		return false, ErrClosed
	}

	return ev == syscall.WAIT_OBJECT_0, nil
}

func (s *Stream) waitPeriod() error {
	for {
		ok, err := s.wait()
		if err != nil || ok {
			return err
		}

		if _, err := s.client.currentPadding(); err != nil {
			return err
		}
	}
}

// Write queues interleaved frames, starting the stream once the buffer is full.
func (s *Stream) Write(p []byte) (int, error) {
	s.io.Lock()
	defer s.io.Unlock()

	if s.closed || s.closing.Load() {
		return 0, ErrClosed
	}

	if s.render == nil {
		return 0, ErrWrongDirection
	}

	if s.cfg.Exclusive {
		return s.writeExclusive(p)
	}

	fs := s.frameSize
	total := len(p) / fs
	done := 0

	for done < total {
		pad, err := s.client.currentPadding()
		if err != nil {
			return done * fs, err
		}

		avail := int(s.frames) - int(pad)
		if avail <= 0 {
			if err := s.start(); err != nil {
				return done * fs, err
			}

			if _, err := s.wait(); err != nil {
				return done * fs, err
			}

			continue
		}

		n := min(avail, total-done)

		buf, err := s.render.buffer(uint32(n))
		if err != nil {
			return done * fs, err
		}

		copy(unsafe.Slice((*byte)(buf), n*fs), p[done*fs:])

		if err := s.render.releaseBuffer(uint32(n), 0); err != nil {
			return done * fs, err
		}

		done += n
	}

	if len(p)%fs != 0 {
		return done * fs, ErrPartialFrame
	}

	return done * fs, nil
}

func (s *Stream) writeExclusive(p []byte) (int, error) {
	fs := s.frameSize
	whole := len(p) / fs * fs
	size := int(s.frames) * fs
	done := 0

	for done < whole {
		k := min(size-len(s.xbuf), whole-done)
		s.xbuf = append(s.xbuf, p[done:done+k]...)
		done += k

		if len(s.xbuf) == size {
			if err := s.pushExclusive(); err != nil {
				own := min(len(s.xbuf), done)
				s.xbuf = s.xbuf[:len(s.xbuf)-own]

				return done - own, err
			}
		}
	}

	if len(p)%fs != 0 {
		return done, ErrPartialFrame
	}

	return done, nil
}

func (s *Stream) pushExclusive() error {
	if s.started {
		if err := s.waitPeriod(); err != nil {
			return err
		}
	}

	buf, err := s.render.buffer(s.frames)
	if err != nil {
		return err
	}

	copy(unsafe.Slice((*byte)(buf), len(s.xbuf)), s.xbuf)

	if err := s.render.releaseBuffer(s.frames, 0); err != nil {
		return err
	}

	s.xbuf = s.xbuf[:0]

	return s.start()
}

// Drain waits until everything written has played and stops the stream.
func (s *Stream) Drain() error {
	s.io.Lock()
	defer s.io.Unlock()

	if s.closed {
		return ErrClosed
	}

	if s.render == nil {
		return ErrWrongDirection
	}

	if s.cfg.Exclusive {
		if len(s.xbuf) > 0 {
			s.xbuf = append(s.xbuf, make([]byte, int(s.frames)*s.frameSize-len(s.xbuf))...)

			if err := s.pushExclusive(); err != nil {
				return err
			}
		}

		if s.started {
			for range 2 {
				if err := s.waitPeriod(); err != nil {
					return err
				}
			}
		}

		return s.stop()
	}

	if err := s.start(); err != nil {
		return err
	}

	for {
		pad, err := s.client.currentPadding()
		if err != nil {
			return err
		}

		if pad == 0 {
			break
		}

		if _, err := s.wait(); err != nil {
			return err
		}
	}

	return s.stop()
}

// Read captures interleaved frames until p is full, starting the stream.
func (s *Stream) Read(p []byte) (int, error) {
	s.io.Lock()
	defer s.io.Unlock()

	if s.closed || s.closing.Load() {
		return 0, ErrClosed
	}

	if s.capture == nil {
		return 0, ErrWrongDirection
	}

	if err := s.start(); err != nil {
		return 0, err
	}

	fs := s.frameSize
	want := len(p) / fs * fs
	got := copy(p[:want], s.pend)
	s.pend = s.pend[:copy(s.pend, s.pend[got:])]

	for got < want {
		data, n, flags, empty, err := s.capture.buffer()
		if err != nil {
			return got, err
		}

		if empty {
			if _, err := s.wait(); err != nil {
				return got, err
			}

			continue
		}

		if flags&bufferFlagsDataDiscontinuity != 0 {
			s.discont.Add(1)
		}

		size := int(n) * fs

		var src []byte
		if flags&bufferFlagsSilent == 0 && data != nil {
			src = unsafe.Slice((*byte)(data), size)
		}

		k := min(size, want-got)

		if src != nil {
			copy(p[got:got+k], src)
			s.pend = append(s.pend, src[k:]...)
		} else {
			clear(p[got : got+k])
			s.pend = append(s.pend, make([]byte, size-k)...)
		}

		got += k

		if err := s.capture.releaseBuffer(n); err != nil {
			return got, err
		}
	}

	if len(p)%fs != 0 {
		return got, ErrPartialFrame
	}

	return got, nil
}

// Close stops the stream and releases it; a blocked Write or Read returns ErrClosed.
func (s *Stream) Close() error {
	if s.closing.Swap(true) {
		return nil
	}

	if s.event != 0 {
		_, _, _ = procSetEvent.Call(uintptr(s.event))
	}

	s.io.Lock()
	defer s.io.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		_ = s.client.stop()
		s.started = false
	}

	s.closed = true

	return com.do(func() error {
		s.releaseAll()

		return nil
	})
}
