// Package siplog keeps the per-phone log: every SIP message a phone sent or
// received, its call events and the audio quality of each call.
//
// SIP messages are captured by wrapping the one UDP socket all phones share
// (Conn). Each datagram is matched to a phone by the user part of the
// Request-URI, To or From, and then by Call-ID, as the phase 0 spike did.
package siplog

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
)

// Kinds of entry.
const (
	KindSIP   = "sip"
	KindEvent = "event"
	KindRTP   = "rtp"
)

// RTPStats is the audio quality of one call.
type RTPStats struct {
	Sent     uint64  `json:"sent"`
	Received uint64  `json:"received"`
	Lost     uint64  `json:"lost"`
	JitterMs float64 `json:"jitter_ms"`
	Codec    string  `json:"codec,omitempty"`
	Local    string  `json:"local,omitempty"`
	Remote   string  `json:"remote,omitempty"`
}

// Entry is one line of a phone's log.
type Entry struct {
	Seq    uint64    `json:"seq"`
	At     time.Time `json:"at"`
	Phone  int64     `json:"phone"`
	Kind   string    `json:"kind"`
	Dir    string    `json:"dir,omitempty"` // "out" (sent) or "in" (received), SIP only
	Remote string    `json:"remote,omitempty"`
	Start  string    `json:"start,omitempty"` // SIP first line
	Method string    `json:"method,omitempty"`
	Status int       `json:"status,omitempty"`
	CallID string    `json:"call_id,omitempty"`
	CSeq   string    `json:"cseq,omitempty"`
	Raw    string    `json:"raw,omitempty"`  // full SIP text, digest values masked
	Text   string    `json:"text,omitempty"` // call event text
	RTP    *RTPStats `json:"rtp,omitempty"`
}

// Limits keep the log bounded.
type Limits struct {
	PerPhone int           // entries kept per phone
	MaxAge   time.Duration // entries older than this are dropped
	MaxBytes int           // all phones together, counting the raw text
}

// DefaultLimits are the plan's numbers: 2,000 entries or 24 hours per phone,
// with a global cap so 100 chatty phones cannot fill the machine.
var DefaultLimits = Limits{PerPhone: 2000, MaxAge: 24 * time.Hour, MaxBytes: 64 << 20}

// Resolver maps the user part of a SIP URI to a phone id.
type Resolver func(user string) (int64, bool)

// Log is the in-memory log of every phone.
type Log struct {
	mu       sync.Mutex
	lim      Limits
	resolve  Resolver
	seq      uint64
	byPhone  map[int64][]Entry
	callIDs  map[string]callRef
	unrouted []Entry
	bytes    int
}

type callRef struct {
	phone int64
	at    time.Time
}

// New makes an empty log.
func New(resolve Resolver, lim Limits) *Log {
	if lim.PerPhone == 0 {
		lim = DefaultLimits
	}
	return &Log{lim: lim, resolve: resolve, byPhone: map[int64][]Entry{}, callIDs: map[string]callRef{}}
}

var authRe = regexp.MustCompile(`(?i)\b(response|nonce|cnonce)="[^"]*"`)

// Mask hides digest values, which the UI and every export must never show.
func Mask(raw string) string { return authRe.ReplaceAllString(raw, `$1="***"`) }

// Event adds a call event for a phone.
func (l *Log) Event(phone int64, callID, format string, args ...any) {
	l.add(Entry{Phone: phone, Kind: KindEvent, CallID: callID, Text: fmt.Sprintf(format, args...)})
}

// RTP adds the audio quality of a finished call.
func (l *Log) RTP(phone int64, callID string, s RTPStats) {
	l.add(Entry{Phone: phone, Kind: KindRTP, CallID: callID, RTP: &s,
		Text: fmt.Sprintf("RTP sent %d, received %d, lost %d, jitter %.1f ms", s.Sent, s.Received, s.Lost, s.JitterMs)})
}

// Record files one SIP datagram. out is true when we sent it.
func (l *Log) Record(b []byte, out bool, remote net.Addr) {
	msg, err := sip.ParseMessage(append([]byte(nil), b...))
	if err != nil {
		return // keepalives (CRLF) and junk
	}
	e := Entry{Kind: KindSIP, Dir: "in", Raw: Mask(string(b))}
	if out {
		e.Dir = "out"
	}
	if remote != nil {
		e.Remote = remote.String()
	}
	if c := msg.CallID(); c != nil {
		e.CallID = c.Value()
	}
	if c := msg.CSeq(); c != nil {
		e.CSeq = c.Value()
	}
	// A phone is the From side of what it sends and the Request-URI or To
	// side of what it receives.
	var cands []string
	switch m := msg.(type) {
	case *sip.Request:
		e.Start, e.Method = m.StartLine(), string(m.Method)
		if out {
			cands = []string{fromUser(m), toUser(m)}
		} else {
			cands = []string{m.Recipient.User, toUser(m), fromUser(m)}
		}
	case *sip.Response:
		e.Start, e.Status = m.StartLine(), m.StatusCode
		if c := m.CSeq(); c != nil {
			e.Method = string(c.MethodName)
		}
		if out {
			cands = []string{toUser(m), fromUser(m)}
		} else {
			cands = []string{fromUser(m), toUser(m)}
		}
	}

	l.mu.Lock()
	ref, known := l.callIDs[e.CallID]
	l.mu.Unlock()
	if known && e.CallID != "" {
		e.Phone = ref.phone
	} else {
		for _, u := range cands {
			if id, ok := l.resolve(u); ok && u != "" {
				e.Phone = id
				break
			}
		}
	}
	if e.Phone == 0 {
		l.mu.Lock()
		l.seq++
		e.Seq, e.At = l.seq, time.Now()
		l.unrouted = append(l.unrouted, e)
		if len(l.unrouted) > 500 {
			l.unrouted = l.unrouted[len(l.unrouted)-500:]
		}
		l.mu.Unlock()
		return
	}
	if e.CallID != "" && !known {
		l.mu.Lock()
		l.callIDs[e.CallID] = callRef{phone: e.Phone, at: time.Now()}
		l.mu.Unlock()
	}
	l.add(e)
}

