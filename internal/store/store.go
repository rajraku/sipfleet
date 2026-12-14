// Package store keeps SipFleet's users, servers and phones in SQLite.
// Phone passwords are encrypted with the secret key before they are saved.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rajraku/sipfleet/internal/secret"
	_ "modernc.org/sqlite" // pure Go driver, no cgo
)

// Server kinds.
const (
	KindLab = "lab" // the built-in Lab server
	KindSIP = "sip" // Asterisk or any other SIP server
)

// Server is where phones register.
type Server struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Domain    string `json:"domain"`    // AOR domain; Host when empty
	Transport string `json:"transport"` // "udp" in v0.1
}

// Phone is a saved phone. Password is plain text in memory only.
type Phone struct {
	ID          int64    `json:"id"`
	ServerID    int64    `json:"server_id"`
	Username    string   `json:"username"`
	Password    string   `json:"-"`
	DisplayName string   `json:"display_name"`
	Codecs      []string `json:"codecs"`
	DTMF        string   `json:"dtmf"`
	Transport   string   `json:"transport"`
	Expiry      int      `json:"expiry"`
	NAT         bool     `json:"nat"`
	Context     string   `json:"context"`
	AutoAnswer  bool     `json:"auto_answer"`
	Enabled     bool     `json:"enabled"`
}

// User is someone who can sign in.
type User struct {
	ID         int64
	Username   string
	Hash       string
	MustChange bool
	CreatedAt  time.Time
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrDuplicate is returned when a unique name is already used.
var ErrDuplicate = errors.New("already exists")

// Store is the database.
type Store struct {
	db  *sql.DB
	key secret.Key
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY,
	username TEXT NOT NULL UNIQUE,
	hash TEXT NOT NULL,
	must_change INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS servers (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL,
	host TEXT NOT NULL,
	port INTEGER NOT NULL,
	domain TEXT NOT NULL DEFAULT '',
	transport TEXT NOT NULL DEFAULT 'udp'
);
CREATE TABLE IF NOT EXISTS phones (
	id INTEGER PRIMARY KEY,
	server_id INTEGER NOT NULL REFERENCES servers(id),
	username TEXT NOT NULL UNIQUE,
	password BLOB NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	codecs TEXT NOT NULL DEFAULT 'ulaw,alaw',
	dtmf TEXT NOT NULL DEFAULT 'rfc4733',
	transport TEXT NOT NULL DEFAULT 'udp',
	expiry INTEGER NOT NULL DEFAULT 300,
	nat INTEGER NOT NULL DEFAULT 0,
	context TEXT NOT NULL DEFAULT 'from-sipfleet',
	auto_answer INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Open opens (or creates) the database at path.
func Open(path string, key secret.Key) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create tables: %w", err)
	}
	return &Store{db: db, key: key}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func dup(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrDuplicate
	}
	return err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- users ----

// UserCount is how many users exist.
func (s *Store) UserCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// AddUser saves a new user.
func (s *Store) AddUser(ctx context.Context, u User) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO users(username, hash, must_change, created_at) VALUES(?,?,?,?)`,
		u.Username, u.Hash, b2i(u.MustChange), time.Now().Unix())
	if err != nil {
		return 0, dup(err)
	}
	return r.LastInsertId()
}

// UserByName finds a user.
func (s *Store) UserByName(ctx context.Context, name string) (User, error) {
	return s.user(ctx, `username = ?`, name)
}

// UserByID finds a user.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return s.user(ctx, `id = ?`, id)
}

func (s *Store) user(ctx context.Context, where string, arg any) (User, error) {
	var u User
	var mc int
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT id, username, hash, must_change, created_at FROM users WHERE `+where, arg).
		Scan(&u.ID, &u.Username, &u.Hash, &mc, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	u.MustChange, u.CreatedAt = mc == 1, time.Unix(at, 0)
	return u, err
}

// SetPassword replaces a user's password hash and clears must-change.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET hash = ?, must_change = 0 WHERE id = ?`, hash, id)
	return err
}

// ---- servers ----

