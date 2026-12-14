package auth

import "testing"

func TestHashVerify(t *testing.T) {
	h, err := Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify("correct horse", h) || Verify("wrong horse", h) || Verify("x", "garbage") {
		t.Fatal("verify")
	}
}

func TestSessionsAndLimit(t *testing.T) {
	s := NewSessions()
	ses := s.New(7)
	if got, ok := s.Get(ses.Token); !ok || got.UserID != 7 {
		t.Fatal("get")
	}
	s.End(ses.Token)
	if _, ok := s.Get(ses.Token); ok {
		t.Fatal("ended session still valid")
	}
	for i := 0; i < failMax; i++ {
		if err := s.Allow("1.2.3.4"); err != nil {
			t.Fatal(err)
		}
		s.Failed("1.2.3.4")
	}
	if s.Allow("1.2.3.4") == nil {
		t.Fatal("limit not applied")
	}
	if s.Allow("5.6.7.8") != nil {
		t.Fatal("limit applied to another address")
	}
}
