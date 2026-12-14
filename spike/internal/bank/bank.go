// Package bank is the phase 0 phone bank: many SIP phones in one process,
// sharing one diago instance and one UDP SIP port.
//
// The fix this spike tests: diago puts the user agent's single name in every
// Contact. We give each phone its own identity by editing the requests diago
// exposes before they are sent:
//   - REGISTER: RegisterTransaction.Origin (exported) gets Contact user, From and To = the phone.
//   - outbound INVITE: DialogClientSession.UA.ContactHDR (exported) gets the phone's user,
//     and a From header for the phone is passed in InviteClientOptions.Headers.
//   - incoming INVITE: one diago handler reads the Request-URI user (the Contact user the
//     phone registered) and hands the call to that phone.
package bank

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/rajraku/sipfleet/spike/internal/tone"
	"github.com/rajraku/sipfleet/spike/internal/trace"
)

type Config struct {
	ListenHost string // must be a real IP, not 0.0.0.0 (see README)
	ListenPort int
	Server     string // registrar/proxy host:port
	Domain     string // AOR host; defaults to the server host
	Exts       []string
	Password   func(ext string) string
	Naive      bool    // use diago defaults (shows the problem)
	InFreq     float64 // tone expected on incoming calls, 0 = just measure level
	Logger     *slog.Logger
}

type Phone struct {
	Ext      string
	Password string

	mu         sync.Mutex
	Registered bool
	RegErr     error
	RegTook    time.Duration

	Incoming atomic.Int64
	LastIn   *CallResult
}

type CallResult struct {
	Phone      string
	Peer       string
	ReqURIUser string // incoming only: user in Request-URI
	ToUser     string // incoming only
	Answered   bool
	Err        error
	Meter      tone.Meter
	RTPPort    int
	RTPPackets uint64
	Took       time.Duration
}

type Bank struct {
	cfg     Config
	ua      *sipgo.UserAgent
	srv     *sipgo.Server
	dg      *diago.Diago
	phones  map[string]*Phone
	Trace   *trace.Log
	log     *slog.Logger
	srvHost string
	srvPort int

	Misrouted atomic.Int64 // incoming calls we could not match to a phone

	portsMu sync.Mutex
	ports   map[int]struct{}
}

func New(cfg Config) (*Bank, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	h, p, err := net.SplitHostPort(cfg.Server)
	if err != nil {
		return nil, err
	}
	port, _ := strconv.Atoi(p)
	if cfg.Domain == "" {
		cfg.Domain = h
	}
	b := &Bank{cfg: cfg, phones: map[string]*Phone{}, log: cfg.Logger, srvHost: h, srvPort: port, ports: map[int]struct{}{}}
	for _, e := range cfg.Exts {
		b.phones[e] = &Phone{Ext: e, Password: cfg.Password(e)}
	}
	b.Trace = trace.NewLog(func(u string) bool { _, ok := b.phones[u]; return ok })

	b.ua, err = sipgo.NewUA(sipgo.WithUserAgent("sipfleet"), sipgo.WithUserAgentHostname(cfg.ListenHost))
	if err != nil {
		return nil, err
	}
	b.srv, err = sipgo.NewServer(b.ua, sipgo.WithServerLogger(cfg.Logger))
	if err != nil {
		return nil, err
	}
	b.dg = diago.NewDiago(b.ua,
		diago.WithServer(b.srv),
		diago.WithLogger(cfg.Logger),
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: cfg.ListenHost, BindPort: cfg.ListenPort}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw, media.CodecTelephoneEvent8000}}),
	)
	return b, nil
}

func (b *Bank) Phones() []*Phone {
	out := make([]*Phone, 0, len(b.cfg.Exts))
	for _, e := range b.cfg.Exts {
		out = append(out, b.phones[e])
	}
	return out
}

func (b *Bank) Phone(ext string) *Phone { return b.phones[ext] }

