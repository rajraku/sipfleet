package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rajraku/sipfleet/internal/bank"
	"github.com/rajraku/sipfleet/internal/pjsip"
	"github.com/rajraku/sipfleet/internal/siplog"
	"github.com/rajraku/sipfleet/internal/store"
)

// MaxPhones is the most phones one SipFleet holds in v0.1.
const MaxPhones = 1000

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,64}$`)

// GeneratePassword returns a random 20-character password.
func GeneratePassword() string {
	const chars = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 20)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[n.Int64()]
	}
	return string(b)
}

func (s *Server) target(srv store.Server) bank.Target {
	return bank.Target{Host: srv.Host, Port: srv.Port, Domain: srv.Domain}
}

func (s *Server) bankConfig(p store.Phone, srv store.Server) bank.PhoneConfig {
	return bank.PhoneConfig{
		ID: p.ID, ServerID: p.ServerID, Username: p.Username, Password: p.Password, DisplayName: p.DisplayName,
		Codecs: p.Codecs, DTMF: p.DTMF, Transport: p.Transport, Expiry: p.Expiry, NAT: p.NAT,
		Context: p.Context, AutoAnswer: p.AutoAnswer, Enabled: p.Enabled, Target: s.target(srv),
	}
}

// apply puts a saved phone into the bank and starts or stops registering
// to match its Enabled setting.
func (s *Server) apply(p store.Phone, srv store.Server) error {
	ph, err := s.o.Bank.Put(s.bankConfig(p, srv))
	if err != nil {
		return err
	}
	if p.Enabled {
		ph.StartRegister()
	} else {
		ph.StopRegister()
	}
	return nil
}

// LoadPhones puts every saved phone into the bank. Enabled phones start
// registering.
func (s *Server) LoadPhones(ctx context.Context) error {
	servers, err := s.serverMap(ctx)
	if err != nil {
		return err
	}
	ps, err := s.o.Store.Phones(ctx)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if err := s.apply(p, servers[p.ServerID]); err != nil {
			s.log.Warn("phone not loaded", "username", p.Username, "err", err)
		}
	}
	return nil
}

func (s *Server) serverMap(ctx context.Context) (map[int64]store.Server, error) {
	list, err := s.o.Store.Servers(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[int64]store.Server, len(list))
	for _, v := range list {
		m[v.ID] = v
	}
	return m, nil
}

// ---- state ----

type phoneView struct {
	store.Phone
	Status bank.Status `json:"status"`
	Log    int         `json:"log_entries"`
}

func (s *Server) view(p store.Phone) phoneView {
	v := phoneView{Phone: p, Status: bank.Status{ID: p.ID, Reg: bank.RegOff, Call: bank.CallStatus{State: bank.CallIdle}}}
	if ph := s.o.Bank.Phone(p.ID); ph != nil {
		v.Status = ph.Status()
	}
	v.Log = s.o.Bank.Log.Count(p.ID)
	return v
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	servers, err := s.o.Store.Servers(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	ps, err := s.o.Store.Phones(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	views := make([]phoneView, 0, len(ps))
	for _, p := range ps {
		views = append(views, s.view(p))
	}
	out := map[string]any{
		"version": s.o.Version,
		"sip":     s.o.Bank.Addr(),
		"servers": servers,
		"phones":  views,
		"max":     MaxPhones,
		"user":    current(r).user.Username,
	}
	if s.o.Lab != nil {
		out["lab"] = s.o.Lab.Addr()
	}
	reply(w, http.StatusOK, out)
}

// ---- servers ----

func (s *Server) listServers(w http.ResponseWriter, r *http.Request) {
	list, err := s.o.Store.Servers(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	reply(w, http.StatusOK, list)
}

func (s *Server) saveServer(w http.ResponseWriter, r *http.Request) {
	var in store.Server
	if !decode(w, r, &in) {
		return
	}
	in.ID = 0
	if r.PathValue("id") != "" {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		old, err := s.o.Store.Server(r.Context(), id)
		if err != nil {
			fail(w, http.StatusNotFound, "no such server")
			return
		}
		in.ID = id
		if old.Kind == store.KindLab {
			// The Lab's address comes from SipFleet's own settings.
			in.Kind, in.Host, in.Port, in.Domain = old.Kind, old.Host, old.Port, old.Domain
		}
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Host = strings.TrimSpace(in.Host)
	if in.Kind == "" {
		in.Kind = store.KindSIP
	}
	if in.ID == 0 && in.Kind != store.KindSIP {
		fail(w, http.StatusBadRequest, "only SIP servers can be added; the Lab server is built in")
		return
	}
	if in.Transport == "" {
		in.Transport = "udp"
	}
	switch {
	case in.Name == "" || len(in.Name) > 64:
		fail(w, http.StatusBadRequest, "give the server a name of up to 64 characters")
		return
	case in.Host == "" || strings.ContainsAny(in.Host, " /@:;<>\""):
		fail(w, http.StatusBadRequest, "host must be an IP address or a host name, such as 192.168.1.10 or pbx.example.com")
		return
	case in.Port < 1 || in.Port > 65535:
		fail(w, http.StatusBadRequest, "port must be 1 to 65535 (SIP is usually 5060)")
		return
	case in.Transport != "udp":
		fail(w, http.StatusBadRequest, "v0.1 supports UDP only; TCP and TLS are planned")
		return
	}
	id, err := s.o.Store.SaveServer(r.Context(), in)
	if errors.Is(err, store.ErrDuplicate) {
		fail(w, http.StatusConflict, "another server already has this name")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	in.ID = id
	// Phones on this server register again at the new address.
	if ps, err := s.o.Store.Phones(r.Context()); err == nil {
		for _, p := range ps {
			if p.ServerID == id {
				_ = s.apply(p, in)
			}
		}
	}
	s.hub.reload()
	reply(w, http.StatusOK, in)
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	srv, err := s.o.Store.Server(r.Context(), id)
	if err != nil {
		fail(w, http.StatusNotFound, "no such server")
		return
	}
	if srv.Kind == store.KindLab {
		fail(w, http.StatusBadRequest, "the Lab server is built in and can't be deleted")
		return
	}
	if err := s.o.Store.DeleteServer(r.Context(), id); errors.Is(err, store.ErrInUse) {
		fail(w, http.StatusConflict, "delete or move this server's phones first")
		return
	} else if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.reload()
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- phones ----

type phoneInput struct {
	ServerID    int64    `json:"server_id"`
	Username    string   `json:"username"`
	Count       int      `json:"count"`
	Password    string   `json:"password"`
	DisplayName string   `json:"display_name"`
	Codecs      []string `json:"codecs"`
	DTMF        string   `json:"dtmf"`
	Transport   string   `json:"transport"`
	Expiry      int      `json:"expiry"`
	NAT         bool     `json:"nat"`
	Context     string   `json:"context"`
	AutoAnswer  bool     `json:"auto_answer"`
	Enabled     *bool    `json:"enabled"`
}

func (in *phoneInput) check() string {
	if len(in.Codecs) == 0 {
		in.Codecs = []string{"ulaw", "alaw"}
	}
	seen := map[string]bool{}
	for _, c := range in.Codecs {
		if c != "ulaw" && c != "alaw" {
			return "codecs can be ulaw and alaw in v0.1"
		}
		if seen[c] {
			return "list each codec once"
		}
		seen[c] = true
	}
	if in.DTMF == "" {
		in.DTMF = "rfc4733"
	}
	if in.DTMF != "rfc4733" {
		return "DTMF is RFC 4733 in v0.1"
	}
	if in.Transport == "" {
		in.Transport = "udp"
	}
	if in.Transport != "udp" {
		return "v0.1 supports UDP only; TCP and TLS are planned"
	}
	if in.Expiry == 0 {
		in.Expiry = 300
	}
	if in.Expiry < 60 || in.Expiry > 86400 {
		return "register expiry must be 60 to 86400 seconds"
	}
	in.Context = strings.TrimSpace(in.Context)
	if in.Context == "" {
		in.Context = pjsip.DefaultContext
	}
	if !usernameRe.MatchString(in.Context) {
		return "the dialplan context can use letters, digits and - _ . + only"
	}
	if len(in.DisplayName) > 64 || strings.ContainsAny(in.DisplayName, "\"<>\r\n") {
		return "the display name can be up to 64 characters, without quotes or < >"
	}
	if len(in.Password) > 128 || strings.ContainsAny(in.Password, "\r\n") {
		return "the password can be up to 128 characters on one line"
	}
	return ""
}

type created struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Password string `json:"password"` // shown once, at creation
}

func (s *Server) createPhones(w http.ResponseWriter, r *http.Request) {
	var in phoneInput
	if !decode(w, r, &in) {
		return
	}
	if msg := in.check(); msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	srv, err := s.o.Store.Server(r.Context(), in.ServerID)
	if err != nil {
		fail(w, http.StatusBadRequest, "pick a server")
		return
	}
	if srv.Kind == store.KindLab && s.o.Lab == nil {
		fail(w, http.StatusBadRequest, "Lab mode is off")
		return
	}
	if in.Count == 0 {
		in.Count = 1
	}
	existing, err := s.o.Store.Phones(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if in.Count < 1 || len(existing)+in.Count > MaxPhones {
		fail(w, http.StatusBadRequest, fmt.Sprintf("SipFleet holds up to %d phones; %d exist now", MaxPhones, len(existing)))
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernameRe.MatchString(in.Username) {
		fail(w, http.StatusBadRequest, "the username can use letters, digits and - _ . + only, such as 2001")
		return
	}
	names := []string{in.Username}
	if in.Count > 1 {
		start, err := strconv.Atoi(in.Username)
		if err != nil || start < 0 {
			fail(w, http.StatusBadRequest, "to create several phones, start from a number such as 2001")
			return
		}
		names = names[:0]
		width := len(in.Username)
		for i := 0; i < in.Count; i++ {
			names = append(names, fmt.Sprintf("%0*d", width, start+i))
		}
	}
	enabled := in.Enabled == nil || *in.Enabled
	ps := make([]store.Phone, 0, len(names))
	for _, n := range names {
		pw := in.Password
		if pw == "" {
			pw = GeneratePassword()
		}
		dn := in.DisplayName
		if dn == "" {
			dn = "Phone " + n
		} else if in.Count > 1 {
			dn = dn + " " + n
		}
		ps = append(ps, store.Phone{ServerID: srv.ID, Username: n, Password: pw, DisplayName: dn, Codecs: in.Codecs,
			DTMF: in.DTMF, Transport: in.Transport, Expiry: in.Expiry, NAT: in.NAT, Context: in.Context,
			AutoAnswer: in.AutoAnswer, Enabled: enabled})
	}
	ids, err := s.o.Store.AddPhones(r.Context(), ps)
	if errors.Is(err, store.ErrDuplicate) {
		fail(w, http.StatusConflict, strings.Replace(err.Error(), ": already exists", " is already used by another phone", 1))
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]created, 0, len(ids))
	for i, id := range ids {
		ps[i].ID = id
		if err := s.apply(ps[i], srv); err != nil {
			s.log.Warn("phone not started", "username", ps[i].Username, "err", err)
		}
		out = append(out, created{ID: id, Username: ps[i].Username, Password: ps[i].Password})
	}
	s.hub.reload()
	reply(w, http.StatusCreated, out)
}

func (s *Server) updatePhone(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	old, err := s.o.Store.Phone(r.Context(), id)
	if err != nil {
		fail(w, http.StatusNotFound, "no such phone")
		return
	}
	var in phoneInput
	if !decode(w, r, &in) {
		return
	}
	if msg := in.check(); msg != "" {
		fail(w, http.StatusBadRequest, msg)
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernameRe.MatchString(in.Username) {
		fail(w, http.StatusBadRequest, "the username can use letters, digits and - _ . + only, such as 2001")
		return
	}
	if in.ServerID == 0 {
		in.ServerID = old.ServerID
	}
	srv, err := s.o.Store.Server(r.Context(), in.ServerID)
	if err != nil {
		fail(w, http.StatusBadRequest, "pick a server")
		return
	}
	p := store.Phone{ID: id, ServerID: srv.ID, Username: in.Username, Password: in.Password, DisplayName: in.DisplayName,
		Codecs: in.Codecs, DTMF: in.DTMF, Transport: in.Transport, Expiry: in.Expiry, NAT: in.NAT, Context: in.Context,
		AutoAnswer: in.AutoAnswer, Enabled: old.Enabled}
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
	if p.Password == "" {
		p.Password = old.Password // empty means keep
	}
	if p.DisplayName == "" {
		p.DisplayName = "Phone " + p.Username
	}
	if _, err := s.o.Store.SavePhone(r.Context(), p); errors.Is(err, store.ErrDuplicate) {
		fail(w, http.StatusConflict, "another phone already uses this username")
		return
	} else if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.apply(p, srv); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	s.hub.reload()
	reply(w, http.StatusOK, s.view(p))
}

func (s *Server) deletePhone(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.o.Store.DeletePhone(r.Context(), id); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.o.Bank.Remove(id)
	s.hub.reload()
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) phone(w http.ResponseWriter, r *http.Request) (*bank.Phone, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return nil, false
	}
	p := s.o.Bank.Phone(id)
	if p == nil {
		fail(w, http.StatusNotFound, "no such phone")
		return nil, false
	}
	return p, true
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		On bool `json:"on"`
	}
	if !decode(w, r, &in) {
		return
	}
	p, err := s.o.Store.Phone(r.Context(), id)
	if err != nil {
		fail(w, http.StatusNotFound, "no such phone")
		return
	}
	srv, err := s.o.Store.Server(r.Context(), p.ServerID)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	p.Enabled = in.On
	if _, err := s.o.Store.SavePhone(r.Context(), p); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.apply(p, srv); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	reply(w, http.StatusOK, s.view(p))
}

func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	p, ok := s.phone(w, r)
	if !ok {
		return
	}
	var in struct {
		Target string `json:"target"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := p.Dial(in.Target); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	reply(w, http.StatusOK, p.Status())
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	p, ok := s.phone(w, r)
	if !ok {
		return
	}
	if err := p.Answer(); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	reply(w, http.StatusOK, p.Status())
}

