package tone

import "testing"

func TestGoertzel(t *testing.T) {
	g := Gen{Freq: 1000, Amp: 0.5}
	m := Meter{Freq: 1000}
	o := Meter{Freq: 1450}
	for i := 0; i < 50; i++ {
		f := g.Frame()
		m.Add(f)
		o.Add(f)
	}
	if !m.Detected() || o.Detected() {
		t.Fatalf("hits 1000=%d 1450=%d", m.Hits, o.Hits)
	}
}