// Start opens the one shared UDP socket (wrapped for tracing) and serves it.
func (b *Bank) Start(ctx context.Context) error {
	conn, err := net.ListenPacket("udp", net.JoinHostPort(b.cfg.ListenHost, strconv.Itoa(b.cfg.ListenPort)))
	if err != nil {
		return err
	}
	b.dg.HandleFunc(b.onInvite)
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	go b.srv.ServeUDP(&trace.Conn{PacketConn: conn, Log: b.Trace})
	// Wait until sipgo has the socket in its pool; otherwise the first REGISTER
	// would try to open its own socket on the same port and fail.
	addr := conn.LocalAddr().String()
	for i := 0; i < 200; i++ {
		if c, _ := b.srv.TransportLayer().GetConnection("udp", addr); c != nil {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("listener %s not ready", addr)
}

func (b *Bank) aor(ext string) sip.Uri {
	return sip.Uri{Scheme: "sip", User: ext, Host: b.cfg.Domain}
}

// Register registers one phone and keeps it registered until ctx ends.
// It returns once the first REGISTER got its final answer.
func (b *Bank) Register(ctx context.Context, p *Phone) error {
	recipient := sip.Uri{Scheme: "sip", Host: b.srvHost, Port: b.srvPort}
	if b.cfg.Naive {
		// What diago's register example does: AOR in the request URI, all else default.
		recipient.User = p.Ext
	}
	t, err := b.dg.RegisterTransaction(ctx, recipient, diago.RegisterOptions{
		Username: p.Ext, Password: p.Password, Expiry: 300 * time.Second,
	})
	if err != nil {
		return err
	}
	if !b.cfg.Naive {
		t.Origin.Contact().Address.User = p.Ext
		from := &sip.FromHeader{Address: b.aor(p.Ext), Params: sip.NewParams()}
		from.Params.Add("tag", sip.GenerateTagN(16))
		t.Origin.AppendHeader(from)
		t.Origin.AppendHeader(&sip.ToHeader{Address: b.aor(p.Ext), Params: sip.NewParams()})
	}
	start := time.Now()
	err = t.Register(ctx)
	p.mu.Lock()
	p.RegTook = time.Since(start)
	p.Registered = err == nil
	p.RegErr = err
	p.mu.Unlock()
	if err != nil {
		return err
	}
	go func() {
		_ = t.QualifyLoop(ctx) // re-REGISTER before expiry
		uctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = t.Unregister(uctx)
	}()
	return nil
}

func (b *Bank) usePort(port int) {
	b.portsMu.Lock()
	b.ports[port] = struct{}{}
	b.portsMu.Unlock()
}

// PortsUsed returns how many distinct RTP ports this bank opened, and the range.
func (b *Bank) PortsUsed() (n, min, max int) {
	b.portsMu.Lock()
	defer b.portsMu.Unlock()
	for p := range b.ports {
		if n == 0 || p < min {
			min = p
		}
		if p > max {
			max = p
		}
		n++
	}
	return
}

// onInvite is the single diago handler for every phone. It routes by the
// Request-URI user, falling back to the To user.
func (b *Bank) onInvite(d *diago.DialogServerSession) {
	ru := d.InviteRequest.Recipient.User
	to := d.ToUser()
	p := b.phones[ru]
	if p == nil {
		p = b.phones[to]
	}
	if p == nil {
		b.Misrouted.Add(1)
		b.log.Warn("incoming call matches no phone", "request_uri_user", ru, "to_user", to)
		_ = d.Respond(sip.StatusNotFound, "No such phone", nil)
		return
	}
	res := &CallResult{Phone: p.Ext, Peer: d.FromUser(), ReqURIUser: ru, ToUser: to, Meter: tone.Meter{Freq: b.cfg.InFreq}}
	p.mu.Lock()
	p.LastIn = res
	p.mu.Unlock()
	p.Incoming.Add(1)
	start := time.Now()
	defer func() { res.Took = time.Since(start) }()

	_ = d.Trying()
	med, err := d.Answer(diago.AnswerOptions{})
	if err != nil {
		res.Err = err
		return
	}
	res.Answered = true
	res.RTPPort = med.MediaSession().Laddr.Port
	b.usePort(res.RTPPort)

	// Auto-answer phone that echoes, and meters what it hears.
	r, err1 := med.AudioReader()
	w, err2 := med.AudioWriter()
	if err := errors.Join(err1, err2); err != nil {
		res.Err = err
		return
	}
	buf := make([]byte, media.RTPBufSize)
	for {
		n, err := r.Read(buf)
		if err != nil {
			break
		}
		res.Meter.Add(buf[:n])
		if _, err := w.Write(buf[:n]); err != nil {
			break
		}
	}
	if s := med.RTPSession(); s != nil {
		res.RTPPackets = s.ReadStats().PacketsCount
	}
	<-d.Context().Done()
}

// Dial places a call from phone p to target, sends a tone at freq for hold,
// meters what comes back for expect Hz, then hangs up.
func (b *Bank) Dial(ctx context.Context, p *Phone, target string, freq, expect float64, hold time.Duration) *CallResult {
	res := &CallResult{Phone: p.Ext, Peer: target, Meter: tone.Meter{Freq: expect}}
	start := time.Now()
	defer func() { res.Took = time.Since(start) }()

	recipient := sip.Uri{Scheme: "sip", User: target, Host: b.srvHost, Port: b.srvPort}
	d, err := b.dg.NewDialog(recipient, diago.NewDialogOptions{})
	if err != nil {
		res.Err = err
		return res
	}
	defer d.Close()
	opts := diago.InviteClientOptions{Username: p.Ext, Password: p.Password}
	if !b.cfg.Naive {
		d.UA.ContactHDR.Address.User = p.Ext
		from := &sip.FromHeader{Address: b.aor(p.Ext), Params: sip.NewParams()}
		from.Params.Add("tag", sip.GenerateTagN(16))
		opts.Headers = []sip.Header{from}
	}
	ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	med, err := d.Invite(ictx, opts)
	if err != nil {
		res.Err = fmt.Errorf("invite: %w", err)
		return res
	}
	if err := d.Ack(ictx); err != nil {
		res.Err = fmt.Errorf("ack: %w", err)
		return res
	}
	res.Answered = true
	res.RTPPort = med.MediaSession().Laddr.Port
	b.usePort(res.RTPPort)

	runTone(d.Context(), med, freq, hold, &res.Meter)
	if s := med.RTPSession(); s != nil {
		res.RTPPackets = s.ReadStats().PacketsCount
	}
	hctx, hcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer hcancel()
	_ = d.Hangup(hctx)
	return res
}

// runTone writes a tone every 20 ms and meters incoming audio until hold ends.
func runTone(ctx context.Context, med *diago.DialogMedia, freq float64, hold time.Duration, m *tone.Meter) {
	r, _ := med.AudioReader()
	w, _ := med.AudioWriter()
	ctx, cancel := context.WithTimeout(ctx, hold)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, media.RTPBufSize)
		for {
			n, err := r.Read(buf)
			if err != nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
			m.Add(buf[:n])
		}
	}()

	g := tone.Gen{Freq: freq, Amp: 0.4}
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if freq > 0 {
				if _, err := w.Write(g.Frame()); err != nil {
					return
				}
			}
		}
	}
}

// RunTone is exported for the Lab, which uses the same tone/meter loop.
var RunTone = runTone
