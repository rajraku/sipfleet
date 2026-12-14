// Command sipfleet runs a bank of SIP phones with a web grid to watch,
// listen to and talk through them.
//
//	sipfleet [serve]      run the service (default)
//	sipfleet healthcheck  exit 0 if the service answers (for Docker)
//	sipfleet version      print the version
//
// Settings come from SIPFLEET_* environment variables and a .env file in
// the working directory. Only SIPFLEET_ADMIN_PASSWORD is needed, and only
// on first start.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/emiago/diago/media"

	"github.com/rajraku/sipfleet/internal/api"
	"github.com/rajraku/sipfleet/internal/auth"
	"github.com/rajraku/sipfleet/internal/bank"
	"github.com/rajraku/sipfleet/internal/config"
	"github.com/rajraku/sipfleet/internal/lab"
	"github.com/rajraku/sipfleet/internal/secret"
	"github.com/rajraku/sipfleet/internal/store"
	"github.com/rajraku/sipfleet/internal/tlsutil"
	"github.com/rajraku/sipfleet/web"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "healthcheck":
		err = healthcheck(args)
	case "version":
		fmt.Println("sipfleet", version)
	default:
		err = fmt.Errorf("unknown command %q (try serve, healthcheck or version)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sipfleet:", err)
		os.Exit(1)
	}
}

func loadConfig(name string, args []string) (config.Config, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	envFile := fs.String("env-file", ".env", "file of SIPFLEET_* settings to load if present")
	_ = fs.Parse(args)
	if err := config.LoadDotEnv(*envFile); err != nil {
		return config.Config{}, err
	}
	return config.Load()
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	_ = l.UnmarshalText([]byte(level))
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l}))
}

