//go:build e2e

// Package e2e drives a running SipFleet through its HTTP API and WebSocket,
// the way the browser does, and checks what each phone hears.
//
// Lab mode (the default) needs only SipFleet:
//
//	SIPFLEET_E2E_URL=http://127.0.0.1:8080 SIPFLEET_E2E_PASSWORD=... go test -tags e2e ./test/e2e
//
// Asterisk mode adds a SIP server, writes the generated pjsip.conf to
// SIPFLEET_E2E_CONF and runs SIPFLEET_E2E_RELOAD (a shell command, such as
// a docker cp and "pjsip reload") so Asterisk learns the phones.
//
// Settings: SIPFLEET_E2E_URL, SIPFLEET_E2E_USER (admin), SIPFLEET_E2E_PASSWORD,
// SIPFLEET_E2E_NEW_PASSWORD (used if a new password must be chosen),
// SIPFLEET_E2E_MODE (lab or asterisk), SIPFLEET_E2E_PHONES (20),
// SIPFLEET_E2E_START (5001), SIPFLEET_E2E_SIP_HOST, SIPFLEET_E2E_SIP_PORT (5060),
// SIPFLEET_E2E_CONF, SIPFLEET_E2E_RELOAD.
package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type client struct {
	t    *testing.T
	base string
	hc   *http.Client
}

func (c *client) do(method, path string, body any, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("%s %s: %s %s", method, path, res.Status, strings.TrimSpace(string(b)))
	}
	if out != nil {
		if s, ok := out.(*string); ok {
			*s = string(b)
		} else if err := json.Unmarshal(b, out); err != nil {
			return res.StatusCode, err
		}
	}
	return res.StatusCode, nil
}

func (c *client) must(method, path string, body any, out any) {
	c.t.Helper()
	if _, err := c.do(method, path, body, out); err != nil {
		c.t.Fatal(err)
	}
}

type server struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type phone struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	ServerID int64  `json:"server_id"`
	Status   struct {
		Reg      string `json:"reg"`
		RegError string `json:"reg_error"`
		Call     struct {
			State string `json:"state"`
		} `json:"call"`
	} `json:"status"`
}

type state struct {
	Servers []server `json:"servers"`
	Phones  []phone  `json:"phones"`
}

// ---- audio ----

const frameLen = 160

func goertzel(f []int16, freq float64) float64 {
	k := 2 * math.Cos(2*math.Pi*freq/8000)
	var s1, s2, total float64
	for _, v := range f {
		x := float64(v)
		s0 := x + k*s1 - s2
		s2, s1 = s1, s0
		total += x * x
	}
	if total == 0 {
		return 0
	}
	p := s1*s1 + s2*s2 - k*s1*s2
	return p / (total * float64(len(f)) / 2)
}

// heard reports whether most loud frames carry freq.
func heard(frames [][]int16, freq float64) (bool, string) {
	loud, hits := 0, 0
	for _, f := range frames {
		peak := 0
		for _, v := range f {
			if a := int(math.Abs(float64(v))); a > peak {
				peak = a
			}
		}
		if peak < 500 {
			continue
		}
		loud++
		if goertzel(f, freq) > 0.5 {
			hits++
		}
	}
	return loud >= 10 && hits*2 > loud, fmt.Sprintf("%d frames, %d loud, %d at %.0f Hz", len(frames), loud, hits, freq)
}

// ---- WebSocket ----

type socket struct {
	t      *testing.T
	c      *websocket.Conn
	mu     sync.Mutex
	audio  [][]int16
	levels map[uint32][2]uint8
	maxRx  map[uint32]uint8
}

