package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func makeTone(seconds float64, freq, amp float64) []byte {
	total := int(sampleRate * seconds)
	pcm := make([]byte, total*2)
	for i := 0; i < total; i++ {
		v := amp * math.Sin(2*math.Pi*freq*float64(i)/sampleRate)
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(math.Round(v*32767))))
	}
	return pcm
}

func makeNoise(seconds, amp float64, seed uint64) []byte {
	total := int(sampleRate * seconds)
	pcm := make([]byte, total*2)
	x := seed
	for i := 0; i < total; i++ {
		x = x*6364136223846793005 + 1442695040888963407
		f := float64(int64(x>>33))/float64(int64(1)<<31) - 1
		v := amp * f
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(math.Round(v*32767))))
	}
	return pcm
}

func peak(v []byte) float64 {
	var p float64
	for i := 0; i+1 < len(v); i += 2 {
		x := math.Abs(float64(int16(binary.LittleEndian.Uint16(v[i:]))))
		if x > p {
			p = x
		}
	}
	return p / 32768
}

func rms(v []byte) float64 {
	var sum float64
	n := 0
	for i := 0; i+1 < len(v); i += 2 {
		x := float64(int16(binary.LittleEndian.Uint16(v[i:]))) / 32768
		sum += x * x
		n++
	}
	if n == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(n))
}

func TestDenoiserPreservesTone(t *testing.T) {
	d := NewDenoiser(0.75)
	in := makeTone(2.0, 440, 0.3)
	out := make([]byte, 0, len(in))
	for i := 0; i+micFrameBytes <= len(in); i += micFrameBytes {
		out = append(out, d.Process(in[i:i+micFrameBytes])...)
	}
	tail := out[len(out)/2:]
	if got := peak(tail); got < 0.05 {
		t.Fatalf("tone peak after denoise = %.4f, want >= 0.05", got)
	}
}

func TestDenoiserReducesNoise(t *testing.T) {
	d := NewDenoiser(0.9)
	in := makeNoise(4.0, 0.08, 42)
	out := make([]byte, 0, len(in))
	for i := 0; i+micFrameBytes <= len(in); i += micFrameBytes {
		out = append(out, d.Process(in[i:i+micFrameBytes])...)
	}
	before := rms(in[:sampleRate/2*2])
	after := rms(out[len(out)*3/4:])
	if after >= before*0.6 {
		t.Fatalf("noise rms not reduced enough: before %.4f after %.4f", before, after)
	}
}

func TestDenoiserKeepsFrameLength(t *testing.T) {
	d := NewDenoiser(0.6)
	in := makeNoise(0.5, 0.05, 7)
	for i := 0; i+micFrameBytes <= len(in); i += micFrameBytes {
		out := d.Process(in[i : i+micFrameBytes])
		if len(out) != micFrameBytes {
			t.Fatalf("output length = %d, want %d", len(out), micFrameBytes)
		}
	}
}
