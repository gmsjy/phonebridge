package main

import (
	"encoding/binary"
	"math"
	"sync"
)

const (
	denoiseFFT     = 512
	denoiseHop     = 240
	denoiseBins    = denoiseFFT/2 + 1
	denoisePrefill = denoiseFFT
)

// Denoiser is a lightweight, streaming speech-oriented noise suppressor.
//
// It combines a low-frequency high-pass filter with a short-time spectral
// Wiener filter. Noise is learned only from frames that look noise-like
// (high spectral flatness or low energy), which keeps steady tonal signals
// such as a test tone from being learned as noise. The output length always
// matches the input length; content is delayed by denoisePrefill samples
// (about 10.7 ms at 48 kHz), with a zero-filled startup window.
type Denoiser struct {
	mu       sync.Mutex
	strength float64

	plan   *fftPlan
	window []float64
	norm   []float64

	hpA  float64
	hpX  float64
	hpY  float64
	in   []float64
	ola  []float64
	outQ []int16

	re  []float64
	im  []float64
	pow []float64

	noisePow   []float64
	rawGain    []float64
	gainSmooth []float64
	noisePower float64
}

// NewDenoiser creates a denoiser. Strength is clamped to [0, 1]; 0 bypasses
// the filter, and higher values apply more suppression.
func NewDenoiser(strength float64) *Denoiser {
	if math.IsNaN(strength) || strength < 0 {
		strength = 0
	}
	if strength > 1 {
		strength = 1
	}

	d := &Denoiser{
		strength:   strength,
		plan:       newFFTPlan(denoiseFFT),
		window:     make([]float64, denoiseFFT),
		norm:       make([]float64, denoiseHop),
		in:         make([]float64, 0, denoisePrefill+frameFrames*2),
		ola:        make([]float64, denoiseFFT),
		re:         make([]float64, denoiseFFT),
		im:         make([]float64, denoiseFFT),
		pow:        make([]float64, denoiseBins),
		noisePow:   make([]float64, denoiseBins),
		rawGain:    make([]float64, denoiseBins),
		gainSmooth: make([]float64, denoiseBins),
		noisePower: 0.0008,
	}

	for i := 0; i < denoiseFFT; i++ {
		d.window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(denoiseFFT-1))
	}
	for j := 0; j < denoiseHop; j++ {
		var sum float64
		for k := 0; j+k*denoiseHop < denoiseFFT; k++ {
			w := d.window[j+k*denoiseHop]
			sum += w * w
		}
		if sum < 1e-9 {
			sum = 1
		}
		d.norm[j] = sum
	}
	for i := range d.gainSmooth {
		d.gainSmooth[i] = 1
	}

	d.hpA = 1 / (1 + 2*math.Pi*90/sampleRate)
	d.in = append(d.in, make([]float64, denoisePrefill)...)
	return d
}

// Strength returns the current suppression strength.
func (d *Denoiser) Strength() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.strength
}

// SetStrength updates the suppression strength, clamped to [0, 1].
func (d *Denoiser) SetStrength(strength float64) {
	if math.IsNaN(strength) {
		return
	}
	if strength < 0 {
		strength = 0
	} else if strength > 1 {
		strength = 1
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.strength = strength
}

// Process filters one or more PCM frames of little-endian int16 mono audio.
// The returned slice has the same byte length as pcm.
func (d *Denoiser) Process(pcm []byte) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()

	sampleCount := len(pcm) / 2
	if sampleCount == 0 || d.strength == 0 {
		d.outQ = d.outQ[:0]
		out := make([]byte, len(pcm))
		copy(out, pcm)
		return out
	}

	for i := 0; i < sampleCount; i++ {
		x := float64(int16(binary.LittleEndian.Uint16(pcm[2*i:]))) / 32768.0
		y := d.hpA * (d.hpY + x - d.hpX)
		d.hpX = x
		d.hpY = y
		d.in = append(d.in, y)
	}

	consumed := 0
	for len(d.in)-consumed >= denoiseFFT {
		d.processFrame(d.in[consumed : consumed+denoiseFFT])
		consumed += denoiseHop
	}
	if consumed > 0 {
		copy(d.in, d.in[consumed:])
		d.in = d.in[:len(d.in)-consumed]
	}

	out := make([]byte, sampleCount*2)
	available := len(d.outQ)
	for i := 0; i < sampleCount; i++ {
		var sample int16
		if i < available {
			sample = d.outQ[i]
		}
		binary.LittleEndian.PutUint16(out[2*i:], uint16(sample))
	}
	if available > sampleCount {
		copy(d.outQ, d.outQ[sampleCount:])
		d.outQ = d.outQ[:available-sampleCount]
	} else {
		d.outQ = d.outQ[:0]
	}
	return out
}

