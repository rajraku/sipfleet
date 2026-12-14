// Package tone makes and measures G.711 test tones for the spike.
package tone

import (
	"encoding/binary"
	"math"

	"github.com/zaf/g711"
)

const (
	SampleRate = 8000
	FrameLen   = 160 // 20 ms at 8 kHz
)

// Gen produces 20 ms u-law frames of a sine tone, keeping phase across frames.
type Gen struct {
	Freq  float64
	Amp   float64 // 0..1
	phase float64
}

func (g *Gen) Frame() []byte {
	pcm := make([]byte, FrameLen*2)
	step := 2 * math.Pi * g.Freq / SampleRate
	for i := 0; i < FrameLen; i++ {
		v := int16(g.Amp * 32767 * math.Sin(g.phase))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(v))
		g.phase += step
	}
	g.phase = math.Mod(g.phase, 2*math.Pi)
	return g711.EncodeUlaw(pcm)
}

// Decode turns a u-law payload into int16 samples.
func Decode(ulaw []byte) []int16 {
	pcm := g711.DecodeUlaw(ulaw)
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return out
}

// Peak returns the frame peak as 0..255, the value the plan sends to the browser.
func Peak(s []int16) uint8 {
	var m int
	for _, v := range s {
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

// Ratio returns how much of the frame's energy sits at freq (0..1), using Goertzel.
func Ratio(s []int16, freq float64) float64 {
	n := len(s)
	if n == 0 {
		return 0
	}
	k := math.Round(float64(n) * freq / SampleRate)
	w := 2 * math.Pi * k / float64(n)
	c := 2 * math.Cos(w)
	var s1, s2, total float64
	for _, v := range s {
		x := float64(v)
		total += x * x
		s0 := x + c*s1 - s2
		s2, s1 = s1, s0
	}
	if total == 0 {
		return 0
	}
	power := s1*s1 + s2*s2 - c*s1*s2
	return 2 * power / (float64(n) * total)
}

// Meter counts frames and frames where a given tone dominates.
type Meter struct {
	Freq    float64
	Frames  int
	Hits    int
	MaxPeak uint8
	SumPeak int
}

func (m *Meter) Add(ulaw []byte) {
	s := Decode(ulaw)
	m.Frames++
	p := Peak(s)
	m.SumPeak += int(p)
	if p > m.MaxPeak {
		m.MaxPeak = p
	}
	if m.Freq > 0 && Ratio(s, m.Freq) > 0.6 {
		m.Hits++
	}
}

// Detected reports whether the tone was present in most frames that carried sound.
func (m *Meter) Detected() bool { return m.Frames > 10 && m.Hits*2 > m.Frames }