func serve(args []string) error {
	cfg, err := loadConfig("serve", args)
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)
	// The SIP and media libraries log every packet at debug level.
	libLog := log
	if cfg.LogLevel == "debug" {
		libLog = newLogger("info")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data folder: %w", err)
	}
	keyPath := filepath.Join(cfg.DataDir, "secret.key")
	key, src, err := secret.Load(cfg.SecretKey, keyPath)
	if err != nil {
		return err
	}
	if src == secret.GeneratedFile {
		log.Info("made a new secret key; back it up with the database", "path", keyPath)
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "sipfleet.db"), key)
	if err != nil {
		return err
	}
	defer st.Close()

	made, err := auth.Bootstrap(ctx, st, cfg.AdminPassword)
	if err != nil {
		return err
	}
	if made {
		log.Info("created user admin from SIPFLEET_ADMIN_PASSWORD; you'll choose a new password at first sign-in")
	} else if n, _ := st.UserCount(ctx); n == 0 {
		log.Warn("no users yet: set SIPFLEET_ADMIN_PASSWORD (8 characters or more) and restart to create user admin")
	}

	media.RTPPortStart, media.RTPPortEnd = cfg.RTPStart, cfg.RTPEnd

	var a *api.Server
	b, err := bank.New(bank.Config{Host: cfg.SIPHost, Port: cfg.SIPPort, UserAgent: "SipFleet/" + version, Logger: libLog,
		OnChange: func(id int64) {
			if a != nil {
				a.Changed(id)
			}
		}})
	if err != nil {
		return err
	}
	var l *lab.Lab
	if cfg.Lab {
		if l, err = lab.New(cfg.SIPHost, cfg.LabPort, b.Password, libLog); err != nil {
			return err
		}
		if err := l.Start(ctx); err != nil {
			return fmt.Errorf("start Lab server on %s: %w", l.Addr(), err)
		}
		log.Info("Lab server ready", "addr", l.Addr(), "lines", "600 echo, 601 tone, 602 tune, 603 DTMF echo, 800 room, 486 busy")
	}
	if err := seed(ctx, st, cfg, log); err != nil {
		return err
	}
	if err := b.Start(ctx); err != nil {
		return err
	}
	log.Info("phones share one SIP port", "addr", b.Addr(), "rtp", fmt.Sprintf("%d-%d", cfg.RTPStart, cfg.RTPEnd))

	var tlsConf *tls.Config
	switch cfg.TLS {
	case "off", "":
	case "auto":
		cert, fresh, err := tlsutil.SelfSigned(cfg.DataDir)
		if err != nil {
			return fmt.Errorf("self-signed certificate: %w", err)
		}
		if fresh {
			log.Info("made a self-signed certificate; your browser will ask you to accept it once", "dir", cfg.DataDir)
		}
		tlsConf = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	default:
		certFile, keyFile, ok := strings.Cut(cfg.TLS, ",")
		if !ok {
			return errors.New(`SIPFLEET_TLS must be off, auto, or "cert.pem,key.pem"`)
		}
		cert, err := tls.LoadX509KeyPair(strings.TrimSpace(certFile), strings.TrimSpace(keyFile))
		if err != nil {
			return fmt.Errorf("load TLS certificate: %w", err)
		}
		tlsConf = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	a = api.New(api.Options{Store: st, Bank: b, Lab: l, Sessions: auth.NewSessions(), Logger: log, Version: version,
		UI: web.Dist(), Secure: tlsConf != nil, DevOrigins: cfg.DevOrigins})
	go a.Run(ctx)
	if err := a.LoadPhones(ctx); err != nil {
		return err
	}

	srv := &http.Server{Addr: cfg.Listen, Handler: a, ReadHeaderTimeout: 10 * time.Second, TLSConfig: tlsConf}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	scheme := "http"
	if tlsConf != nil {
		scheme = "https"
	}
	if tlsConf == nil && !isLoopback(cfg.Listen) {
		log.Warn("serving a non-local address without HTTPS: browsers will block the mic for push-to-talk; set SIPFLEET_TLS=auto (see docs/https.md)")
	}
	log.Info("SipFleet ready", "url", scheme+"://"+cfg.Listen, "version", version)
	if tlsConf != nil {
		err = srv.ListenAndServeTLS("", "")
	} else {
		err = srv.ListenAndServe()
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("stopping: hanging up and unregistering phones")
	sctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	b.Stop(sctx)
	return nil
}

// seed makes the Lab server and four Lab phones on first start, and keeps
// the Lab server's address in step with the settings.
func seed(ctx context.Context, st *store.Store, cfg config.Config, log *slog.Logger) error {
	servers, err := st.Servers(ctx)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if s.Kind == store.KindLab && (s.Host != cfg.SIPHost || s.Port != cfg.LabPort) {
			s.Host, s.Port = cfg.SIPHost, cfg.LabPort
			if _, err := st.SaveServer(ctx, s); err != nil {
				return err
			}
		}
	}
	if st.Setting(ctx, "seeded", "") != "" || len(servers) > 0 || !cfg.Lab {
		return nil
	}
	id, err := st.SaveServer(ctx, store.Server{Name: "Lab", Kind: store.KindLab, Host: cfg.SIPHost, Port: cfg.LabPort, Transport: "udp"})
	if err != nil {
		return err
	}
	var ps []store.Phone
	for _, u := range []string{"2001", "2002", "2003", "2004"} {
		ps = append(ps, store.Phone{ServerID: id, Username: u, Password: api.GeneratePassword(), DisplayName: "Phone " + u,
			Codecs: []string{"ulaw", "alaw"}, DTMF: "rfc4733", Transport: "udp", Expiry: 300, Context: "from-sipfleet", Enabled: true})
	}
	if _, err := st.AddPhones(ctx, ps); err != nil {
		return err
	}
	log.Info("first start: added the Lab server and phones 2001 to 2004")
	return st.SetSetting(ctx, "seeded", time.Now().UTC().Format(time.RFC3339))
}

// healthcheck asks the running service for /api/v1/health.
func healthcheck(args []string) error {
	cfg, err := loadConfig("healthcheck", args)
	if err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(cfg.Listen)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	client := &http.Client{Timeout: 3 * time.Second}
	if cfg.TLS != "off" && cfg.TLS != "" {
		scheme = "https"
		// Only checks that it answers; the certificate may be self-signed.
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
	}
	res, err := client.Get(scheme + "://" + net.JoinHostPort(host, port) + "/api/v1/health")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health check answered %s", res.Status)
	}
	return nil
}

func isLoopback(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
