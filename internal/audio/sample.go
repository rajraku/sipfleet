package audio

import "math"

// Sample is the clip Lab line 602 plays: a short tune made in code, so the
// repository ships no recording. Each note is a pure tone with a soft attack
// and release, which makes gaps easy to hear and to measure.
type Sample struct {
	notes []float64 // Hz, 0 = rest
	i     int       // frame index
}

// framesPerNote is 400 ms per note.
const framesPerNote = 20

// NewSample returns the 602 tune: an A minor arpeggio up and down, about 4.8 s.
func NewSample() *Sample {
	return &Sample{notes: []float64{440, 523.25, 659.25, 880, 659.25, 523.25, 440, 0, 392, 493.88, 587.33, 0}}
}

// Frames is the length of the clip in 20 ms frames.
func (s *Sample) Frames() int { return len(s.notes) * framesPerNote }

// Next fills f with the next frame and reports false once the clip is over.
func (s *Sample) Next(f *Frame) bool {
	if s.i >= s.Frames() {
		return false
	}
	note := s.notes[s.i/framesPerNote]
	pos := s.i % framesPerNote
	for k := range f {
		if note == 0 {
			f[k] = 0
			continue
		}
		t := float64(s.i*FrameLen+k) / SampleRate
		env := 1.0
		n := float64(pos*FrameLen+k) / float64(framesPerNote*FrameLen)
		if n < 0.05 {
			env = n / 0.05
		} else if n > 0.85 {
			env = (1 - n) / 0.15
		}
		f[k] = int16(0.35 * 32767 * env * math.Sin(2*math.Pi*note*t))
	}
	s.i++
	return true
}
