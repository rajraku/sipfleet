package audio

import "testing"

func TestToneRoundTripAndDetect(t *testing.T) {
	for _, pt := range []uint8{PCMU, PCMA} {
		tone := Tone{Freq: 1000, Amp: 0.4}
		m := Meter{Freq: 1000}
		for i := 0; i < 50; i++ {
			var f, g Frame
			tone.Next(&f)
			Decode(pt, Encode(pt, &f, nil), &g)
			m.Add(&g)
		}
		if !m.Detected() {
			t.Fatalf("pt %d: 1 kHz not detected: %+v", pt, m)
		}
		if m.MaxPeak < 90 || m.MaxPeak > 110 {
			t.Fatalf("pt %d: peak %d, want about 102", pt, m.MaxPeak)
		}
	}
}

func TestMixScalesInsteadOfClipping(t *testing.T) {
	var a, b, out Frame
	for i := range a {
		a[i], b[i] = 30000, 30000
	}
	if !Mix(&out, []*Frame{&a, &b}, nil) {
		t.Fatal("nothing mixed")
	}
	if out[0] != 32767 {
		t.Fatalf("got %d, want scaled to 32767", out[0])
	}
	Mix(&out, []*Frame{&a, &b}, []float64{0.5, 0})
	if out[0] != 15000 {
		t.Fatalf("gain: got %d, want 15000", out[0])
	}
}

func TestQueueDropsOldest(t *testing.T) {
	q := NewQueue(3)
	for i := 0; i < 5; i++ {
		var f Frame
		f[0] = int16(i)
		q.Push(&f)
	}
	var f Frame
	if !q.Pop(&f) || f[0] != 2 || q.Dropped != 2 || q.Len() != 2 {
		t.Fatalf("got first %d dropped %d len %d", f[0], q.Dropped, q.Len())
	}
}

func TestSampleLength(t *testing.T) {
	s := NewSample()
	n := 0
	var f Frame
	for s.Next(&f) {
		n++
	}
	if n != 240 {
		t.Fatalf("got %d frames, want 240", n)
	}
}
