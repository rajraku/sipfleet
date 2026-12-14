package bank

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo/sip"
	"github.com/rajraku/sipfleet/internal/audio"
	"github.com/rajraku/sipfleet/internal/siplog"
)

// Phone is one SIP account in the bank.
type Phone struct {
	b  *Bank
	id int64

	mu        sync.Mutex
	cfg       PhoneConfig
	reg       string
	regErr    string
	regAt     time.Time
	regCancel context.CancelFunc
	regDone   chan struct{}
	call      *call

	rx, tx atomic.Uint32 // last frame peak, 0..255, each way

	tapMu sync.RWMutex
	taps  map[*Tap]struct{}

	feedMu sync.Mutex
	feeds  map[any]*feed
}

type call struct {
	dir    string
	peer   string
	callID string
	state  string
	since  time.Time
	codec  string
	ctx    context.Context
	cancel context.CancelFunc
	answer chan struct{}
	dtmf   chan rune
	stats  rtpCounter
}

// ID returns the phone's id.
func (p *Phone) ID() int64 { return p.id }

// Config returns the phone's settings.
func (p *Phone) Config() PhoneConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

// Levels returns the last frame peak received and sent, 0..255.
func (p *Phone) Levels() (rx, tx uint8) { return uint8(p.rx.Load()), uint8(p.tx.Load()) }

// Status returns the phone's live state.
func (p *Phone) Status() Status {
	p.mu.Lock()
	s := Status{ID: p.id, Reg: p.reg, RegError: p.regErr, RegisteredAt: p.regAt, Call: CallStatus{State: CallIdle}}
	if c := p.call; c != nil {
		s.Call = CallStatus{State: c.state, Direction: c.dir, Peer: c.peer, CallID: c.callID, Since: c.since, Codec: c.codec, RTP: c.stats.snapshot()}
	}
	p.mu.Unlock()
	p.feedMu.Lock()
	s.PTT = len(p.feeds) > 0
	p.feedMu.Unlock()
	p.tapMu.RLock()
	s.Listeners = len(p.taps)
	p.tapMu.RUnlock()
	return s
}

func (p *Phone) event(callID, format string, args ...any) {
	p.b.Log.Event(p.id, callID, format, args...)
}

func (p *Phone) aor(t Target) sip.Uri {
	host := t.Domain
	if host == "" {
		host = t.Host
	}
	return sip.Uri{Scheme: "sip", User: p.cfg.Username, Host: host}
}

func (p *Phone) from() *sip.FromHeader {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := &sip.FromHeader{DisplayName: p.cfg.DisplayName, Address: p.aor(p.cfg.Target), Params: sip.NewParams()}
	f.Params.Add("tag", sip.GenerateTagN(16))
	return f
}

// ---- registration ----

