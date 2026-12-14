package lab_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/rajraku/sipfleet/internal/audio"
	"github.com/rajraku/sipfleet/internal/bank"
	"github.com/rajraku/sipfleet/internal/lab"
)

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// hear listens on p for d and reports whether freq was heard.
func hear(p *bank.Phone, freq float64, d time.Duration) bool {
	tap := &bank.Tap{Q: audio.NewQueue(500)}
	p.AddTap(tap)
	defer p.RemoveTap(tap)
	time.Sleep(d)
	m := audio.Meter{Freq: freq}
	var f audio.Frame
	for tap.Q.Pop(&f) {
		m.Add(&f)
	}
	return m.Detected()
}

// talk feeds a tone into p for d, like push-to-talk.
func talk(p *bank.Phone, freq float64, d time.Duration) {
	src := new(int)
	tone := audio.Tone{Freq: freq, Amp: 0.4}
	var f audio.Frame
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		tone.Next(&f)
		p.Feed(src, &f)
		time.Sleep(20 * time.Millisecond)
	}
	p.StopFeed(src)
}

func TestLabEndToEnd(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	b, err := bank.New(bank.Config{Host: "127.0.0.1", Port: 15080, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx); err != nil {
		t.Fatal(err)
	}
	l, err := lab.New("127.0.0.1", 15070, b.Password, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Start(ctx); err != nil {
		t.Fatal(err)
	}
	target := bank.Target{Host: "127.0.0.1", Port: 15070}
	var phones []*bank.Phone
	for i, u := range []string{"2001", "2002", "2003"} {
		p, err := b.Put(bank.PhoneConfig{ID: int64(i + 1), Username: u, Password: "pw" + u, Target: target, Enabled: true, AutoAnswer: u == "2002"})
		if err != nil {
			t.Fatal(err)
		}
		p.StartRegister()
		phones = append(phones, p)
	}
	defer func() {
		if t.Failed() {
			for _, p := range phones {
				t.Logf("phone %d: %+v", p.ID(), p.Status())
				for _, e := range b.Log.Phone(p.ID()) {
					t.Logf("  %s %s %d %s %s", e.Kind, e.Method, e.Status, e.Text, e.Start)
				}
			}
		}
	}()
	waitFor(t, "registration", 5*time.Second, func() bool {
		for _, p := range phones {
			if p.Status().Reg != bank.RegRegistered {
				return false
			}
		}
		return true
	})
	a, bb, c := phones[0], phones[1], phones[2]
	active := func(p *bank.Phone) func() bool {
		return func() bool { return p.Status().Call.State == bank.CallActive }
	}
	idle := func(p *bank.Phone) func() bool {
		return func() bool { return p.Status().Call.State == "" || p.Status().Call.State == bank.CallIdle }
	}

	t.Run("tone 601", func(t *testing.T) {
		if err := a.Dial("601"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer", 3*time.Second, active(a))
		if !hear(a, 1000, time.Second) {
			t.Error("no 1 kHz tone heard")
		}
		if rx, _ := a.Levels(); rx == 0 {
			t.Error("receive level is zero during the tone")
		}
		a.Hangup()
		waitFor(t, "hangup", 3*time.Second, idle(a))
	})

	t.Run("echo 600 with push-to-talk", func(t *testing.T) {
		if err := a.Dial("600"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer", 3*time.Second, active(a))
		go talk(a, 700, 1500*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
		if !hear(a, 700, time.Second) {
			t.Error("our 700 Hz tone did not come back")
		}
		a.Hangup()
		waitFor(t, "hangup", 3*time.Second, idle(a))
	})

	t.Run("phone to phone", func(t *testing.T) {
		if err := a.Dial("2002"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer", 3*time.Second, active(a))
		waitFor(t, "callee answer", 3*time.Second, active(bb))
		go talk(bb, 500, 1500*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
		if !hear(a, 500, time.Second) {
			t.Error("2001 did not hear 2002")
		}
		a.Hangup()
		waitFor(t, "callee hangup", 3*time.Second, idle(bb))
	})

	t.Run("manual answer", func(t *testing.T) {
		if err := a.Dial("2003"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "ringing", 3*time.Second, func() bool { return c.Status().Call.State == bank.CallIncoming })
		waitFor(t, "caller hears ringing", 3*time.Second, func() bool { return a.Status().Call.State == bank.CallRinging })
		if err := c.Answer(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer", 3*time.Second, active(a))
		c.Hangup()
		waitFor(t, "caller sees hangup", 3*time.Second, idle(a))
	})

	t.Run("dtmf 603", func(t *testing.T) {
		if err := a.Dial("603"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer", 3*time.Second, active(a))
		time.Sleep(200 * time.Millisecond)
		if err := a.SendDTMF("42#"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "digits echoed", 5*time.Second, func() bool {
			got := ""
			for _, e := range b.Log.Phone(a.ID()) {
				if strings.HasPrefix(e.Text, "DTMF received: ") {
					got += strings.TrimPrefix(e.Text, "DTMF received: ")
				}
			}
			return strings.Contains(got, "42#")
		})
		a.Hangup()
		waitFor(t, "hangup", 3*time.Second, idle(a))
	})

	t.Run("room 800", func(t *testing.T) {
		_ = a.Dial("800")
		_ = c.Dial("800")
		waitFor(t, "both in room", 3*time.Second, func() bool { return l.RoomSize() == 2 })
		go talk(c, 900, 1500*time.Millisecond)
		time.Sleep(300 * time.Millisecond)
		if !hear(a, 900, time.Second) {
			t.Error("2001 did not hear 2003 in the room")
		}
		a.Hangup()
		c.Hangup()
		waitFor(t, "room empty", 3*time.Second, func() bool { return l.RoomSize() == 0 })
	})

	t.Run("busy and unknown", func(t *testing.T) {
		_ = a.Dial("486")
		waitFor(t, "486 ends the call", 3*time.Second, idle(a))
		_ = a.Dial("9999")
		waitFor(t, "404 ends the call", 3*time.Second, idle(a))
		text := ""
		for _, e := range b.Log.Phone(a.ID()) {
			text += e.Method + " " + itoa(e.Status) + " " + e.Text + "\n"
		}
		for _, want := range []string{"REGISTER", " 401", "INVITE", " 200", "BYE", " 486", " 404"} {
			if !strings.Contains(text, want) {
				t.Errorf("log of 2001 is missing %q", want)
			}
		}
	})

	sctx, sc := context.WithTimeout(context.Background(), 5*time.Second)
	defer sc()
	b.Stop(sctx)
	waitFor(t, "unregister", 3*time.Second, func() bool { return !l.Registered("2001") })
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