func (s *Server) hangup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.phone(w, r)
	if !ok {
		return
	}
	p.Hangup()
	reply(w, http.StatusOK, p.Status())
}

func (s *Server) dtmf(w http.ResponseWriter, r *http.Request) {
	p, ok := s.phone(w, r)
	if !ok {
		return
	}
	var in struct {
		Digits string `json:"digits"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Digits) == 0 || len(in.Digits) > 32 {
		fail(w, http.StatusBadRequest, "send 1 to 32 digits")
		return
	}
	if err := p.SendDTMF(in.Digits); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- pjsip.conf ----

func toPjsip(p store.Phone, reveal bool) pjsip.Phone {
	pw := pjsip.Mask
	if reveal {
		pw = p.Password
	}
	return pjsip.Phone{Username: p.Username, Password: pw, DisplayName: p.DisplayName, Codecs: p.Codecs,
		DTMF: p.DTMF, Transport: p.Transport, Expiry: p.Expiry, NAT: p.NAT, Context: p.Context}
}

func (s *Server) phonePjsip(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := s.o.Store.Phone(r.Context(), id)
	if err != nil {
		fail(w, http.StatusNotFound, "no such phone")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = pjsip.Write(w, toPjsip(p, r.URL.Query().Get("reveal") == "1"))
}

func (s *Server) allPjsip(w http.ResponseWriter, r *http.Request) {
	ps, err := s.o.Store.Phones(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	reveal := r.URL.Query().Get("reveal") == "1"
	var sel map[int64]bool
	if sv := r.URL.Query().Get("server"); sv != "" {
		sid, _ := strconv.ParseInt(sv, 10, 64)
		sel = map[int64]bool{sid: true}
	}
	list := make([]pjsip.Phone, 0, len(ps))
	for _, p := range ps {
		if sel == nil || sel[p.ServerID] {
			list = append(list, toPjsip(p, reveal))
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="pjsip_sipfleet.conf"`)
	_ = pjsip.WriteAll(w, list, time.Now())
}

