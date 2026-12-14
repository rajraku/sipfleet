package pjsip

import (
	"strings"
	"testing"
	"time"
)

func TestWrite(t *testing.T) {
	var b strings.Builder
	if err := Write(&b, Phone{Username: "2001", Password: "pw", Codecs: []string{"alaw"}, NAT: true, Expiry: 120}); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{
		"[2001]\ntype=endpoint\n", "context=from-sipfleet\n", "allow=alaw\n", "dtmf_mode=rfc4733\n",
		"direct_media=no\n", `callerid="Phone 2001" <2001>`, "rtp_symmetric=yes\n", "rewrite_contact=yes\n",
		"auth=2001-auth\n", "aors=2001\n", "[2001-auth]\ntype=auth\nauth_type=userpass\nusername=2001\npassword=pw\n",
		"type=aor\nmax_contacts=1\nremove_existing=yes\nqualify_frequency=30\ndefault_expiration=120\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	b.Reset()
	_ = Write(&b, Phone{Username: "2002", Password: Mask})
	if strings.Contains(b.String(), "rtp_symmetric") || !strings.Contains(b.String(), "allow=ulaw,alaw") {
		t.Errorf("defaults wrong:\n%s", b.String())
	}
}

func TestWriteAll(t *testing.T) {
	var b strings.Builder
	_ = WriteAll(&b, []Phone{{Username: "1"}, {Username: "2"}}, time.Unix(0, 0))
	if strings.Count(b.String(), "type=endpoint") != 2 || !strings.HasPrefix(b.String(), "; pjsip_sipfleet.conf: 2 phones") {
		t.Fatal(b.String())
	}
}
