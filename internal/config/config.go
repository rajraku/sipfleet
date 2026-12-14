// Package config reads SipFleet's settings from the environment (and an
// optional .env file). Only SIPFLEET_ADMIN_PASSWORD is needed, and only on
// first start; everything else has a default.
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// Config is every setting SipFleet reads at start.
type Config struct {
	AdminPassword string   // first start only: the password of user "admin"
	Listen        string   // web UI and API, host:port
	DataDir       string   // database, secret key, TLS certificate
	SIPHost       string   // IP the phones' shared SIP port binds to
	SIPPort       int      // the phones' shared SIP port
	Lab           bool     // run the built-in Lab server
	LabPort       int      // the built-in Lab server's port
	DevOrigins    []string // extra WebSocket origins, for the Vite dev server only
	RTPStart      int      // RTP port range for calls
	RTPEnd        int
	TLS           string // "off", "auto" (self-signed) or "cert.pem,key.pem"
	SecretKey     string // optional; otherwise a key file in DataDir
	LogLevel      string // debug, info, warn, error
}

// Load reads the environment. It does not read .env: call LoadDotEnv first.
func Load() (Config, error) {
	c := Config{
		AdminPassword: os.Getenv("SIPFLEET_ADMIN_PASSWORD"),
		Listen:        env("SIPFLEET_LISTEN", "127.0.0.1:8080"),
		DataDir:       env("SIPFLEET_DATA_DIR", "./data"),
		SIPHost:       env("SIPFLEET_SIP_HOST", "127.0.0.1"),
		TLS:           strings.ToLower(env("SIPFLEET_TLS", "off")),
		SecretKey:     os.Getenv("SIPFLEET_SECRET_KEY"),
		LogLevel:      strings.ToLower(env("SIPFLEET_LOG_LEVEL", "info")),
	}
	switch strings.ToLower(env("SIPFLEET_LAB", "on")) {
	case "on", "true", "1", "yes":
		c.Lab = true
	case "off", "false", "0", "no":
	default:
		return c, fmt.Errorf("SIPFLEET_LAB must be on or off")
	}
	if v := os.Getenv("SIPFLEET_DEV_ORIGINS"); v != "" {
		for _, o := range strings.Split(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				c.DevOrigins = append(c.DevOrigins, o)
			}
		}
	}
	var err error
	if c.SIPPort, err = port("SIPFLEET_SIP_PORT", 5080); err != nil {
		return c, err
	}
	if c.LabPort, err = port("SIPFLEET_LAB_PORT", 5070); err != nil {
		return c, err
	}
	if c.SIPPort == c.LabPort {
		return c, fmt.Errorf("SIPFLEET_SIP_PORT and SIPFLEET_LAB_PORT must differ (both %d)", c.SIPPort)
	}
	r := env("SIPFLEET_RTP_PORTS", "10000-10999")
	a, b, ok := strings.Cut(r, "-")
	c.RTPStart, _ = strconv.Atoi(strings.TrimSpace(a))
	c.RTPEnd, _ = strconv.Atoi(strings.TrimSpace(b))
	if !ok || c.RTPStart < 1024 || c.RTPEnd > 65535 || c.RTPEnd-c.RTPStart < 10 {
		return c, fmt.Errorf("SIPFLEET_RTP_PORTS must look like 10000-10999, got %q", r)
	}
	if ip := net.ParseIP(c.SIPHost); ip == nil || ip.IsUnspecified() {
		return c, fmt.Errorf("SIPFLEET_SIP_HOST must be this machine's IP address (such as 127.0.0.1 or 192.168.1.20), not %q", c.SIPHost)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return c, fmt.Errorf("SIPFLEET_LISTEN must be host:port, got %q", c.Listen)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return c, fmt.Errorf("SIPFLEET_LOG_LEVEL must be debug, info, warn or error")
	}
	return c, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func port(key string, def int) (int, error) {
	v := env(key, strconv.Itoa(def))
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%s must be a port number, got %q", key, v)
	}
	return n, nil
}
