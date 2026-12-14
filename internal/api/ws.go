package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/rajraku/sipfleet/internal/audio"
	"github.com/rajraku/sipfleet/internal/bank"
)

// WebSocket messages.
//
// Server to browser, text (JSON):
//
//	{"type":"status","status":{...},"log_entries":12}  a phone changed
//	{"type":"reload"}                                   phones or servers changed: fetch /state again
//
// Server to browser, binary:
//
//	0x01 u16 n, then n × (u32 id, u8 rx, u8 tx)   audio levels, 15 times a second
//	0x02 u8 output, then 160 × int16              20 ms of mixed Listen audio at 8 kHz
//
// Browser to server, text (JSON):
//
//	{"type":"listen","phone":3,"on":true,"volume":1,"mute":false,"solo":false}
//	{"type":"ptt","targets":[3,4],"on":true}
//
// Browser to server, binary:
//
//	0x03, then 160 × int16   20 ms of mic audio at 8 kHz for push-to-talk
//
// Every number is little-endian.
const (
	msgLevels = 0x01
	msgAudio  = 0x02
	msgMic    = 0x03
)

type hub struct {
	s     *Server
	mu    sync.Mutex
	conns map[*conn]struct{}
	dirty map[int64]struct{}
}

func newHub(s *Server) *hub {
	return &hub{s: s, conns: map[*conn]struct{}{}, dirty: map[int64]struct{}{}}
}

func (h *hub) changed(id int64) {
	h.mu.Lock()
	h.dirty[id] = struct{}{}
	h.mu.Unlock()
}

func (h *hub) reload() {
	b, _ := json.Marshal(map[string]string{"type": "reload"})
	h.broadcast(b, false)
}

func (h *hub) broadcast(b []byte, bin bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.conns {
		c.send(b, bin, !bin)
	}
}

func (h *hub) run(ctx context.Context) {
	status := time.NewTicker(100 * time.Millisecond)
	levels := time.NewTicker(time.Second / 15)
	defer status.Stop()
	defer levels.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-status.C:
			h.flushStatus()
		case <-levels.C:
			h.sendLevels()
		}
	}
}

func (h *hub) flushStatus() {
	h.mu.Lock()
	if len(h.dirty) == 0 || len(h.conns) == 0 {
		clear(h.dirty)
		h.mu.Unlock()
		return
	}
	ids := make([]int64, 0, len(h.dirty))
	for id := range h.dirty {
		ids = append(ids, id)
	}
	clear(h.dirty)
	h.mu.Unlock()
	for _, id := range ids {
		p := h.s.o.Bank.Phone(id)
		if p == nil {
			continue
		}
		b, _ := json.Marshal(map[string]any{"type": "status", "status": p.Status(), "log_entries": h.s.o.Bank.Log.Count(id)})
		h.broadcast(b, false)
	}
}

func (h *hub) sendLevels() {
	h.mu.Lock()
	n := len(h.conns)
	h.mu.Unlock()
	if n == 0 {
		return
	}
	ps := h.s.o.Bank.Phones()
	b := make([]byte, 3, 3+6*len(ps))
	b[0] = msgLevels
	binary.LittleEndian.PutUint16(b[1:], uint16(len(ps)))
	for _, p := range ps {
		rx, tx := p.Levels()
		b = binary.LittleEndian.AppendUint32(b, uint32(p.ID()))
		b = append(b, rx, tx)
	}
	h.broadcast(b, true)
}

// ---- one browser connection ----

type frame struct {
	b   []byte
	bin bool
}

type listening struct {
	tap    *bank.Tap
	volume float64
	mute   bool
	solo   bool
	primed bool
}

type conn struct {
	s   *Server
	ws  *websocket.Conn
	out chan frame

	mu      sync.Mutex
	listen  map[int64]*listening
	targets []int64
	ptt     bool
}

// send queues a frame. Levels and audio are dropped when the browser is
// slow; status messages wait (must) so the grid never shows stale state.
func (c *conn) send(b []byte, bin, must bool) {
	if must {
		select {
		case c.out <- frame{b, bin}:
		case <-time.After(time.Second):
		}
		return
	}
	select {
	case c.out <- frame{b, bin}:
	default:
	}
}

func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	opts := &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled}
	if s.o.DevOrigins != nil {
		opts.OriginPatterns = s.o.DevOrigins
	}
	ws, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 10)
	c := &conn{s: s, ws: ws, out: make(chan frame, 256), listen: map[int64]*listening{}}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	s.hub.mu.Lock()
	s.hub.conns[c] = struct{}{}
	s.hub.mu.Unlock()
	defer func() {
		s.hub.mu.Lock()
		delete(s.hub.conns, c)
		s.hub.mu.Unlock()
		c.closeAll()
	}()

	go c.writer(ctx, cancel)
	go c.mixer(ctx)
	c.reader(ctx)
	ws.Close(websocket.StatusNormalClosure, "")
}