// ---- logs ----

func (s *Server) writeLog(w http.ResponseWriter, r *http.Request, es []siplog.Entry, name string) {
	switch r.URL.Query().Get("format") {
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.txt"`)
		_ = siplog.WriteText(w, es)
	case "jsonl":
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.jsonl"`)
		_ = siplog.WriteJSONL(w, es)
	default:
		if es == nil {
			es = []siplog.Entry{}
		}
		reply(w, http.StatusOK, es)
	}
}

func (s *Server) phoneLog(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	es := s.o.Bank.Log.Phone(id)
	if after, err := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64); err == nil {
		i := 0
		for i < len(es) && es[i].Seq <= after {
			i++
		}
		es = es[i:]
	}
	name := "sipfleet-phone-" + strconv.FormatInt(id, 10)
	if p, err := s.o.Store.Phone(r.Context(), id); err == nil {
		name = "sipfleet-" + p.Username
	}
	s.writeLog(w, r, es, name)
}

func (s *Server) clearLog(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.o.Bank.Log.Clear(id)
	s.hub.changed(id)
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) bankLog(w http.ResponseWriter, r *http.Request) {
	s.writeLog(w, r, s.o.Bank.Log.All(), "sipfleet-all")
}

// silence an unused import when net is only used by clientIP in server.go
var _ = net.ParseIP
