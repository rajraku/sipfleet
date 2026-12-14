package config

import "testing"

func TestDefaultsAndErrors(t *testing.T) {
	for _, k := range []string{"SIPFLEET_LISTEN", "SIPFLEET_SIP_HOST", "SIPFLEET_SIP_PORT", "SIPFLEET_LAB_PORT", "SIPFLEET_RTP_PORTS", "SIPFLEET_TLS", "SIPFLEET_LOG_LEVEL"} {
		t.Setenv(k, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" || c.SIPPort != 5080 || c.LabPort != 5070 || c.RTPStart != 10000 || c.RTPEnd != 10999 || c.TLS != "off" {
		t.Fatalf("defaults: %+v", c)
	}
	t.Setenv("SIPFLEET_SIP_HOST", "0.0.0.0")
	if _, err := Load(); err == nil {
		t.Fatal("0.0.0.0 accepted")
	}
	t.Setenv("SIPFLEET_SIP_HOST", "")
	t.Setenv("SIPFLEET_RTP_PORTS", "10000")
	if _, err := Load(); err == nil {
		t.Fatal("bad RTP range accepted")
	}
}