func (d *Denoiser) processFrame(frame []float64) {
	var energy float64
	for i := 0; i < denoiseFFT; i++ {
		x := frame[i]
		energy += x * x
		d.re[i] = x * d.window[i]
		d.im[i] = 0
	}
	energy /= denoiseFFT

	d.plan.transform(d.re, d.im, false)

	for b := 0; b < denoiseBins; b++ {
		d.pow[b] = d.re[b]*d.re[b] + d.im[b]*d.im[b]
	}

	lo := int(math.Ceil(150.0 * denoiseFFT / sampleRate))
	hi := int(math.Floor(6000.0 * denoiseFFT / sampleRate))
	if hi > denoiseFFT/2 {
		hi = denoiseFFT / 2
	}
	var arithmetic, logSum float64
	for b := lo; b <= hi; b++ {
		p := d.pow[b] + 1e-12
		arithmetic += p
		logSum += math.Log(p)
	}
	count := hi - lo + 1
	flatness := 1.0
	if count > 0 && arithmetic > 0 {
		flatness = math.Exp(logSum/float64(count)) / (arithmetic / float64(count))
	}

	noiseLike := flatness > 0.48 || energy < d.noisePower*1.6
	if energy < d.noisePower {
		d.noisePower = 0.85*d.noisePower + 0.15*energy
	} else if noiseLike {
		d.noisePower = 0.98*d.noisePower + 0.02*energy
	} else {
		d.noisePower = math.Min(0.05, d.noisePower*1.0005)
	}

	const (
		alpha     = 1.35
		gainFloor = 0.08
	)
	for b := 0; b < denoiseBins; b++ {
		gain := 1.0
		if noiseLike {
			d.noisePow[b] = 0.92*d.noisePow[b] + 0.08*d.pow[b]
		}
		if d.noisePow[b] > 1e-12 {
			ratio := d.pow[b] / d.noisePow[b]
			if ratio <= alpha {
				gain = 0
			} else {
				gain = (ratio - alpha) / (ratio + 0.2)
			}
		}
		gain = 1 - d.strength*(1-gain)
		if gain < gainFloor {
			gain = gainFloor
		}
		if gain > 1 {
			gain = 1
		}
		d.rawGain[b] = gain
	}

	for b := 0; b < denoiseBins; b++ {
		left := b - 1
		if left < 0 {
			left = 0
		}
		right := b + 1
		if right >= denoiseBins {
			right = denoiseBins - 1
		}
		g := 0.25*d.rawGain[left] + 0.5*d.rawGain[b] + 0.25*d.rawGain[right]
		d.gainSmooth[b] = 0.65*d.gainSmooth[b] + 0.35*g
		if d.gainSmooth[b] < gainFloor {
			d.gainSmooth[b] = gainFloor
		}
	}

	for k := 0; k < denoiseFFT; k++ {
		b := k
		if b > denoiseFFT/2 {
			b = denoiseFFT - b
		}
		g := d.gainSmooth[b]
		d.re[k] *= g
		d.im[k] *= g
	}

	d.plan.transform(d.re, d.im, true)

	for i := 0; i < denoiseFFT; i++ {
		d.ola[i] += d.window[i] * d.re[i]
	}
	for j := 0; j < denoiseHop; j++ {
		v := d.ola[j] / d.norm[j]
		var sample int16
		if v >= 1 {
			sample = 32767
		} else if v <= -1 {
			sample = -32768
		} else {
			sample = int16(math.Round(v * 32767))
		}
		d.outQ = append(d.outQ, sample)
	}
	copy(d.ola, d.ola[denoiseHop:])
	for i := denoiseFFT - denoiseHop; i < denoiseFFT; i++ {
		d.ola[i] = 0
	}
}

type fftPlan struct {
	n     int
	rev   []int
	cosTb []float64
	sinTb []float64
}

func newFFTPlan(n int) *fftPlan {
	bits := 0
	for v := n; v > 1; v >>= 1 {
		bits++
	}
	rev := make([]int, n)
	for i := 0; i < n; i++ {
		x := i
		r := 0
		for b := 0; b < bits; b++ {
			r = (r << 1) | (x & 1)
			x >>= 1
		}
		rev[i] = r
	}
	half := n / 2
	cosTb := make([]float64, half)
	sinTb := make([]float64, half)
	for i := 0; i < half; i++ {
		a := 2 * math.Pi * float64(i) / float64(n)
		cosTb[i] = math.Cos(a)
		sinTb[i] = math.Sin(a)
	}
	return &fftPlan{n: n, rev: rev, cosTb: cosTb, sinTb: sinTb}
}

func (p *fftPlan) transform(re, im []float64, inverse bool) {
	n := p.n
	for i := 0; i < n; i++ {
		j := p.rev[i]
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		half := length >> 1
		step := n / length
		for start := 0; start < n; start += length {
			for j := 0; j < half; j++ {
				idx := j * step
				wr := p.cosTb[idx]
				wi := p.sinTb[idx]
				if inverse {
					wi = -wi
				}
				a := start + j
				b := a + half
				tr := re[b]*wr - im[b]*wi
				ti := re[b]*wi + im[b]*wr
				re[b] = re[a] - tr
				im[b] = im[a] - ti
				re[a] += tr
				im[a] += ti
			}
		}
	}
	if inverse {
		scale := 1 / float64(n)
		for i := 0; i < n; i++ {
			re[i] *= scale
			im[i] *= scale
		}
	}
}
