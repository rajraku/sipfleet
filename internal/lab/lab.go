// Package lab is SipFleet's built-in test server, so phones work with no
// Asterisk: a registrar with digest auth, a proxy between Lab phones, and
// test lines.
//
//	600  echo: plays back what it hears
//	601  tone: a steady 1 kHz tone
//	602  playback: a short tune, then hangs up
//	603  DTMF echo: sends back every digit it receives
//	800  room: a mixing conference
//	486  busy, and any unknown number gets 404
//
// It is not Asterisk: no transcoding, no NAT handling, and its conference
// mixer is ours.
package lab

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/rajraku/sipfleet/internal/audio"
)

// Realm is the digest realm the Lab challenges with.
const Realm = "sipfleet-lab"

// Passwords looks up a Lab phone's password by username.
type Passwords func(user string) (string, bool)

// Lab is the built-in SIP server.
type Lab struct {
	Host string
	Port int

	pass Passwords
	ua   *sipgo.UserAgent
	srv  *sipgo.Server
	dg   *diago.Diago
	log  *slog.Logger

	mu       sync.Mutex
	contacts map[string]sip.Uri // username -> registered Contact
	nonces   sync.Map
	room     *room
}

// New makes a Lab on host:port. Call Start to serve.
func New(host string, port int, pass Passwords, log *slog.Logger) (*Lab, error) {
	if log == nil {
		log = slog.Default()
	}
	l := &Lab{Host: host, Port: port, pass: pass, log: log, contacts: map[string]sip.Uri{}, room: newRoom()}
	var err error
	l.ua, err = sipgo.NewUA(sipgo.WithUserAgent("SipFleet-Lab"), sipgo.WithUserAgentHostname(host))
	if err != nil {
		return nil, err
	}
	l.srv, err = sipgo.NewServer(l.ua, sipgo.WithServerLogger(log))
	if err != nil {
		return nil, err
	}
	l.dg = diago.NewDiago(l.ua,
		diago.WithServer(l.srv),
		diago.WithLogger(log),
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: host, BindPort: port}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw, media.CodecAudioAlaw, media.CodecTelephoneEvent8000}}),
	)
	l.srv.OnRegister(l.onRegister)
	return l, nil
}

// Addr is host:port.
func (l *Lab) Addr() string { return net.JoinHostPort(l.Host, strconv.Itoa(l.Port)) }

// Start serves in the background until ctx ends.
func (l *Lab) Start(ctx context.Context) error {
	go l.room.run(ctx)
	return l.dg.ServeBackground(ctx, l.onInvite)
}

// Registered reports whether a username has a live registration.
func (l *Lab) Registered(user string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.contacts[user]
	return ok
}

// RoomSize is how many calls are in room 800.
func (l *Lab) RoomSize() int { return l.room.size() }

func (l *Lab) challenge(req *sip.Request, tx sip.ServerTransaction) {
	chal := digest.Challenge{Realm: Realm, Nonce: sip.GenerateTagN(24), Algorithm: "MD5"}
	l.nonces.Store(chal.Nonce, chal)
	res := sip.NewResponseFromRequest(req, sip.StatusUnauthorized, "Unauthorized", nil)
	res.AppendHeader(sip.NewHeader("WWW-Authenticate", chal.String()))
	_ = tx.Respond(res)
}

func (l *Lab) onRegister(req *sip.Request, tx sip.ServerTransaction) {
	h := req.GetHeader("Authorization")
	if h == nil {
		l.challenge(req, tx)
		return
	}
	cred, err := digest.ParseCredentials(h.Value())
	if err != nil {
		l.challenge(req, tx)
		return
	}
	v, ok := l.nonces.LoadAndDelete(cred.Nonce)
	pass, known := l.pass(cred.Username)
	if !ok || !known {
		if !known {
			_ = tx.Respond(sip.NewResponseFromRequest(req, sip.StatusForbidden, "Unknown Lab phone", nil))
			return
		}
		l.challenge(req, tx)
		return
	}
	chal := v.(digest.Challenge)
	want, err := digest.Digest(&chal, digest.Options{Method: "REGISTER", URI: cred.URI, Username: cred.Username, Password: pass})
	if err != nil || want.Response != cred.Response {
		_ = tx.Respond(sip.NewResponseFromRequest(req, sip.StatusForbidden, "Wrong password", nil))
		return
	}
	aor := req.To().Address.User
	if aor != cred.Username {
		_ = tx.Respond(sip.NewResponseFromRequest(req, sip.StatusForbidden, "AOR does not match auth user", nil))
		return
	}
	contact := req.Contact()
	expires := 300
	if e := req.GetHeader("Expires"); e != nil {
		expires, _ = strconv.Atoi(e.Value())
	}
	if contact != nil {
		if e, ok := contact.Params.Get("expires"); ok {
			expires, _ = strconv.Atoi(e)
		}
	}
	l.mu.Lock()
	if expires == 0 || contact == nil {
		delete(l.contacts, aor)
	} else {
		l.contacts[aor] = *contact.Address.Clone()
	}
	l.mu.Unlock()
	res := sip.NewResponseFromRequest(req, sip.StatusOK, "OK", nil)
	if contact != nil {
		res.AppendHeader(sip.HeaderClone(contact))
	}
	res.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expires)))
	_ = tx.Respond(res)
}