func (c *client) socket(ctx context.Context) *socket {
	u, _ := url.Parse(c.base)
	ws := "ws"
	if u.Scheme == "https" {
		ws = "wss"
	}
	hdr := http.Header{}
	for _, ck := range c.hc.Jar.Cookies(u) {
		hdr.Add("Cookie", ck.Name+"="+ck.Value)
	}
	hdr.Set("Origin", c.base)
	conn, _, err := websocket.Dial(ctx, ws+"://"+u.Host+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: hdr, HTTPClient: c.hc})
	if err != nil {
		c.t.Fatal("websocket:", err)
	}
	conn.SetReadLimit(1 << 20)
	s := &socket{t: c.t, c: conn, levels: map[uint32][2]uint8{}, maxRx: map[uint32]uint8{}}
	go func() {
		for {
			typ, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary || len(b) < 2 {
				continue
			}
			s.mu.Lock()
			switch b[0] {
			case 0x01:
				n := int(binary.LittleEndian.Uint16(b[1:]))
				for i := 0; i < n && 3+6*i+6 <= len(b); i++ {
					o := 3 + 6*i
					id := binary.LittleEndian.Uint32(b[o:])
					rx, tx := b[o+4], b[o+5]
					s.levels[id] = [2]uint8{rx, tx}
					if rx > s.maxRx[id] {
						s.maxRx[id] = rx
					}
				}
			case 0x02:
				f := make([]int16, frameLen)
				for i := range f {
					f[i] = int16(binary.LittleEndian.Uint16(b[2+2*i:]))
				}
				s.audio = append(s.audio, f)
			}
			s.mu.Unlock()
		}
	}()
	return s
}

func (s *socket) send(v any) {
	b, _ := json.Marshal(v)
	if err := s.c.Write(context.Background(), websocket.MessageText, b); err != nil {
		s.t.Fatal(err)
	}
}