// StartRegister registers the phone and keeps it registered, retrying with
// a growing pause after a failure, until StopRegister.
func (p *Phone) StartRegister() {
	p.mu.Lock()
	if p.regCancel != nil {
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(p.b.ctx)
	p.regCancel = cancel
	done := make(chan struct{})
	p.regDone = done
	p.reg, p.regErr = RegRegistering, ""
	p.mu.Unlock()
	p.b.changed(p.id)
	p.b.wg.Add(1)
	go func() {
		defer p.b.wg.Done()
		defer close(done)
		p.regLoop(ctx)
	}()
}

// StopRegister unregisters the phone and stops keeping it registered.
func (p *Phone) StopRegister() { p.stopRegister() }

func (p *Phone) stopRegister() {
	p.mu.Lock()
	cancel, done := p.regCancel, p.regDone
	p.regCancel, p.regDone = nil, nil
	p.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func (p *Phone) setReg(state, errText string) {
	p.mu.Lock()
	p.reg, p.regErr = state, errText
	if state == RegRegistered {
		p.regAt = time.Now()
	}
	p.mu.Unlock()
	p.b.changed(p.id)
}

func (p *Phone) regLoop(ctx context.Context) {
	pause := 2 * time.Second
	for ctx.Err() == nil {
		cfg := p.Config()
		p.setReg(RegRegistering, "")
		t, err := p.register(ctx, cfg)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			p.setReg(RegFailed, explain(err))
			p.event("", "Registration failed: %s (next try in %s)", explain(err), pause)
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
			pause = min(pause*2, time.Minute)
			continue
		}
		pause = 2 * time.Second
		p.setReg(RegRegistered, "")
		p.event("", "Registered at %s:%d, expires in %d s", cfg.Target.Host, cfg.Target.Port, cfg.Expiry)
		err = t.QualifyLoop(ctx) // re-REGISTER before expiry
		if ctx.Err() != nil {
			uctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if t.Unregister(uctx) == nil {
				p.event("", "Unregistered")
			}
			cancel()
			break
		}
		p.setReg(RegFailed, "re-register failed: "+explain(err))
		p.event("", "Re-register failed: %s", explain(err))
	}
	p.setReg(RegOff, "")
}

func (p *Phone) register(ctx context.Context, cfg PhoneConfig) (*diago.RegisterTransaction, error) {
	recipient := sip.Uri{Scheme: "sip", Host: cfg.Target.Host, Port: cfg.Target.Port}
	t, err := p.b.dg.RegisterTransaction(ctx, recipient, diago.RegisterOptions{
		Username: cfg.Username, Password: cfg.Password, Expiry: time.Duration(cfg.Expiry) * time.Second,
	})
	if err != nil {
		return nil, err
	}
	t.Origin.Contact().Address.User = cfg.Username
	p.mu.Lock()
	aor := p.aor(cfg.Target)
	p.mu.Unlock()
	from := &sip.FromHeader{DisplayName: cfg.DisplayName, Address: aor, Params: sip.NewParams()}
	from.Params.Add("tag", sip.GenerateTagN(16))
	// diago adds From and To when the request is sent, unless they are
	// already there, so append ours (as the phase 0 trial did).
	t.Origin.RemoveHeader("From")
	t.Origin.RemoveHeader("To")
	t.Origin.AppendHeader(from)
	t.Origin.AppendHeader(&sip.ToHeader{Address: aor, Params: sip.NewParams()})
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := t.Register(rctx); err != nil {
		return nil, err
	}
	return t, nil
}

// explain turns library errors into a short line for the card.
func explain(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(s, "timeout") || strings.Contains(s, "Timer_F"):
		return "no answer from the server"
	case strings.Contains(s, "401") || strings.Contains(s, "403") || strings.Contains(s, "407"):
		return "rejected: check the username and password (" + s + ")"
	}
	return s
}

// ---- calls ----

// ErrBusy means the phone already has a call. v0.1 phones hold one call.
var ErrBusy = errors.New("this phone is already in a call")

// ErrNoCall means there is no call to act on.
var ErrNoCall = errors.New("this phone has no call")

func (p *Phone) newCall(dir, peer string) (*call, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.call != nil {
		return nil, ErrBusy
	}
	ctx, cancel := context.WithCancel(p.b.ctx)
	c := &call{dir: dir, peer: peer, since: time.Now(), ctx: ctx, cancel: cancel,
		answer: make(chan struct{}, 1), dtmf: make(chan rune, 64)}
	c.state = CallDialing
	if dir == "in" {
		c.state = CallIncoming
	}
	p.call = c
	return c, nil
}

func (p *Phone) setCall(c *call, f func()) {
	p.mu.Lock()
	if p.call == c {
		f()
	}
	p.mu.Unlock()
	p.b.changed(p.id)
}

func (p *Phone) endCall(c *call, why string) {
	p.mu.Lock()
	if p.call == c {
		p.call = nil
	}
	p.mu.Unlock()
	c.cancel()
	p.rx.Store(0)
	p.tx.Store(0)
	if why != "" {
		p.event(c.callID, "%s", why)
	}
	p.b.changed(p.id)
}

// Dial calls a number or extension through the phone's server.
func (p *Phone) Dial(target string) error {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, " @<>;\"") {
		return fmt.Errorf("dial a number or extension, such as 600 or 2002")
	}
	c, err := p.newCall("out", target)
	if err != nil {
		return err
	}
	p.b.changed(p.id)
	p.b.wg.Add(1)
	go func() {
		defer p.b.wg.Done()
		p.runOutbound(c, target)
	}()
	return nil
}

