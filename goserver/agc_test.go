package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func makeAGCFrame(amp float64, n int) []byte {
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := amp * math.Sin(2*math.Pi*float64(i)/48.0)
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(v*32767)))
	}
	return pcm
}

func frameRMSAndPeak(pcm []byte) (float64, float64) {
	n := len(pcm) / 2
	var sum float64
	var peak float64
	for i := 0; i < n; i++ {
		v := math.Abs(float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768.0)
		sum += v * v
		if v > peak {
			peak = v
		}
	}
	return math.Sqrt(sum / float64(n)), peak
}

func TestMicAGCBoostsQuietSpeech(t *testing.T) {
	agc := NewMicAGC()
	var out []byte
	for i := 0; i < 100; i++ {
		out = agc.Process(makeAGCFrame(0.02, frameFrames))
	}
	rms, _ := frameRMSAndPeak(out)
	// Target is 0.12; after 2 s of release ramp RMS should be well above 0.06.
	if rms < 0.06 || rms > 0.14 {
		t.Fatalf("boosted RMS = %.4f, want near 0.12", rms)
	}
}

func TestMicAGCAttenuatesAndLimitsLoudSignal(t *testing.T) {
	agc := NewMicAGC()
	// Frame of near-full-scale square-ish peaks above limiter knee.
	loud := make([]byte, frameFrames*2)
	for i := 0; i < frameFrames; i++ {
		v := int16(31000)
		if i%2 == 0 {
			v = -31000
		}
		binary.LittleEndian.PutUint16(loud[2*i:], uint16(v))
	}
	var out []byte
	for i := 0; i < 30; i++ {
		out = agc.Process(loud)
	}
	_, peak := frameRMSAndPeak(out)
	if peak > 1.0 || peak > 0.99 {
		t.Fatalf("limiter peak = %.4f, expected bounded below full scale", peak)
	}
	// minGain 0.5 * 0.945 ≈ 0.47 plus limiter stays below loud input.
	if peak > 0.6 {
		t.Fatalf("loud signal peak = %.4f, expected attenuation", peak)
	}
}

func TestMicAGCNoiseGatePreventsSilenceBoost(t *testing.T) {
	agc := NewMicAGC()
	// Normalize a moderate signal first, then feed tiny noise below the gate.
	for i := 0; i < 50; i++ {
		agc.Process(makeAGCFrame(0.08, frameFrames))
	}
	var out []byte
	for i := 0; i < 50; i++ {
		out = agc.Process(makeAGCFrame(0.0015, frameFrames)) // below 0.003 gate
	}
	rms, _ := frameRMSAndPeak(out)
	if rms > 0.02 {
		t.Fatalf("noise below gate got amplified to RMS %.4f", rms)
	}
}

func TestMicAGCPreservesLengthAndBypass(t *testing.T) {
	agc := NewMicAGC()
	in := makeAGCFrame(0.05, 480)
	if out := agc.Process(in); len(out) != len(in) {
		t.Fatalf("length = %d, want %d", len(out), len(in))
	}
	agc.SetEnabled(false)
	in = makeAGCFrame(0.3, frameFrames)
	if out := agc.Process(in); string(out) != string(in) {
		t.Fatal("disabled AGC must pass PCM unchanged")
	}
}

func TestBridgeBrowserNSCapsAndRestoresDenoise(t *testing.T) {
	d := NewDenoiser(0.75)
	b := NewBridge("tok", t.TempDir(), false, "", "", d)
	strength, enabled := b.setBrowserNoiseSuppression(true)
	if !enabled || math.Abs(strength-browserNSStrengthCap) > 1e-9 || math.Abs(d.Strength()-browserNSStrengthCap) > 1e-9 {
		t.Fatalf("browser NS on strength = %.3f (enabled=%v), want %.2f", d.Strength(), enabled, browserNSStrengthCap)
	}
	b.setBrowserNoiseSuppression(false)
	if math.Abs(d.Strength()-0.75) > 1e-9 {
		t.Fatalf("browser NS off strength = %.3f, want restored 0.75", d.Strength())
	}

	b.setBrowserNoiseSuppression(true)
	b.finishClientSession(nil, func() {})
	if math.Abs(d.Strength()-0.75) > 1e-9 {
		t.Fatalf("disconnect strength = %.3f, want restored 0.75", d.Strength())
	}
	if got := b.Status()["browserNoiseSuppression"]; got != false {
		t.Fatalf("status browserNoiseSuppression = %v, want false", got)
	}
}
