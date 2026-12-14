// Package pjsip writes the Asterisk pjsip.conf blocks that match a phone's
// settings. The same settings drive how the SipFleet phone behaves, so the
// two can't drift apart.
package pjsip

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// Phone is what the generator needs to know about one phone.
type Phone struct {
	Username    string
	Password    string // written as is; pass "********" to mask it
	DisplayName string
	Codecs      []string
	DTMF        string
	Transport   string
	Expiry      int
	NAT         bool
	Context     string
}

// Mask is what a hidden password looks like.
const Mask = "********"

// DefaultContext is the dialplan context new phones get.
const DefaultContext = "from-sipfleet"

func dtmfMode(m string) string {
	switch m {
	case "", "rfc4733", "rfc2833":
		return "rfc4733"
	}
	return m
}

// Write writes the endpoint, auth and aor sections for one phone.
func Write(w io.Writer, p Phone) error {
	ctx := p.Context
	if ctx == "" {
		ctx = DefaultContext
	}
	codecs := p.Codecs
	if len(codecs) == 0 {
		codecs = []string{"ulaw", "alaw"}
	}
	exp := p.Expiry
	if exp <= 0 {
		exp = 300
	}
	tr := p.Transport
	if tr == "" {
		tr = "udp"
	}
	name := p.DisplayName
	if name == "" {
		name = "Phone " + p.Username
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s]\n", p.Username)
	fmt.Fprintf(&b, "type=endpoint\n")
	fmt.Fprintf(&b, "; transport=transport-%s  (uncomment to pin the phone to a transport)\n", tr)
	fmt.Fprintf(&b, "context=%s\n", ctx)
	fmt.Fprintf(&b, "disallow=all\n")
	fmt.Fprintf(&b, "allow=%s\n", strings.Join(codecs, ","))
	fmt.Fprintf(&b, "dtmf_mode=%s\n", dtmfMode(p.DTMF))
	fmt.Fprintf(&b, "direct_media=no\n")
	fmt.Fprintf(&b, "callerid=\"%s\" <%s>\n", strings.ReplaceAll(name, `"`, ""), p.Username)
	if p.NAT {
		fmt.Fprintf(&b, "rtp_symmetric=yes\nforce_rport=yes\nrewrite_contact=yes\n")
	}
	fmt.Fprintf(&b, "auth=%s-auth\n", p.Username)
	fmt.Fprintf(&b, "aors=%s\n\n", p.Username)
	fmt.Fprintf(&b, "[%s-auth]\n", p.Username)
	fmt.Fprintf(&b, "type=auth\nauth_type=userpass\n")
	fmt.Fprintf(&b, "username=%s\npassword=%s\n\n", p.Username, p.Password)
	fmt.Fprintf(&b, "[%s]\n", p.Username)
	fmt.Fprintf(&b, "type=aor\nmax_contacts=1\nremove_existing=yes\nqualify_frequency=30\n")
	fmt.Fprintf(&b, "default_expiration=%d\n", exp)
	_, err := io.WriteString(w, b.String())
	return err
}

// WriteAll writes one file for the whole bank, made to be pulled into
// Asterisk with #include pjsip_sipfleet.conf.
func WriteAll(w io.Writer, ps []Phone, now time.Time) error {
	if _, err := fmt.Fprintf(w, "; pjsip_sipfleet.conf: %d phones, written by SipFleet on %s\n; Add to pjsip.conf with: #include pjsip_sipfleet.conf\n\n", len(ps), now.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	for i, p := range ps {
		if i > 0 {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return err
			}
		}
		if err := Write(w, p); err != nil {
			return err
		}
	}
	return nil
}