func (p *Phone) runOutbound(c *call, target string) {
	cfg := p.Config()
	recipient := sip.Uri{Scheme: "sip", User: target, Host: cfg.Target.Host, Port: cfg.Target.Port}
	d, err := p.b.dg.NewDialog(recipient, diago.NewDialogOptions{})
	if err != nil {
		p.endCall(c, "Call failed: "+err.Error())
		return
	}
	defer d.Close()
	d.UA.ContactHDR.Address.User = cfg.Username
	// Choose the Call-ID here (sipgo keeps one that is set) so the log can
	// tie this call to the phone from the first INVITE on.
	c.callID = sip.GenerateTagN(24)
	cid := sip.CallIDHeader(c.callID)
	p.event(c.callID, "Dialling %s", target)
	opts := diago.InviteClientOptions{
		Username: cfg.Username, Password: cfg.Password,
		Headers: []sip.Header{p.from(), &cid},
		OnResponse: func(res *sip.Response) error {
			if res.StatusCode == sip.StatusRinging || res.StatusCode == sip.StatusSessionInProgress {
				p.setCall(c, func() { c.state = CallRinging })
			}
			return nil
		},
	}
	ictx, cancel := context.WithTimeout(c.ctx, 90*time.Second)
	defer cancel()
	med, err := d.Invite(ictx, opts)
	if err != nil {
		why := "Call to " + target + " failed: " + explain(err)
		if c.ctx.Err() != nil {
			why = "Cancelled before answer"
		}
		p.endCall(c, why)
		return
	}
	if err := d.Ack(ictx); err != nil {
		p.endCall(c, "ACK failed: "+err.Error())
		return
	}
	p.event(c.callID, "Answered by %s", target)
	p.talk(c, med, d.Context())
	if d.Context().Err() == nil {
		hctx, hc := context.WithTimeout(context.Background(), 5*time.Second)
		_ = d.Hangup(hctx)
		hc()
		p.endCall(c, "Hung up by this phone")
	} else {
		p.endCall(c, "Hung up by the far end")
	}
}

func (p *Phone) incoming(d *diago.DialogServerSession) {
	peer := d.FromUser()
	c, err := p.newCall("in", peer)
	if err != nil {
		_ = d.Respond(sip.StatusBusyHere, "Busy Here", nil)
		p.event(d.InviteRequest.CallID().Value(), "Rejected a call from %s: already in a call (486)", peer)
		return
	}
	c.callID = d.InviteRequest.CallID().Value()
	p.b.changed(p.id)
	p.event(c.callID, "Incoming call from %s", peer)
	_ = d.Trying()
	if !p.Config().AutoAnswer {
		_ = d.Ringing()
		select {
		case <-c.answer:
		case <-d.Context().Done():
			p.endCall(c, "Caller hung up before answer")
			return
		case <-c.ctx.Done():
			_ = d.Respond(603, "Decline", nil)
			p.endCall(c, "Declined (603)")
			return
		case <-time.After(2 * time.Minute):
			_ = d.Respond(sip.StatusTemporarilyUnavailable, "No answer", nil)
			p.endCall(c, "Not answered in 2 minutes (480)")
			return
		}
	}
	med, err := d.Answer(diago.AnswerOptions{})
	if err != nil {
		p.endCall(c, "Answer failed: "+err.Error())
		return
	}
	p.event(c.callID, "Answered")
	p.talk(c, med, d.Context())
	if d.Context().Err() == nil {
		hctx, hc := context.WithTimeout(context.Background(), 5*time.Second)
		_ = d.Hangup(hctx)
		hc()
		p.endCall(c, "Hung up by this phone")
	} else {
		p.endCall(c, "Hung up by the far end")
	}
}

// Answer picks up a ringing incoming call.
func (p *Phone) Answer() error {
	p.mu.Lock()
	c := p.call
	p.mu.Unlock()
	if c == nil || c.state != CallIncoming {
		return errors.New("no call is ringing on this phone")
	}
	select {
	case c.answer <- struct{}{}:
	default:
	}
	return nil
}

// Hangup ends the call: BYE when answered, CANCEL while dialling, 603 when
// it is still ringing here.
func (p *Phone) Hangup() {
	p.mu.Lock()
	c := p.call
	p.mu.Unlock()
	if c != nil {
		c.cancel()
	}
}

