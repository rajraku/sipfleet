// Package bank is SipFleet's phone bank: many SIP phones in one process,
// sharing one sipgo/diago user agent and one UDP SIP port.
//
// diago assumes one identity per process and puts its single name in every
// Contact. Each phone here gets its own identity by editing the requests
// diago exposes before they are sent (the phase 0 finding):
//   - REGISTER: RegisterTransaction.Origin gets Contact user, From and To.
//   - outbound INVITE: the dialog's Contact user and a From header for the phone.
//   - incoming INVITE: one handler routes by the Request-URI user, which is
//     the Contact user the phone registered, falling back to the To user.
package bank

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/rajraku/sipfleet/internal/siplog"
)

// Target is where a phone registers and sends its calls.
type Target struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Domain string `json:"domain"` // AOR host; the server host when empty
}

// PhoneConfig is everything chosen when a phone is created.
type PhoneConfig struct {
	ID          int64    `json:"id"`
	ServerID    int64    `json:"server_id"`
	Username    string   `json:"username"`
	Password    string   `json:"-"`
	DisplayName string   `json:"display_name"`
	Codecs      []string `json:"codecs"` // "ulaw", "alaw" in order of preference
	DTMF        string   `json:"dtmf"`   // "rfc4733"
	Transport   string   `json:"transport"`
	Expiry      int      `json:"expiry"` // REGISTER expiry in seconds
	NAT         bool     `json:"nat"`
	Context     string   `json:"context"`
	AutoAnswer  bool     `json:"auto_answer"`
	Enabled     bool     `json:"enabled"` // register while SipFleet runs
	Target      Target   `json:"-"`
}

// Registration states.
const (
	RegOff         = "off"
	RegRegistering = "registering"
	RegRegistered  = "registered"
	RegFailed      = "failed"
)

// Call states.
const (
	CallIdle     = "idle"
	CallDialing  = "dialing"  // we sent INVITE, no ringing yet
	CallRinging  = "ringing"  // the far end is ringing
	CallIncoming = "incoming" // a call is ringing on this phone
	CallActive   = "active"
)