func fromUser(m sip.Message) string {
	if h := m.From(); h != nil {
		return h.Address.User
	}
	return ""
}

func toUser(m sip.Message) string {
	if h := m.To(); h != nil {
		return h.Address.User
	}
	return ""
}

func (l *Log) add(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.Seq = l.seq
	if e.At.IsZero() {
		e.At = time.Now()
	}
	list := append(l.byPhone[e.Phone], e)
	l.bytes += len(e.Raw) + 200
	cut := 0
	if len(list) > l.lim.PerPhone {
		cut = len(list) - l.lim.PerPhone
	}
	oldest := e.At.Add(-l.lim.MaxAge)
	for cut < len(list) && list[cut].At.Before(oldest) {
		cut++
	}
	list = l.trim(list, cut)
	l.byPhone[e.Phone] = list
	for l.bytes > l.lim.MaxBytes {
		// Trim a tenth of the busiest phone's log.
		var big int64
		for id, es := range l.byPhone {
			if len(es) > len(l.byPhone[big]) {
				big = id
			}
		}
		es := l.byPhone[big]
		if len(es) == 0 {
			break
		}
		l.byPhone[big] = l.trim(es, len(es)/10+1)
	}
	if len(l.callIDs) > 50000 {
		for k, v := range l.callIDs {
			if v.at.Before(oldest) || len(l.callIDs) > 40000 {
				delete(l.callIDs, k)
			}
		}
	}
}

func (l *Log) trim(list []Entry, n int) []Entry {
	if n <= 0 {
		return list
	}
	if n > len(list) {
		n = len(list)
	}
	for _, e := range list[:n] {
		l.bytes -= len(e.Raw) + 200
	}
	return append([]Entry(nil), list[n:]...)
}

// Phone returns a copy of a phone's log, oldest first.
func (l *Log) Phone(id int64) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Entry(nil), l.byPhone[id]...)
}

// All returns every phone's log merged by time, plus unmatched SIP, oldest
// first: the bank view.
func (l *Log) All() []Entry {
	l.mu.Lock()
	var out []Entry
	for _, es := range l.byPhone {
		out = append(out, es...)
	}
	out = append(out, l.unrouted...)
	l.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// Clear empties one phone's log, or every log when id is 0.
func (l *Log) Clear(id int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id == 0 {
		l.byPhone, l.unrouted, l.bytes = map[int64][]Entry{}, nil, 0
		return
	}
	l.byPhone[id] = l.trim(l.byPhone[id], len(l.byPhone[id]))
	delete(l.byPhone, id)
}

// Count returns how many entries a phone has.
func (l *Log) Count(id int64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byPhone[id])
}

// WriteText writes entries in an sngrep-like plain text layout.
func WriteText(w io.Writer, es []Entry) error {
	for _, e := range es {
		ts := e.At.Format("2006-01-02 15:04:05.000")
		var err error
		switch e.Kind {
		case KindSIP:
			arrow := "<-"
			if e.Dir == "out" {
				arrow = "->"
			}
			_, err = fmt.Fprintf(w, "%s  phone %d  %s %s  %s\n%s\n\n", ts, e.Phone, arrow, e.Remote, e.Start, strings.TrimRight(e.Raw, "\r\n"))
		default:
			_, err = fmt.Fprintf(w, "%s  phone %d  ** %s\n\n", ts, e.Phone, e.Text)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// WriteJSONL writes one JSON object per line, for scripts.
func WriteJSONL(w io.Writer, es []Entry) error {
	enc := json.NewEncoder(w)
	for _, e := range es {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return nil
}

// Conn wraps the UDP socket handed to sipgo so every datagram is logged.
type Conn struct {
	net.PacketConn
	Log *Log
}

// ReadFrom reads a datagram and logs it.
func (c *Conn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := c.PacketConn.ReadFrom(b)
	if err == nil && n > 0 && c.Log != nil {
		c.Log.Record(b[:n], false, a)
	}
	return n, a, err
}

// WriteTo sends a datagram and logs it.
func (c *Conn) WriteTo(b []byte, a net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(b, a)
	if err == nil && c.Log != nil {
		c.Log.Record(b, true, a)
	}
	return n, err
}