// SendDTMF queues digits to send as RFC 4733 events.
func (p *Phone) SendDTMF(digits string) error {
	p.mu.Lock()
	c := p.call
	p.mu.Unlock()
	if c == nil || c.state != CallActive {
		return errors.New("DTMF needs an answered call")
	}
	for _, r := range digits {
		if !strings.ContainsRune("0123456789*#ABCD", r) {
			return fmt.Errorf("%q is not a DTMF digit", r)
		}
	}
	for _, r := range digits {
		select {
		case c.dtmf <- r:
		default:
			return errors.New("too many digits waiting")
		}
	}
	return nil
}

// talk runs the audio of an answered call until either side hangs up.
func (p *Phone) talk(c *call, med *diago.DialogMedia, dctx context.Context) {
	codec := media.CodecAudioFromSession(med.MediaSession())
	pt := codec.PayloadType
	ms := med.MediaSession()
	p.setCall(c, func() {
		c.state = CallActive
		c.since = time.Now()
		c.codec = codec.Name
		c.stats.local = ms.Laddr.String()
		c.stats.remote = ms.Raddr.String()
		c.stats.codec = codec.Name
	})

	var reader io.Reader
	if dr, err := med.AudioReaderDTMF(); err == nil {
		dr.OnDTMF(func(r rune) error {
			p.event(c.callID, "DTMF received: %c", r)
			return nil
		})
		reader = dr
	} else if reader, err = med.AudioReader(); err != nil {
		return
	}
	var writer io.Writer
	var dtmfW *diago.DTMFWriter
	if w, err := med.AudioWriterDTMF(); err == nil {
		dtmfW, writer = w, w
	} else if writer, err = med.AudioWriter(); err != nil {
		return
	}

	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	go func() {
		select {
		case <-dctx.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, media.RTPBufSize)
		var f audio.Frame
		for {
			n, err := reader.Read(buf)
			if err != nil {
				return
			}
			h := med.RTPPacketReader.PacketHeader
			if h.PayloadType != pt {
				continue // DTMF events, comfort noise
			}
			c.stats.received(h.SequenceNumber, h.Timestamp, time.Now())
			audio.Decode(pt, buf[:n], &f)
			p.rx.Store(uint32(audio.Peak(&f)))
			p.tapMu.RLock()
			for t := range p.taps {
				t.Q.Push(&f)
			}
			p.tapMu.RUnlock()
			if ctx.Err() != nil {
				return
			}
		}
	}()

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	statsTick := time.NewTicker(time.Second)
	defer statsTick.Stop()
	var f audio.Frame
	out := make([]byte, 0, audio.FrameLen)
	sendErr := false
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case r := <-c.dtmf:
			if dtmfW == nil {
				p.event(c.callID, "Cannot send DTMF %c: the call did not agree on RFC 4733 events", r)
				continue
			}
			if err := dtmfW.WriteDTMF(r); err != nil {
				p.event(c.callID, "Sending DTMF %c failed: %v", r, err)
			} else {
				p.event(c.callID, "DTMF sent: %c", r)
				c.stats.sent.Add(10) // an RFC 4733 digit is about ten packets
			}
		case <-statsTick.C:
			p.b.changed(p.id)
		case <-tick.C:
			p.nextFrame(&f)
			p.tx.Store(uint32(audio.Peak(&f)))
			out = audio.Encode(pt, &f, out[:0])
			if _, err := writer.Write(out); err != nil {
				if !sendErr {
					p.event(c.callID, "Sending audio failed: %v", err)
					sendErr = true
				}
				continue
			}
			c.stats.sent.Add(1)
		}
	}
	cancel()
	// Unblock the reader: diago closes the RTP session when the dialog ends,
	// and we set a short deadline in case it has not.
	_ = ms.StopRTP(1, time.Millisecond)
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
	}
	p.b.Log.RTP(p.id, c.callID, c.stats.snapshot())
}

// ---- listen taps ----

// Tap receives a copy of every audio frame the phone hears.
type Tap struct {
	Q *audio.Queue
}

// AddTap starts copying received audio into t.
func (p *Phone) AddTap(t *Tap) {
	p.tapMu.Lock()
	p.taps[t] = struct{}{}
	p.tapMu.Unlock()
	p.b.changed(p.id)
}

