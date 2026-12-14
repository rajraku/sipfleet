// Package api is SipFleet's HTTP API and WebSocket, and serves the web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rajraku/sipfleet/internal/auth"
	"github.com/rajraku/sipfleet/internal/bank"
	"github.com/rajraku/sipfleet/internal/lab"
	"github.com/rajraku/sipfleet/internal/store"
)

// Options sets up the API.
type Options struct {
	Store    *store.Store
	Bank     *bank.Bank
	Lab      *lab.Lab // nil when Lab mode is off
	Sessions *auth.Sessions
	Logger   *slog.Logger
	Version  string
	UI       fs.FS // the built web UI; nil serves a short notice
	Secure   bool  // served over HTTPS: cookies get the Secure flag
	// DevOrigins lets the Vite dev server (another port) open the
	// WebSocket, such as "localhost:5173". Leave nil in production.
	DevOrigins []string
}

// Server handles every request.
type Server struct {
	o   Options
	log *slog.Logger
	hub *hub
	mux *http.ServeMux
}

// New makes the API. Call Changed from the bank's OnChange hook.
func New(o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	s := &Server{o: o, log: o.Logger, mux: http.NewServeMux()}
	s.hub = newHub(s)
	s.routes()
	return s
}

// Run starts the WebSocket fan-out until ctx ends.
func (s *Server) Run(ctx context.Context) { s.hub.run(ctx) }

// Changed tells browsers a phone's status changed.
func (s *Server) Changed(id int64) { s.hub.changed(id) }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Frame-Options", "DENY")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /api/v1/health", s.health)
	m.HandleFunc("POST /api/v1/auth/login", s.login)
	m.HandleFunc("POST /api/v1/auth/logout", s.logout)
	m.HandleFunc("GET /api/v1/auth/me", s.authed(s.me))
	m.HandleFunc("POST /api/v1/auth/password", s.authed(s.changePassword))

	// Everything below needs a signed-in user who has set their own password.
	a := s.ready
	m.HandleFunc("GET /api/v1/state", a(s.state))
	m.HandleFunc("GET /api/v1/servers", a(s.listServers))
	m.HandleFunc("POST /api/v1/servers", a(s.saveServer))
	m.HandleFunc("PUT /api/v1/servers/{id}", a(s.saveServer))
	m.HandleFunc("DELETE /api/v1/servers/{id}", a(s.deleteServer))
	m.HandleFunc("POST /api/v1/phones", a(s.createPhones))
	m.HandleFunc("PUT /api/v1/phones/{id}", a(s.updatePhone))
	m.HandleFunc("DELETE /api/v1/phones/{id}", a(s.deletePhone))
	m.HandleFunc("POST /api/v1/phones/{id}/register", a(s.register))
	m.HandleFunc("POST /api/v1/phones/{id}/dial", a(s.dial))
	m.HandleFunc("POST /api/v1/phones/{id}/answer", a(s.answer))
	m.HandleFunc("POST /api/v1/phones/{id}/hangup", a(s.hangup))
	m.HandleFunc("POST /api/v1/phones/{id}/dtmf", a(s.dtmf))
	m.HandleFunc("GET /api/v1/phones/{id}/pjsip", a(s.phonePjsip))
	m.HandleFunc("GET /api/v1/phones/{id}/log", a(s.phoneLog))
	m.HandleFunc("DELETE /api/v1/phones/{id}/log", a(s.clearLog))
	m.HandleFunc("GET /api/v1/pjsip", a(s.allPjsip))
	m.HandleFunc("GET /api/v1/log", a(s.bankLog))
	m.HandleFunc("GET /api/v1/ws", a(s.ws))
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "no such API route")
	})
	m.Handle("/", s.ui())
}

// ---- helpers ----

type apiError struct {
	Error string `json:"error"`
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, apiError{Error: msg})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// decode reads a JSON body of at most 1 MB. A JSON content type is
// required, which a cross-site form can't send without a CORS preflight.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		fail(w, http.StatusUnsupportedMediaType, "send JSON with Content-Type: application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "bad JSON: "+err.Error())
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		fail(w, http.StatusBadRequest, "bad id")
		return 0, false
	}
	return id, true
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ---- auth ----

type ctxKey struct{}

type who struct {
	user  store.User
	token string
}

func (s *Server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(auth.CookieName)
		if err != nil {
			fail(w, http.StatusUnauthorized, "sign in first")
			return
		}
		ses, ok := s.o.Sessions.Get(c.Value)
		if !ok {
			fail(w, http.StatusUnauthorized, "your session ended, sign in again")
			return
		}
		u, err := s.o.Store.UserByID(r.Context(), ses.UserID)
		if err != nil {
			fail(w, http.StatusUnauthorized, "sign in again")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, who{u, ses.Token})))
	}
}

func (s *Server) ready(next http.HandlerFunc) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if current(r).user.MustChange {
			fail(w, http.StatusForbidden, "choose a new password first")
			return
		}
		next(w, r)
	})
}

func current(r *http.Request) who { return r.Context().Value(ctxKey{}).(who) }

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, map[string]any{"ok": true, "version": s.o.Version})
}

func (s *Server) setCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: s.o.Secure, MaxAge: maxAge})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	ip := clientIP(r)
	if err := s.o.Sessions.Allow(ip); err != nil {
		fail(w, http.StatusTooManyRequests, err.Error())
		return
	}
	u, err := s.o.Store.UserByName(r.Context(), strings.TrimSpace(in.Username))
	if err != nil || !auth.Verify(in.Password, u.Hash) {
		s.o.Sessions.Failed(ip)
		time.Sleep(300 * time.Millisecond)
		fail(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	ses := s.o.Sessions.New(u.ID)
	s.setCookie(w, ses.Token, int(auth.SessionTTL.Seconds()))
	reply(w, http.StatusOK, map[string]any{"username": u.Username, "must_change": u.MustChange})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.o.Sessions.End(c.Value)
	}
	s.setCookie(w, "", -1)
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	u := current(r).user
	reply(w, http.StatusOK, map[string]any{"username": u.Username, "must_change": u.MustChange})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decode(w, r, &in) {
		return
	}
	c := current(r)
	if !auth.Verify(in.Current, c.user.Hash) {
		fail(w, http.StatusForbidden, "the current password is wrong")
		return
	}
	if len(in.New) < auth.MinPasswordLen {
		fail(w, http.StatusBadRequest, "use at least 8 characters")
		return
	}
	if in.New == in.Current {
		fail(w, http.StatusBadRequest, "choose a password different from the current one")
		return
	}
	h, err := auth.Hash(in.New)
	if err == nil {
		err = s.o.Store.SetPassword(r.Context(), c.user.ID, h)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.o.Sessions.EndUser(c.user.ID, c.token)
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- UI ----

func (s *Server) ui() http.Handler {
	if s.o.UI == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("SipFleet is running, but this binary was built without the web UI. Run \"make web build\".\n"))
		})
	}
	files := http.FileServerFS(s.o.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.o.UI, p); errors.Is(err, fs.ErrNotExist) {
			// Single-page app: unknown paths get index.html.
			r.URL.Path = "/"
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