// listen records what phone id hears for d.
func (s *socket) listen(id int64, d time.Duration) [][]int16 {
	s.mu.Lock()
	s.audio = nil
	s.mu.Unlock()
	s.send(map[string]any{"type": "listen", "phone": id, "on": true})
	time.Sleep(d)
	s.send(map[string]any{"type": "listen", "phone": id, "on": false})
	time.Sleep(100 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.audio
	s.audio = nil
	return out
}

// talk holds push-to-talk on targets and sends a tone for d.
func (s *socket) talk(targets []int64, freq float64, d time.Duration) {
	s.send(map[string]any{"type": "ptt", "targets": targets, "on": true})
	defer s.send(map[string]any{"type": "ptt", "on": false})
	n := 0
	end := time.Now().Add(d)
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	for time.Now().Before(end) {
		<-tk.C
		b := make([]byte, 1, 1+2*frameLen)
		b[0] = 0x03
		for i := 0; i < frameLen; i++ {
			v := int16(12000 * math.Sin(2*math.Pi*freq*float64(n)/8000))
			n++
			b = binary.LittleEndian.AppendUint16(b, uint16(v))
		}
		if err := s.c.Write(context.Background(), websocket.MessageBinary, b); err != nil {
			s.t.Fatal(err)
		}
	}
}

// ---- the test ----

func TestEndToEnd(t *testing.T) {
	mode := env("SIPFLEET_E2E_MODE", "lab")
	n, _ := strconv.Atoi(env("SIPFLEET_E2E_PHONES", "20"))
	start, _ := strconv.Atoi(env("SIPFLEET_E2E_START", "5001"))
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, base: strings.TrimRight(env("SIPFLEET_E2E_URL", "http://127.0.0.1:8080"), "/"), hc: &http.Client{Jar: jar, Timeout: 30 * time.Second}}

	waitHealth(t, c)
	login(t, c)

	var st state
	c.must("GET", "/api/v1/state", nil, &st)
	var srv server
	if mode == "asterisk" {
		host := env("SIPFLEET_E2E_SIP_HOST", "127.0.0.1")
		port, _ := strconv.Atoi(env("SIPFLEET_E2E_SIP_PORT", "5060"))
		for _, s := range st.Servers {
			if s.Name == "Asterisk" {
				srv = s
			}
		}
		if srv.ID == 0 {
			c.must("POST", "/api/v1/servers", map[string]any{"name": "Asterisk", "host": host, "port": port}, &srv)
		}
	} else {
		for _, s := range st.Servers {
			if s.Kind == "lab" {
				srv = s
			}
		}
		if srv.ID == 0 {
			t.Fatal("no Lab server: is SIPFLEET_LAB off?")
		}
	}

	// Make the phones unless they exist from an earlier run.
	want := map[string]bool{}
	for i := 0; i < n; i++ {
		want[strconv.Itoa(start+i)] = true
	}
	have := 0
	for _, p := range st.Phones {
		if want[p.Username] {
			have++
		}
	}
	if have == 0 {
		c.must("POST", "/api/v1/phones", map[string]any{"server_id": srv.ID, "username": strconv.Itoa(start), "count": n, "auto_answer": true}, nil)
	} else if have != n {
		t.Fatalf("found %d of the %d test phones; remove them or use another SIPFLEET_E2E_START", have, n)
	}

	if path := os.Getenv("SIPFLEET_E2E_CONF"); path != "" {
		var conf string
		c.must("GET", fmt.Sprintf("/api/v1/pjsip?reveal=1&server=%d", srv.ID), nil, &conf)
		// 0644 so Asterisk, which may run as its own user, can read the
		// copy. The passwords in it are throwaway test passwords.
		if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		if cmd := os.Getenv("SIPFLEET_E2E_RELOAD"); cmd != "" {
			out, err := exec.Command("sh", "-c", cmd).CombinedOutput()
			if err != nil {
				t.Fatalf("reload: %v\n%s", err, out)
			}
		}
	}

	phones := waitRegistered(t, c, want)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := c.socket(ctx)
	a, b, d := phones[0], phones[1], phones[2]
	dial := func(p phone, to string) {
		t.Helper()
		c.must("POST", fmt.Sprintf("/api/v1/phones/%d/dial", p.ID), map[string]string{"target": to}, nil)
	}
	hangup := func(ps ...phone) {
		for _, p := range ps {
			_, _ = c.do("POST", fmt.Sprintf("/api/v1/phones/%d/hangup", p.ID), nil, nil)
		}
		waitCalls(t, c, ps, "idle", 10*time.Second)
	}

	t.Run("every phone calls the tone line at once", func(t *testing.T) {
		for _, p := range phones {
			dial(p, "601")
		}
		waitCalls(t, c, phones, "active", 15*time.Second)
		if ok, why := heard(ws.listen(a.ID, 1500*time.Millisecond), 1000); !ok {
			t.Errorf("no 1 kHz tone on %s: %s", a.Username, why)
		}
		ws.mu.Lock()
		quiet := 0
		for _, p := range phones {
			if ws.maxRx[uint32(p.ID)] == 0 {
				quiet++
			}
		}
		ws.mu.Unlock()
		if quiet > 0 {
			t.Errorf("%d of %d phones showed no receive level", quiet, len(phones))
		}
		hangup(phones...)
	})

	t.Run("push-to-talk comes back from the echo line", func(t *testing.T) {
		dial(a, "600")
		waitCalls(t, c, []phone{a}, "active", 10*time.Second)
		go ws.talk([]int64{a.ID}, 700, 2500*time.Millisecond)
		time.Sleep(500 * time.Millisecond)
		if ok, why := heard(ws.listen(a.ID, 1500*time.Millisecond), 700); !ok {
			t.Errorf("our 700 Hz tone did not come back: %s", why)
		}
		time.Sleep(600 * time.Millisecond)
		hangup(a)
	})

	t.Run("one phone calls another", func(t *testing.T) {
		dial(a, b.Username)
		waitCalls(t, c, []phone{a, b}, "active", 10*time.Second)
		go ws.talk([]int64{b.ID}, 500, 2500*time.Millisecond)
		time.Sleep(500 * time.Millisecond)
		if ok, why := heard(ws.listen(a.ID, 1500*time.Millisecond), 500); !ok {
			t.Errorf("%s did not hear %s: %s", a.Username, b.Username, why)
		}
		time.Sleep(600 * time.Millisecond)
		hangup(a, b)
	})

	t.Run("DTMF reaches the server", func(t *testing.T) {
		dial(a, "603")
		waitCalls(t, c, []phone{a}, "active", 10*time.Second)
		time.Sleep(500 * time.Millisecond)
		c.must("POST", fmt.Sprintf("/api/v1/phones/%d/dtmf", a.ID), map[string]string{"digits": "42#"}, nil)
		if mode == "lab" {
			// The Lab line sends every digit back.
			deadline := time.Now().Add(5 * time.Second)
			for {
				var text string
				c.must("GET", fmt.Sprintf("/api/v1/phones/%d/log?format=text", a.ID), nil, &text)
				if strings.Contains(text, "DTMF received: 4") && strings.Contains(text, "DTMF received: #") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the Lab did not send the digits back")
				}
				time.Sleep(200 * time.Millisecond)
			}
		} else {
			// The test dialplan plays 1400 Hz when the first digit is 4.
			time.Sleep(800 * time.Millisecond)
			if ok, why := heard(ws.listen(a.ID, 1500*time.Millisecond), 1400); !ok {
				t.Errorf("Asterisk did not confirm the digits: %s", why)
			}
		}
		hangup(a)
	})

	t.Run("two phones meet in the conference room", func(t *testing.T) {
		dial(a, "800")
		dial(d, "800")
		waitCalls(t, c, []phone{a, d}, "active", 10*time.Second)
		time.Sleep(1500 * time.Millisecond) // join sounds, if any
		go ws.talk([]int64{d.ID}, 900, 3000*time.Millisecond)
		time.Sleep(700 * time.Millisecond)
		if ok, why := heard(ws.listen(a.ID, 1500*time.Millisecond), 900); !ok {
			t.Errorf("%s did not hear %s in the room: %s", a.Username, d.Username, why)
		}
		time.Sleep(900 * time.Millisecond)
		hangup(a, d)
	})

	t.Run("the phone's log holds its SIP messages", func(t *testing.T) {
		var text string
		c.must("GET", fmt.Sprintf("/api/v1/phones/%d/log?format=text", a.ID), nil, &text)
		for _, w := range []string{"REGISTER sip:", "SIP/2.0 401", "INVITE sip:", "SIP/2.0 200", "BYE sip:", "RTP"} {
			if !strings.Contains(text, w) {
				t.Errorf("log of %s has no %q", a.Username, w)
			}
		}
		if strings.Contains(text, `response="`) && !strings.Contains(text, `response="***"`) {
			t.Error("the log shows a digest response unmasked")
		}
	})
}