// RemoveTap stops copying into t.
func (p *Phone) RemoveTap(t *Tap) {
	p.tapMu.Lock()
	_, had := p.taps[t]
	delete(p.taps, t)
	p.tapMu.Unlock()
	if had {
		p.b.changed(p.id)
	}
}

// ---- push-to-talk feeds ----

// feed is one source of push-to-talk audio, such as one browser tab.
type feed struct {
	q      *audio.Queue
	primed bool
}

// feedStart is how many frames a feed buffers before it plays, to ride out
// the uneven pace at which a browser sends frames.
const feedStart = 3

// Feed adds a frame of push-to-talk audio from src.
func (p *Phone) Feed(src any, f *audio.Frame) {
	p.feedMu.Lock()
	fd := p.feeds[src]
	isNew := fd == nil
	if isNew {
		fd = &feed{q: audio.NewQueue(25)}
		p.feeds[src] = fd
	}
	p.feedMu.Unlock()
	fd.q.Push(f)
	if isNew {
		p.mu.Lock()
		id := ""
		if p.call != nil {
			id = p.call.callID
		}
		p.mu.Unlock()
		p.event(id, "Push-to-talk on")
		p.b.changed(p.id)
	}
}

// StopFeed ends push-to-talk from src.
func (p *Phone) StopFeed(src any) {
	p.feedMu.Lock()
	_, had := p.feeds[src]
	delete(p.feeds, src)
	p.feedMu.Unlock()
	if had {
		p.mu.Lock()
		id := ""
		if p.call != nil {
			id = p.call.callID
		}
		p.mu.Unlock()
		p.event(id, "Push-to-talk off")
		p.b.changed(p.id)
	}
}

// nextFrame mixes one frame from every push-to-talk feed, or silence.
func (p *Phone) nextFrame(out *audio.Frame) {
	p.feedMu.Lock()
	defer p.feedMu.Unlock()
	if len(p.feeds) == 0 {
		*out = audio.Frame{}
		return
	}
	frames := make([]audio.Frame, 0, len(p.feeds))
	for _, fd := range p.feeds {
		if !fd.primed {
			if fd.q.Len() < feedStart {
				continue
			}
			fd.primed = true
		}
		var f audio.Frame
		if fd.q.Pop(&f) {
			frames = append(frames, f)
		} else {
			fd.primed = false // ran dry: buffer again
		}
	}
	srcs := make([]*audio.Frame, len(frames))
	for i := range frames {
		srcs[i] = &frames[i]
	}
	audio.Mix(out, srcs, nil)
}

// ---- RTP statistics ----

type rtpCounter struct {
	mu      sync.Mutex
	sent    atomic.Uint64
	recv    uint64
	baseSeq uint32
	maxSeq  uint32 // extended
	started bool
	transit float64
	jitter  float64 // in samples
	codec   string
	local   string
	remote  string
}

func (r *rtpCounter) received(seq uint16, ts uint32, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	arrival := float64(at.UnixNano()) / 1e9 * 8000
	transit := arrival - float64(ts)
	if !r.started {
		r.started = true
		r.baseSeq, r.maxSeq = uint32(seq), uint32(seq)
		r.transit = transit
		r.recv = 1
		return
	}
	r.recv++
	// Extend the 16-bit sequence number across wrap-around.
	cycles := r.maxSeq &^ 0xffff
	ext := cycles | uint32(seq)
	if ext+0x8000 < r.maxSeq {
		ext += 0x10000
	}
	if ext > r.maxSeq && ext-r.maxSeq < 0x8000 {
		r.maxSeq = ext
	}
	d := transit - r.transit
	if d < 0 {
		d = -d
	}
	r.transit = transit
	r.jitter += (d - r.jitter) / 16 // RFC 3550 section 6.4.1
}

func (r *rtpCounter) snapshot() siplog.RTPStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := siplog.RTPStats{Sent: r.sent.Load(), Received: r.recv, JitterMs: float64(int(r.jitter/8*10)) / 10,
		Codec: r.codec, Local: r.local, Remote: r.remote}
	if r.started {
		expected := uint64(r.maxSeq-r.baseSeq) + 1
		if expected > r.recv {
			s.Lost = expected - r.recv
		}
	}
	return s
}
