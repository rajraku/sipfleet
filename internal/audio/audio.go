// Package audio holds the small DSP pieces SipFleet needs: G.711 encode and
// decode, peak levels, test tones, a tone detector, frame queues and a mixer.
//
// Everything works on 20 ms frames of 8 kHz, 16-bit mono PCM: 160 samples.
package audio

import (
	"math"

	"github.com/zaf/g711"
)

const (
	SampleRate = 8000
	FrameLen   = 160 // samples in 20 ms at 8 kHz
)

// Frame is 20 ms of 8 kHz mono PCM.
type Frame [FrameLen]int16

// Payload types of the two G.711 codecs SipFleet speaks.
const (
	PCMU = 0
	PCMA = 8
)

// Decode turns a G.711 payload into a frame. A short payload leaves the rest
// of the frame silent; a long one is cut.
func Decode(pt uint8, payload []byte, f *Frame) {
	n := len(payload)
	if n > FrameLen {
		n = FrameLen
	}
	for i := 0; i < n; i++ {
		if pt == PCMA {
			f[i] = g711.DecodeAlawFrame(payload[i])
		} else {
			f[i] = g711.DecodeUlawFrame(payload[i])
		}
	}
	for i := n; i < FrameLen; i++ {
		f[i] = 0
	}
}

// Encode turns a frame into a G.711 payload, appending to dst.
func Encode(pt uint8, f *Frame, dst []byte) []byte {
	for _, s := range f {
		if pt == PCMA {
			dst = append(dst, g711.EncodeAlawFrame(s))
		} else {
			dst = append(dst, g711.EncodeUlawFrame(s))
		}
	}
	return dst
}

// Peak returns the frame peak scaled to 0..255, the value the browser draws.
func Peak(f *Frame) uint8 {
	m := 0
	for _, v := range f {
		a := int(v)
		if a < 0 {
			a = -a
		}
		if a > m {
			m = a
		}
	}
	return uint8(m * 255 / 32768)
}

// Tone makes a steady sine tone, keeping phase between frames.
type Tone struct {
	Freq  float64
	Amp   float64 // 0..1
	phase float64
}

// Next fills f with the next 20 ms of the tone.
func (t *Tone) Next(f *Frame) {
	step := 2 * math.Pi * t.Freq / SampleRate
	for i := range f {
		f[i] = int16(t.Amp * 32767 * math.Sin(t.phase))
		t.phase += step
	}
	t.phase = math.Mod(t.phase, 2*math.Pi)
}

// Ratio returns how much of the frame's energy sits at freq (0..1), using
// the Goertzel algorithm. 1 kHz in a 160-sample frame lands exactly on a bin.
func Ratio(f *Frame, freq float64) float64 {
	n := float64(FrameLen)
	k := math.Round(n * freq / SampleRate)
	w := 2 * math.Pi * k / n
	c := 2 * math.Cos(w)
	var s1, s2, total float64
	for _, v := range f {
		x := float64(v)
		total += x * x
		s0 := x + c*s1 - s2
		s2, s1 = s1, s0
	}
	if total == 0 {
		return 0
	}
	power := s1*s1 + s2*s2 - c*s1*s2
	return 2 * power / (n * total)
}

// Meter counts frames and the frames in which a given tone dominates.
type Meter struct {
	Freq    float64
	Frames  int
	Hits    int
	MaxPeak uint8
}

// Add measures one frame.
func (m *Meter) Add(f *Frame) {
	m.Frames++
	if p := Peak(f); p > m.MaxPeak {
		m.MaxPeak = p
	}
	if m.Freq > 0 && Ratio(f, m.Freq) > 0.6 {
		m.Hits++
	}
}

// Detected reports whether the tone was in most of at least 10 frames.
func (m *Meter) Detected() bool { return m.Frames >= 10 && m.Hits*2 > m.Frames }

// Mix adds the frames in srcs, each scaled by its gain, into dst. When the
// sum would clip, the whole frame is scaled down so loud phones never
// distort each other. It returns false when there was nothing to mix.
func Mix(dst *Frame, srcs []*Frame, gains []float64) bool {
	if len(srcs) == 0 {
		*dst = Frame{}
		return false
	}
	var acc [FrameLen]float64
	peak := 0.0
	for j, s := range srcs {
		g := 1.0
		if j < len(gains) {
			g = gains[j]
		}
		for i, v := range s {
			acc[i] += float64(v) * g
		}
	}
	for _, v := range acc {
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}
	scale := 1.0
	if peak > 32767 {
		scale = 32767 / peak
	}
	for i, v := range acc {
		dst[i] = int16(v * scale)
	}
	return true
}
