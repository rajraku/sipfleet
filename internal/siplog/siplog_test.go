package siplog

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"
)

const register = "REGISTER sip:127.0.0.1:5070 SIP/2.0\r\n" +
	"Via: SIP/2.0/UDP 127.0.0.1:5080;branch=z9hG4bK1\r\n" +
	"From: <sip:2001@127.0.0.1>;tag=a\r\n" +
	"To: <sip:2001@127.0.0.1>\r\n" +
	"Call-ID: reg-1\r\n" +
	"CSeq: 2 REGISTER\r\n" +
	"Authorization: Digest username=\"2001\", realm=\"lab\", nonce=\"abc\", uri=\"sip:127.0.0.1\", response=\"0123\"\r\n" +
	"Content-Length: 0\r\n\r\n"

const ok = "SIP/2.0 200 OK\r\n" +
	"Via: SIP/2.0/UDP 127.0.0.1:5080;branch=z9hG4bK1\r\n" +
	"From: <sip:someone@127.0.0.1>;tag=a\r\n" +
	"To: <sip:someone@127.0.0.1>;tag=b\r\n" +
	"Call-ID: reg-1\r\n" +
	"CSeq: 2 REGISTER\r\n" +
	"Content-Length: 0\r\n\r\n"

func resolver(u string) (int64, bool) {
	if u == "2001" {
		return 7, true
	}
	return 0, false
}

func TestRecordMatchesAndMasks(t *testing.T) {
	l := New(resolver, DefaultLimits)
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5070}
	l.Record([]byte(register), true, addr)
	l.Record([]byte(ok), false, addr) // matched by Call-ID only
	l.Event(7, "reg-1", "Registered")
	es := l.Phone(7)
	if len(es) != 3 {
		t.Fatalf("got %d entries, want 3", len(es))
	}
	if es[0].Method != "REGISTER" || es[1].Status != 200 || es[1].Method != "REGISTER" {
		t.Fatalf("bad entries: %+v", es[:2])
	}
	if strings.Contains(es[0].Raw, "0123") || strings.Contains(es[0].Raw, `nonce="abc"`) {
		t.Fatal("digest values not masked")
	}
	var buf bytes.Buffer
	if err := WriteText(&buf, es); err != nil || !strings.Contains(buf.String(), "-> 127.0.0.1:5070  REGISTER") {
		t.Fatalf("text export: %v %q", err, buf.String())
	}
	buf.Reset()
	if err := WriteJSONL(&buf, es); err != nil || strings.Count(buf.String(), "\n") != 3 {
		t.Fatalf("jsonl export: %v", err)
	}
}

func TestLimits(t *testing.T) {
	l := New(resolver, Limits{PerPhone: 5, MaxAge: time.Hour, MaxBytes: 1 << 20})
	for i := 0; i < 12; i++ {
		l.Event(7, "", "e%d", i)
	}
	es := l.Phone(7)
	if len(es) != 5 || es[0].Text != "e7" {
		t.Fatalf("got %d entries starting %q", len(es), es[0].Text)
	}
	l.Clear(7)
	if l.Count(7) != 0 {
		t.Fatal("clear failed")
	}
}