// Servers lists every server.
func (s *Store) Servers(ctx context.Context) ([]Server, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, kind, host, port, domain, transport FROM servers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Server
	for rows.Next() {
		var v Server
		if err := rows.Scan(&v.ID, &v.Name, &v.Kind, &v.Host, &v.Port, &v.Domain, &v.Transport); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Server finds one server.
func (s *Store) Server(ctx context.Context, id int64) (Server, error) {
	var v Server
	err := s.db.QueryRowContext(ctx, `SELECT id, name, kind, host, port, domain, transport FROM servers WHERE id = ?`, id).
		Scan(&v.ID, &v.Name, &v.Kind, &v.Host, &v.Port, &v.Domain, &v.Transport)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// SaveServer adds a server (ID 0) or updates one.
func (s *Store) SaveServer(ctx context.Context, v Server) (int64, error) {
	if v.Transport == "" {
		v.Transport = "udp"
	}
	if v.ID == 0 {
		r, err := s.db.ExecContext(ctx, `INSERT INTO servers(name, kind, host, port, domain, transport) VALUES(?,?,?,?,?,?)`,
			v.Name, v.Kind, v.Host, v.Port, v.Domain, v.Transport)
		if err != nil {
			return 0, dup(err)
		}
		return r.LastInsertId()
	}
	r, err := s.db.ExecContext(ctx, `UPDATE servers SET name=?, kind=?, host=?, port=?, domain=?, transport=? WHERE id=?`,
		v.Name, v.Kind, v.Host, v.Port, v.Domain, v.Transport, v.ID)
	if err != nil {
		return 0, dup(err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return v.ID, nil
}

// ErrInUse means a server still has phones.
var ErrInUse = errors.New("this server still has phones")

// DeleteServer removes a server with no phones.
func (s *Store) DeleteServer(ctx context.Context, id int64) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM phones WHERE server_id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrInUse
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id)
	return err
}

// ---- phones ----

const phoneCols = `id, server_id, username, password, display_name, codecs, dtmf, transport, expiry, nat, context, auto_answer, enabled`

// Phones lists every phone, with passwords decrypted.
func (s *Store) Phones(ctx context.Context) ([]Phone, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+phoneCols+` FROM phones ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Phone
	for rows.Next() {
		p, err := s.scanPhone(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Phone finds one phone.
func (s *Store) Phone(ctx context.Context, id int64) (Phone, error) {
	p, err := s.scanPhone(s.db.QueryRowContext(ctx, `SELECT `+phoneCols+` FROM phones WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

type scanner interface{ Scan(...any) error }

func (s *Store) scanPhone(r scanner) (Phone, error) {
	var p Phone
	var enc []byte
	var codecs string
	var nat, aa, en int
	if err := r.Scan(&p.ID, &p.ServerID, &p.Username, &enc, &p.DisplayName, &codecs, &p.DTMF, &p.Transport, &p.Expiry, &nat, &p.Context, &aa, &en); err != nil {
		return p, err
	}
	pw, err := s.key.Open(enc)
	if err != nil {
		return p, fmt.Errorf("phone %s: %w", p.Username, err)
	}
	p.Password = pw
	p.Codecs = strings.Split(codecs, ",")
	p.NAT, p.AutoAnswer, p.Enabled = nat == 1, aa == 1, en == 1
	return p, nil
}

// SavePhone adds a phone (ID 0) or updates one.
func (s *Store) SavePhone(ctx context.Context, p Phone) (int64, error) {
	return savePhone(ctx, s.db, s.key, p)
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func savePhone(ctx context.Context, db execer, key secret.Key, p Phone) (int64, error) {
	enc, err := key.Seal(p.Password)
	if err != nil {
		return 0, err
	}
	codecs := strings.Join(p.Codecs, ",")
	if p.ID == 0 {
		r, err := db.ExecContext(ctx, `INSERT INTO phones(server_id, username, password, display_name, codecs, dtmf, transport, expiry, nat, context, auto_answer, enabled) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.ServerID, p.Username, enc, p.DisplayName, codecs, p.DTMF, p.Transport, p.Expiry, b2i(p.NAT), p.Context, b2i(p.AutoAnswer), b2i(p.Enabled))
		if err != nil {
			return 0, dup(err)
		}
		return r.LastInsertId()
	}
	r, err := db.ExecContext(ctx, `UPDATE phones SET server_id=?, username=?, password=?, display_name=?, codecs=?, dtmf=?, transport=?, expiry=?, nat=?, context=?, auto_answer=?, enabled=? WHERE id=?`,
		p.ServerID, p.Username, enc, p.DisplayName, codecs, p.DTMF, p.Transport, p.Expiry, b2i(p.NAT), p.Context, b2i(p.AutoAnswer), b2i(p.Enabled), p.ID)
	if err != nil {
		return 0, dup(err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return p.ID, nil
}

// AddPhones saves many new phones in one transaction: all or none.
func (s *Store) AddPhones(ctx context.Context, ps []Phone) ([]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ids := make([]int64, 0, len(ps))
	for _, p := range ps {
		p.ID = 0
		id, err := savePhone(ctx, tx, s.key, p)
		if err != nil {
			if errors.Is(err, ErrDuplicate) {
				return nil, fmt.Errorf("username %s: %w", p.Username, err)
			}
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, tx.Commit()
}

// DeletePhone removes a phone.
func (s *Store) DeletePhone(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM phones WHERE id = ?`, id)
	return err
}

// ---- settings ----

// Setting reads a setting, or def when unset.
func (s *Store) Setting(ctx context.Context, key, def string) string {
	var v string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

// SetSetting writes a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
