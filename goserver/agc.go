package main

import (
	"encoding/binary"
	"math"
	"sync"
)

// MicAGC applies envelope-based gain normalization AFTER denoising, followed by
// a soft limiter. It must run after the denoiser so gain boosts never distort
// the denoiser's noise-floor tracking, and freezes its gain when input falls
// below a low noise gate so silence between sentences does not pump noise.
type MicAGC struct {
	mu sync.Mutex

	enabled      bool
	targetRMS    float64 // ~ -18.4 dBFS for speech
	minGain      float64
	maxGain      float64
	noiseGateRMS float64
	limitKnee    float64
	attackAlpha  float64
	releaseAlpha float64

	gain     float64
	prevGain float64
}

// NewMicAGC creates a microphone AGC tuned for speech on 48 kHz / 20 ms frames.
func NewMicAGC() *MicAGC {
	const frameMS = 20.0
	const attackTC = 40.0
	const releaseTC = 300.0
	return &MicAGC{
		enabled:      true,
		targetRMS:    0.12,
		minGain:      0.5,
		maxGain:      8.0,
		noiseGateRMS: 0.003, // ~ -50 dBFS; below this freeze gain to avoid pumping
		limitKnee:    0.85,  // soft-limit peaks above -1.4 dBFS into [0.85, 1.0]
		attackAlpha:  1 - math.Exp(-frameMS/attackTC),
		releaseAlpha: 1 - math.Exp(-frameMS/releaseTC),
		gain:         1.0,
		prevGain:     1.0,
	}
}

// Enabled reports whether processing is active.
func (a *MicAGC) Enabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.enabled
}

// SetEnabled toggles AGC processing.
func (a *MicAGC) SetEnabled(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.enabled = enabled
}

// Process normalizes one frame of 16-bit little-endian mono PCM and returns a
// slice of the same byte length. Below the noise gate, gain is held constant so
// background hiss is not amplified between words.
func (a *MicAGC) Process(pcm []byte) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()

	samples := len(pcm) / 2
	if samples == 0 || !a.enabled {
		out := make([]byte, len(pcm))
		copy(out, pcm)
		return out
	}

	var sumSq float64
	vals := make([]float64, samples)
	for i := 0; i < samples; i++ {
		v := float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768.0
		vals[i] = v
		sumSq += v * v
	}
	rms := math.Sqrt(sumSq / float64(samples))

	desired := a.gain
	if rms >= a.noiseGateRMS {
		desired = a.targetRMS / rms
		if desired > a.maxGain {
			desired = a.maxGain
		} else if desired < a.minGain {
			desired = a.minGain
		}
	}

	alpha := a.releaseAlpha
	if desired < a.gain {
		alpha = a.attackAlpha
	}
	a.prevGain = a.gain
	a.gain = a.gain + alpha*(desired-a.gain)

	out := make([]byte, len(pcm))
	for i := 0; i < samples; i++ {
		t := float64(i+1) / float64(samples)
		g := a.prevGain + (a.gain-a.prevGain)*t
		y := vals[i] * g
		y = a.softLimit(y)
		if y > 1 {
			y = 1
		} else if y < -1 {
			y = -1
		}
		binary.LittleEndian.PutUint16(out[2*i:], uint16(int16(math.Round(y*32767))))
	}
	return out
}

// softLimit passes signals below limitKnee untouched and smoothly compresses
// overshoot asymptotically toward full scale without hard clipping.
func (a *MicAGC) softLimit(y float64) float64 {
	limit := a.limitKnee
	if y > limit {
		return limit + (1-limit)*math.Tanh((y-limit)/(1-limit))
	}
	if y < -limit {
		return -limit + (limit-1)*math.Tanh((-limit-y)/(1-limit))
	}
	return y
}