func waitHealth(t *testing.T, c *client) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := c.do("GET", "/api/v1/health", nil, nil); err == nil {
			return
		} else if time.Now().After(deadline) {
			t.Fatal("SipFleet did not answer:", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func login(t *testing.T, c *client) {
	user := env("SIPFLEET_E2E_USER", "admin")
	pass := os.Getenv("SIPFLEET_E2E_PASSWORD")
	newPass := env("SIPFLEET_E2E_NEW_PASSWORD", pass+"-e2e")
	var me struct {
		MustChange bool `json:"must_change"`
	}
	if _, err := c.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": pass}, &me); err != nil {
		// A run before this one may have changed it already.
		if _, err2 := c.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": newPass}, &me); err2 != nil {
			t.Fatal(err)
		}
		return
	}
	if me.MustChange {
		c.must("POST", "/api/v1/auth/password", map[string]string{"current": pass, "new": newPass}, nil)
	}
}

func waitRegistered(t *testing.T, c *client, want map[string]bool) []phone {
	deadline := time.Now().Add(60 * time.Second)
	for {
		var st state
		c.must("GET", "/api/v1/state", nil, &st)
		var ps []phone
		ok := true
		last := ""
		for _, p := range st.Phones {
			if want[p.Username] {
				ps = append(ps, p)
				if p.Status.Reg != "registered" {
					ok = false
					last = p.Username + ": " + p.Status.Reg + " " + p.Status.RegError
				}
			}
		}
		if ok && len(ps) == len(want) {
			return ps
		}
		if time.Now().After(deadline) {
			t.Fatalf("phones did not all register (%s)", last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func waitCalls(t *testing.T, c *client, ps []phone, want string, d time.Duration) {
	t.Helper()
	ids := map[int64]bool{}
	for _, p := range ps {
		ids[p.ID] = true
	}
	deadline := time.Now().Add(d)
	for {
		var st state
		c.must("GET", "/api/v1/state", nil, &st)
		bad := ""
		for _, p := range st.Phones {
			if ids[p.ID] && p.Status.Call.State != want {
				bad = p.Username + " is " + p.Status.Call.State
			}
		}
		if bad == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s: %s", want, bad)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
