// Package trace captures every SIP datagram on the shared UDP port and files it
// under the phone it belongs to. It is the "wrap the UDP socket" idea from the plan.
package trace

import (
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
)

type Entry struct {
	At     time.Time
	Out    bool // true = we sent it
	Remote string
	Start  string // first line
	CallID string
	Phone  string // extension, "" if unmatched
	Raw    string
}

// Log keeps entries per phone, in memory, capped per phone.
type Log struct {
	mu       sync.Mutex
	isPhone  func(user string) bool
	byPhone  map[string][]Entry
	callIDs  map[string]string
	unrouted []Entry
	Cap      int
}

func NewLog(isPhone func(string) bool) *Log {
	return &Log{isPhone: isPhone, byPhone: map[string][]Entry{}, callIDs: map[string]string{}, Cap: 2000}
}

var authRe = regexp.MustCompile(`(?i)(response|nonce|cnonce)="[^"]*"`)

func mask(raw string) string { return authRe.ReplaceAllString(raw, `$1="***"`) }

func (l *Log) record(b []byte, out bool, remote net.Addr) {
	msg, err := sip.ParseMessage(append([]byte(nil), b...))
	if err != nil {
		return // keepalives (CRLF) and junk
	}
	e := Entry{At: time.Now(), Out: out, Remote: remote.String(), Start: startLine(msg), Raw: mask(string(b))}
	if c := msg.CallID(); c != nil {
		e.CallID = c.Value()
	}

	// Pick the user part that names our phone. A phone is the From side of what it
	// sends and the To / Request-URI side of what it receives.
	var cands []string
	switch m := msg.(type) {
	case *sip.Request:
		if out {
			cands = []string{userOf(m.From()), userOfTo(m.To())}
		} else {
			cands = []string{m.Recipient.User, userOfTo(m.To()), userOf(m.From())}
		}
	case *sip.Response:
		if out {
			cands = []string{userOfTo(m.To()), userOf(m.From())}
		} else {
			cands = []string{userOf(m.From()), userOfTo(m.To())}
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if p, ok := l.callIDs[e.CallID]; ok && e.CallID != "" {
		e.Phone = p
	} else {
		for _, u := range cands {
			if u != "" && l.isPhone(u) {
				e.Phone = u
				if e.CallID != "" {
					l.callIDs[e.CallID] = u
				}
				break
			}
		}
	}
	if e.Phone == "" {
		l.unrouted = append(l.unrouted, e)
		return
	}
	list := append(l.byPhone[e.Phone], e)
	if len(list) > l.Cap {
		list = list[len(list)-l.Cap:]
	}
	l.byPhone[e.Phone] = list
}

func userOf(h *sip.FromHeader) string {
	if h == nil {
		return ""
	}
	return h.Address.User
}
func userOfTo(h *sip.ToHeader) string {
	if h == nil {
		return ""
	}
	return h.Address.User
}

func (l *Log) Phone(ext string) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Entry(nil), l.byPhone[ext]...)
}

func (l *Log) Counts() (routed, unrouted, phones int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, v := range l.byPhone {
		routed += len(v)
	}
	return routed, len(l.unrouted), len(l.byPhone)
}

// Ladder prints a phone's log as short arrow lines, the text form of the ladder view.
func Ladder(es []Entry) string {
	var b strings.Builder
	for _, e := range es {
		arrow := "<-"
		if e.Out {
			arrow = "->"
		}
		b.WriteString(e.At.Format("15:04:05.000") + " " + arrow + " " + e.Start + "\n")
	}
	return b.String()
}

// Conn wraps the UDP socket handed to sipgo.
type Conn struct {
	net.PacketConn
	Log *Log
}

func (c *Conn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := c.PacketConn.ReadFrom(b)
	if err == nil && n > 0 && c.Log != nil {
		c.Log.record(b[:n], false, a)
	}
	return n, a, err
}

func (c *Conn) WriteTo(b []byte, a net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(b, a)
	if err == nil && c.Log != nil {
		c.Log.record(b, true, a)
	}
	return n, err
}

func startLine(m sip.Message) string {
	switch v := m.(type) {
	case *sip.Request:
		return v.StartLine()
	case *sip.Response:
		return v.StartLine()
	}
	return ""
}