func (c *conn) writer(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-c.out:
			typ := websocket.MessageText
			if f.bin {
				typ = websocket.MessageBinary
			}
			wctx, wc := context.WithTimeout(ctx, 5*time.Second)
			err := c.ws.Write(wctx, typ, f.b)
			wc()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, pc := context.WithTimeout(ctx, 10*time.Second)
			err := c.ws.Ping(pctx)
			pc()
			if err != nil {
				return
			}
		}
	}
}

type clientMsg struct {
	Type    string   `json:"type"`
	Phone   int64    `json:"phone"`
	On      bool     `json:"on"`
	Volume  *float64 `json:"volume"`
	Mute    bool     `json:"mute"`
	Solo    bool     `json:"solo"`
	Targets []int64  `json:"targets"`
}

func (c *conn) reader(ctx context.Context) {
	var mic audio.Frame
	for {
		typ, b, err := c.ws.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			if len(b) != 1+2*audio.FrameLen || b[0] != msgMic {
				continue
			}
			for i := range mic {
				mic[i] = int16(binary.LittleEndian.Uint16(b[1+2*i:]))
			}
			c.mu.Lock()
			on, targets := c.ptt, c.targets
			c.mu.Unlock()
			if on {
				for _, id := range targets {
					if p := c.s.o.Bank.Phone(id); p != nil {
						p.Feed(c, &mic)
					}
				}
			}
			continue
		}
		var m clientMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		switch m.Type {
		case "listen":
			c.setListen(m)
		case "ptt":
			c.setPTT(m)
		}
	}
}

func (c *conn) setListen(m clientMsg) {
	p := c.s.o.Bank.Phone(m.Phone)
	c.mu.Lock()
	l := c.listen[m.Phone]
	if !m.On || p == nil {
		delete(c.listen, m.Phone)
		c.mu.Unlock()
		if l != nil && p != nil {
			p.RemoveTap(l.tap)
		}
		return
	}
	isNew := l == nil
	if isNew {
		l = &listening{tap: &bank.Tap{Q: audio.NewQueue(10)}, volume: 1}
		c.listen[m.Phone] = l
	}
	if m.Volume != nil {
		l.volume = min(max(*m.Volume, 0), 2)
	}
	l.mute, l.solo = m.Mute, m.Solo
	c.mu.Unlock()
	if isNew {
		p.AddTap(l.tap)
	}
}

func (c *conn) setPTT(m clientMsg) {
	if len(m.Targets) > MaxPhones {
		m.Targets = m.Targets[:MaxPhones]
	}
	c.mu.Lock()
	old := c.targets
	if m.On {
		c.targets, c.ptt = m.Targets, true
	} else {
		c.targets, c.ptt = nil, false
	}
	c.mu.Unlock()
	keep := map[int64]bool{}
	if m.On {
		for _, id := range m.Targets {
			keep[id] = true
		}
	}
	for _, id := range old {
		if !keep[id] {
			if p := c.s.o.Bank.Phone(id); p != nil {
				p.StopFeed(c)
			}
		}
	}
}

func (c *conn) closeAll() {
	c.mu.Lock()
	ls, targets := c.listen, c.targets
	c.listen, c.targets, c.ptt = map[int64]*listening{}, nil, false
	c.mu.Unlock()
	for id, l := range ls {
		if p := c.s.o.Bank.Phone(id); p != nil {
			p.RemoveTap(l.tap)
		}
	}
	for _, id := range targets {
		if p := c.s.o.Bank.Phone(id); p != nil {
			p.StopFeed(c)
		}
	}
}

// mixer sends 20 ms of mixed Listen audio while anything is listened to.
func (c *conn) mixer(ctx context.Context) {
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	var frames []audio.Frame
	var gains []float64
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		c.mu.Lock()
		if len(c.listen) == 0 {
			c.mu.Unlock()
			continue
		}
		solo := false
		for _, l := range c.listen {
			solo = solo || l.solo
		}
		frames, gains = frames[:0], gains[:0]
		for _, l := range c.listen {
			if !l.primed {
				if l.tap.Q.Len() < 2 {
					continue
				}
				l.primed = true
			}
			var f audio.Frame
			if !l.tap.Q.Pop(&f) {
				l.primed = false
				continue
			}
			if l.mute || (solo && !l.solo) {
				continue
			}
			frames = append(frames, f)
			gains = append(gains, l.volume)
		}
		c.mu.Unlock()
		srcs := make([]*audio.Frame, len(frames))
		for i := range frames {
			srcs[i] = &frames[i]
		}
		var mix audio.Frame
		audio.Mix(&mix, srcs, gains)
		b := make([]byte, 2, 2+2*audio.FrameLen)
		b[0], b[1] = msgAudio, 0
		for _, v := range mix {
			b = binary.LittleEndian.AppendUint16(b, uint16(v))
		}
		c.send(b, true, false)
	}
}