func (l *Lab) onInvite(in *diago.DialogServerSession) {
	dialed := in.InviteRequest.Recipient.User
	switch dialed {
	case "600":
		if med, err := in.Answer(diago.AnswerOptions{}); err == nil {
			_ = med.Echo()
		}
		return
	case "601":
		if med, err := in.Answer(diago.AnswerOptions{}); err == nil {
			tone := audio.Tone{Freq: 1000, Amp: 0.4}
			play(in.Context(), med, 10*time.Minute, func(f *audio.Frame) bool { tone.Next(f); return true })
		}
		return
	case "602":
		if med, err := in.Answer(diago.AnswerOptions{}); err == nil {
			s := audio.NewSample()
			play(in.Context(), med, time.Minute, s.Next)
			hangup(in)
		}
		return
	case "603":
		if med, err := in.Answer(diago.AnswerOptions{}); err == nil {
			dtmfEcho(in.Context(), med)
		}
		return
	case "800":
		if med, err := in.Answer(diago.AnswerOptions{}); err == nil {
			l.room.join(in.Context(), med)
		}
		return
	case "486":
		_ = in.Respond(sip.StatusBusyHere, "Busy Here", nil)
		return
	}
	l.mu.Lock()
	contact, ok := l.contacts[dialed]
	l.mu.Unlock()
	if !ok {
		_ = in.Respond(sip.StatusNotFound, "Not Found", nil)
		return
	}
	l.connect(in, dialed, contact)
}

// connect is the proxy between two Lab phones, done as a B2BUA: ring the
// caller, call the callee at its Contact, and bridge the audio once the
// callee answers. DTMF passes through.
func (l *Lab) connect(in *diago.DialogServerSession, dialed string, contact sip.Uri) {
	_ = in.Trying()
	out, err := l.dg.NewDialog(contact, diago.NewDialogOptions{})
	if err != nil {
		_ = in.Respond(sip.StatusInternalServerError, "Server error", nil)
		return
	}
	defer out.Close()
	from := &sip.FromHeader{DisplayName: in.InviteRequest.From().DisplayName,
		Address: sip.Uri{Scheme: "sip", User: in.FromUser(), Host: l.Host}, Params: sip.NewParams()}
	from.Params.Add("tag", sip.GenerateTagN(16))
	to := &sip.ToHeader{Address: sip.Uri{Scheme: "sip", User: dialed, Host: l.Host}, Params: sip.NewParams()}
	ctx, cancel := context.WithTimeout(in.Context(), 2*time.Minute)
	defer cancel()
	outMed, err := out.Invite(ctx, diago.InviteClientOptions{
		Headers: []sip.Header{from, to},
		OnResponse: func(res *sip.Response) error {
			if res.StatusCode == sip.StatusRinging {
				_ = in.Ringing()
			}
			return nil
		},
	})
	if err != nil {
		code, reason := sip.StatusTemporarilyUnavailable, "Unavailable"
		var re *sipgo.ErrDialogResponse
		if errors.As(err, &re) && re.Res != nil {
			code, reason = re.Res.StatusCode, re.Res.Reason
		}
		if in.Context().Err() == nil {
			_ = in.Respond(code, reason, nil)
		}
		return
	}
	if err := out.Ack(ctx); err != nil {
		return
	}
	inMed, err := in.Answer(diago.AnswerOptions{})
	if err != nil {
		hangupClient(out)
		return
	}
	bridge := diago.NewBridge()
	bridge.DTMFpass = true
	if err := bridge.AddDialogMedia(inMed); err != nil {
		hangup(in)
		hangupClient(out)
		return
	}
	if err := bridge.AddDialogMedia(outMed); err != nil {
		hangup(in)
		hangupClient(out)
		return
	}
	select {
	case <-in.Context().Done():
		hangupClient(out)
	case <-out.Context().Done():
		hangup(in)
	}
}

func hangup(d *diago.DialogServerSession) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = d.Hangup(ctx)
}

func hangupClient(d *diago.DialogClientSession) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = d.Hangup(ctx)
}

// play writes frames from next every 20 ms until it returns false, the call
// ends or max passes. Incoming audio is read and dropped.
func play(ctx context.Context, med *diago.DialogMedia, max time.Duration, next func(*audio.Frame) bool) {
	pt := media.CodecAudioFromSession(med.MediaSession()).PayloadType
	w, err := med.AudioWriter()
	if err != nil {
		return
	}
	if r, err := med.AudioReader(); err == nil {
		go drain(ctx, r)
	}
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	var f audio.Frame
	buf := make([]byte, 0, audio.FrameLen)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if !next(&f) {
				return
			}
			if _, err := w.Write(audio.Encode(pt, &f, buf[:0])); err != nil {
				return
			}
		}
	}
}

func drain(ctx context.Context, r io.Reader) {
	buf := make([]byte, media.RTPBufSize)
	for ctx.Err() == nil {
		if _, err := r.Read(buf); err != nil {
			return
		}
	}
}

// dtmfEcho sends back every digit it receives, with silence in between.
func dtmfEcho(ctx context.Context, med *diago.DialogMedia) {
	dr, err := med.AudioReaderDTMF()
	if err != nil {
		return
	}
	dw, err := med.AudioWriterDTMF()
	if err != nil {
		return
	}
	digits := make(chan rune, 32)
	dr.OnDTMF(func(r rune) error {
		select {
		case digits <- r:
		default:
		}
		return nil
	})
	go drain(ctx, dr)
	pt := media.CodecAudioFromSession(med.MediaSession()).PayloadType
	silence := audio.Encode(pt, &audio.Frame{}, nil)
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-digits:
			_ = dw.WriteDTMF(r)
		case <-tk.C:
			if _, err := dw.Write(silence); err != nil {
				return
			}
		}
	}
}
