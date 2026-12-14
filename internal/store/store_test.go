package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/rajraku/sipfleet/internal/secret"
)

func TestStore(t *testing.T) {
	ctx := context.Background()
	key, _, _ := secret.Load("test secret key value 123", "")
	path := filepath.Join(t.TempDir(), "sipfleet.db")
	s, err := Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := s.SaveServer(ctx, Server{Name: "Lab", Kind: KindLab, Host: "127.0.0.1", Port: 5070})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := s.AddPhones(ctx, []Phone{
		{ServerID: srv, Username: "2001", Password: "pw1", Codecs: []string{"ulaw"}, Enabled: true},
		{ServerID: srv, Username: "2002", Password: "pw2", Codecs: []string{"alaw", "ulaw"}, NAT: true},
	})
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	if _, err := s.AddPhones(ctx, []Phone{{ServerID: srv, Username: "2003", Password: "x"}, {ServerID: srv, Username: "2001", Password: "x"}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want duplicate, got %v", err)
	}
	ps, _ := s.Phones(ctx)
	if len(ps) != 2 {
		t.Fatalf("a failed batch left %d phones", len(ps))
	}
	s.Close()

	s, _ = Open(path, key)
	p, err := s.Phone(ctx, ids[1])
	if err != nil || p.Password != "pw2" || !p.NAT || p.Codecs[0] != "alaw" {
		t.Fatalf("%+v %v", p, err)
	}
	if err := s.DeleteServer(ctx, srv); !errors.Is(err, ErrInUse) {
		t.Fatalf("want in use, got %v", err)
	}
	other, _, _ := secret.Load("a different secret key!!", "")
	s2, _ := Open(path, other)
	if _, err := s2.Phones(ctx); !errors.Is(err, secret.ErrWrongKey) {
		t.Fatalf("want wrong key, got %v", err)
	}
}
