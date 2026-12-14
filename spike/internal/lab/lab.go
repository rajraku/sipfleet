// Package lab is a tiny SIP server for the spike: a digest-auth registrar,
// test lines 600 (echo) and 601 (1 kHz tone), a B2BUA that connects phone to
// phone, and Originate, which calls a phone the way Asterisk does (INVITE to
// the registered Contact, with To set to that Contact).
package lab

import (
	"context"
	"fmt"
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
	"github.com/rajraku/sipfleet/spike/internal/bank"
	"github.com/rajraku/sipfleet/spike/internal/tone"
)

type Lab struct {
	Host  string
	Port  int
	users map[string]string

	ua  *sipgo.UserAgent
	srv *sipgo.Server
	dg  *diago.Diago
	log *slog.Logger

	mu       sync.Mutex
	contacts map[string]sip.Uri // AOR user -> registered Contact URI
	nonces   sync.Map
}

func New(host string, port int, users map[string]string, log *slog.Logger) (*Lab, error) {
	if log == nil {
		log = slog.Default()
	}
	l := &Lab{Host: host, Port: port, users: users, log: log, contacts: map[string]sip.Uri{}}
	var err error
	l.ua, err = sipgo.NewUA(sipgo.WithUserAgent("lab"), sipgo.WithUserAgentHostname(host))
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
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw, media.CodecTelephoneEvent8000}}),
	)
	l.srv.OnRegister(l.onRegister)
	return l, nil
}

func (l *Lab) Start(ctx context.Context) error {
	return l.dg.ServeBackground(ctx, l.onInvite)
}

// Contacts returns a copy of the registrations.
func (l *Lab) Contacts() map[string]sip.Uri {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]sip.Uri, len(l.contacts))
	for k, v := range l.contacts {
		out[k] = v
	}
	return out
}

func (l *Lab) challenge(req *sip.Request, tx sip.ServerTransaction) {
	chal := digest.Challenge{Realm: "sipfleet-lab", Nonce: sip.GenerateTagN(24), Algorithm: "MD5"}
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
	pass, known := l.users[cred.Username]
	if !ok || !known {
		l.challenge(req, tx)
		return
	}
	chal := v.(digest.Challenge)
	want, err := digest.Digest(&chal, digest.Options{Method: "REGISTER", URI: cred.URI, Username: cred.Username, Password: pass})
	if err != nil || want.Response != cred.Response {
		_ = tx.Respond(sip.NewResponseFromRequest(req, sip.StatusForbidden, "Bad credentials", nil))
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
	case "600": // echo
		med, err := in.Answer(diago.AnswerOptions{})
		if err != nil {
			return
		}
		_ = med.Echo()
		return
	case "601": // 1 kHz tone
		med, err := in.Answer(diago.AnswerOptions{})
		if err != nil {
			return
		}
		var m tone.Meter
		bank.RunTone(in.Context(), med, 1000, 5*time.Minute, &m)
		return
	}

	l.mu.Lock()
	contact, ok := l.contacts[dialed]
	l.mu.Unlock()
	if !ok {
		_ = in.Respond(sip.StatusNotFound, "Not Found", nil)
		return
	}
	// B2BUA: answer the caller, call the callee at its Contact, bridge the audio.
	_ = in.Trying()
	bridge := diago.NewBridge()
	med, err := in.Answer(diago.AnswerOptions{})
	if err != nil {
		return
	}
	if err := bridge.AddDialogMedia(med); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(in.Context(), 10*time.Second)
	defer cancel()
	out, _, err := l.dg.InviteBridge(ctx, contact, &bridge, diago.InviteOptions{Originator: in})
	if err != nil {
		l.log.Warn("b2bua leg failed", "to", dialed, "error", err)
		return
	}
	defer out.Close()
	select {
	case <-in.Context().Done():
	case <-out.Context().Done():
	}
	hctx, hc := context.WithTimeout(context.Background(), 3*time.Second)
	defer hc()
	_ = in.Hangup(hctx)
	_ = out.Hangup(hctx)
}

type OriginateResult struct {
	Ext      string
	Contact  string
	Answered bool
	Err      error
	Meter    tone.Meter
}

// Originate calls a registered phone, plays a tone at freq for hold, and checks the
// same tone comes back (the bank phones echo).
func (l *Lab) Originate(ctx context.Context, ext string, freq float64, hold time.Duration) *OriginateResult {
	res := &OriginateResult{Ext: ext, Meter: tone.Meter{Freq: freq}}
	l.mu.Lock()
	contact, ok := l.contacts[ext]
	l.mu.Unlock()
	if !ok {
		res.Err = fmt.Errorf("%s not registered", ext)
		return res
	}
	res.Contact = contact.String()
	d, err := l.dg.NewDialog(contact, diago.NewDialogOptions{})
	if err != nil {
		res.Err = err
		return res
	}
	defer d.Close()
	from := &sip.FromHeader{DisplayName: "Lab", Address: sip.Uri{Scheme: "sip", User: "9000", Host: net.JoinHostPort(l.Host, strconv.Itoa(l.Port))}, Params: sip.NewParams()}
	from.Params.Add("tag", sip.GenerateTagN(16))
	ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	med, err := d.Invite(ictx, diago.InviteClientOptions{Headers: []sip.Header{from}})
	if err != nil {
		res.Err = err
		return res
	}
	if err := d.Ack(ictx); err != nil {
		res.Err = err
		return res
	}
	res.Answered = true
	bank.RunTone(d.Context(), med, freq, hold, &res.Meter)
	hctx, hc := context.WithTimeout(context.Background(), 3*time.Second)
	defer hc()
	_ = d.Hangup(hctx)
	return res
}