// CallStatus describes the call a phone is in, if any.
type CallStatus struct {
	State     string          `json:"state"`
	Direction string          `json:"direction,omitempty"` // "in" or "out"
	Peer      string          `json:"peer,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Since     time.Time       `json:"since,omitempty"`
	Codec     string          `json:"codec,omitempty"`
	RTP       siplog.RTPStats `json:"rtp"`
}

// Status is a phone's live state, sent to the browser.
type Status struct {
	ID           int64      `json:"id"`
	Reg          string     `json:"reg"`
	RegError     string     `json:"reg_error,omitempty"`
	RegisteredAt time.Time  `json:"registered_at,omitempty"`
	Call         CallStatus `json:"call"`
	PTT          bool       `json:"ptt"` // the mic is feeding this phone
	Listeners    int        `json:"listeners"`
}

// Config sets up the bank.
type Config struct {
	Host      string // a real IP, not 0.0.0.0 (diago would send from a second socket)
	Port      int
	UserAgent string
	Logger    *slog.Logger
	// OnChange is called after a phone's Status changes. Keep it quick.
	OnChange func(id int64)
}

// Bank holds every phone.
type Bank struct {
	cfg Config
	log *slog.Logger
	ua  *sipgo.UserAgent
	srv *sipgo.Server
	dg  *diago.Diago
	// Log is the per-phone log.
	Log *siplog.Log

	mu     sync.RWMutex
	phones map[int64]*Phone
	byUser map[string]*Phone

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New makes a bank. Call Start to open the SIP port.
func New(cfg Config) (*Bank, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "SipFleet"
	}
	if ip := net.ParseIP(cfg.Host); ip == nil || ip.IsUnspecified() {
		return nil, fmt.Errorf("SIP host %q must be a real IP address, not 0.0.0.0 or a name", cfg.Host)
	}
	b := &Bank{cfg: cfg, log: cfg.Logger, phones: map[int64]*Phone{}, byUser: map[string]*Phone{}}
	b.Log = siplog.New(b.resolve, siplog.DefaultLimits)
	var err error
	b.ua, err = sipgo.NewUA(sipgo.WithUserAgent(cfg.UserAgent), sipgo.WithUserAgentHostname(cfg.Host))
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
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: cfg.Host, BindPort: cfg.Port}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw, media.CodecAudioAlaw, media.CodecTelephoneEvent8000}}),
	)
	return b, nil
}

func (b *Bank) resolve(user string) (int64, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if p := b.byUser[user]; p != nil {
		return p.id, true
	}
	return 0, false
}

// Addr is the shared SIP address, host:port.
func (b *Bank) Addr() string { return net.JoinHostPort(b.cfg.Host, strconv.Itoa(b.cfg.Port)) }

// Start opens the shared UDP socket (wrapped for the log) and serves it.
func (b *Bank) Start(ctx context.Context) error {
	b.ctx, b.cancel = context.WithCancel(ctx)
	conn, err := net.ListenPacket("udp", b.Addr())
	if err != nil {
		return fmt.Errorf("open SIP port: %w", err)
	}
	b.dg.HandleFunc(b.onInvite)
	go func() {
		<-b.ctx.Done()
		conn.Close()
	}()
	go func() { _ = b.srv.ServeUDP(&siplog.Conn{PacketConn: conn, Log: b.Log}) }()
	// Wait until sipgo has the socket in its pool; otherwise the first
	// REGISTER would try to open its own socket on the same port and fail.
	addr := conn.LocalAddr().String()
	for i := 0; i < 400; i++ {
		if c, _ := b.srv.TransportLayer().GetConnection("udp", addr); c != nil {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("SIP listener %s not ready", addr)
}

// Stop hangs up every call, unregisters every phone and waits, up to the
// context's deadline.
func (b *Bank) Stop(ctx context.Context) {
	b.mu.RLock()
	for _, p := range b.phones {
		p.Hangup()
		p.stopRegister()
	}
	b.mu.RUnlock()
	done := make(chan struct{})
	go func() { b.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	if b.cancel != nil {
		b.cancel()
	}
}

// ErrUserTaken means another phone already uses this username. Phones
// share one SIP port and are told apart by the user part of their URI, so
// usernames are unique across the bank.
var ErrUserTaken = errors.New("another phone already uses this username")

// Put adds a phone, or replaces the settings of an existing one. A changed
// phone that was registered registers again with the new settings.
func (b *Bank) Put(cfg PhoneConfig) (*Phone, error) {
	if cfg.Expiry <= 0 {
		cfg.Expiry = 300
	}
	if len(cfg.Codecs) == 0 {
		cfg.Codecs = []string{"ulaw", "alaw"}
	}
	b.mu.Lock()
	if other := b.byUser[cfg.Username]; other != nil && other.id != cfg.ID {
		b.mu.Unlock()
		return nil, ErrUserTaken
	}
	p := b.phones[cfg.ID]
	if p == nil {
		p = &Phone{b: b, id: cfg.ID, reg: RegOff, taps: map[*Tap]struct{}{}, feeds: map[any]*feed{}}
		b.phones[cfg.ID] = p
	} else if p.cfg.Username != cfg.Username {
		delete(b.byUser, p.cfg.Username)
	}
	b.byUser[cfg.Username] = p
	b.mu.Unlock()

	p.mu.Lock()
	old := p.cfg
	p.cfg = cfg
	wasOn := p.regCancel != nil
	p.mu.Unlock()
	if wasOn && (old.Username != cfg.Username || old.Password != cfg.Password || old.Target != cfg.Target || old.Expiry != cfg.Expiry) {
		p.stopRegister()
		p.StartRegister()
	}
	return p, nil
}

// Remove hangs up, unregisters and forgets a phone.
func (b *Bank) Remove(id int64) {
	b.mu.Lock()
	p := b.phones[id]
	if p != nil {
		delete(b.phones, id)
		if b.byUser[p.cfg.Username] == p {
			delete(b.byUser, p.cfg.Username)
		}
	}
	b.mu.Unlock()
	if p != nil {
		p.Hangup()
		p.stopRegister()
		b.Log.Clear(id)
	}
}

// Phone returns a phone by id, or nil.
func (b *Bank) Phone(id int64) *Phone {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.phones[id]
}

// Phones returns every phone, ordered by id.
func (b *Bank) Phones() []*Phone {
	b.mu.RLock()
	out := make([]*Phone, 0, len(b.phones))
	for _, p := range b.phones {
		out = append(out, p)
	}
	b.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// Password returns the password of the phone with this username, for the
// Lab registrar.
func (b *Bank) Password(user string) (string, bool) {
	b.mu.RLock()
	p := b.byUser[user]
	b.mu.RUnlock()
	if p == nil {
		return "", false
	}
	return p.Config().Password, true
}

func (b *Bank) changed(id int64) {
	if b.cfg.OnChange != nil {
		b.cfg.OnChange(id)
	}
}

// onInvite is the single diago handler for every phone.
func (b *Bank) onInvite(d *diago.DialogServerSession) {
	ru := d.InviteRequest.Recipient.User
	b.mu.RLock()
	p := b.byUser[ru]
	if p == nil {
		p = b.byUser[d.ToUser()]
	}
	b.mu.RUnlock()
	if p == nil {
		b.log.Warn("incoming call matches no phone", "request_uri_user", ru, "to_user", d.ToUser())
		_ = d.Respond(sip.StatusNotFound, "No such phone", nil)
		return
	}
	p.incoming(d)
}
