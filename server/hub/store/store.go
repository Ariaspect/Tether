// Package store persists the hub's configuration: the machines it drives.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
)

// migrations[i] moves the database from user_version i to i+1.
var migrations = []string{
	`CREATE TABLE nodes (
		id       TEXT PRIMARY KEY,
		title    TEXT NOT NULL,
		ssh_host TEXT NOT NULL,
		added    INTEGER NOT NULL
	);`,
	`CREATE TABLE devices (
		id         TEXT PRIMARY KEY,
		title      TEXT NOT NULL,
		kind       INTEGER NOT NULL,
		-- SubjectPublicKeyInfo DER of a device key; NULL for passkeys.
		public_key BLOB,
		-- go-webauthn Credential as JSON for passkeys; NULL for device keys.
		credential BLOB,
		created    INTEGER NOT NULL,
		last_seen  INTEGER NOT NULL
	);
	CREATE TABLE tokens (
		hash      BLOB PRIMARY KEY,
		device_id TEXT NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
		expires   INTEGER NOT NULL,
		renewed   INTEGER NOT NULL
	);`,
	`CREATE TABLE model_prices (
		model_pattern  TEXT PRIMARY KEY,
		input_pm       REAL NOT NULL,
		output_pm      REAL NOT NULL,
		cache_read_pm  REAL NOT NULL,
		cache_write_pm REAL NOT NULL
	);`,
	// A node in a WSL distribution: of the Windows machine at ssh_host, or
	// of the hub's own when ssh_host is empty.
	`ALTER TABLE nodes ADD COLUMN wsl_distro TEXT NOT NULL DEFAULT '';`,
	// Reverse-enrolled nodes carry their own P-256 public key and connect outbound.
	`ALTER TABLE nodes ADD COLUMN kind TEXT NOT NULL DEFAULT 'ssh';
	ALTER TABLE nodes ADD COLUMN public_key BLOB;
	ALTER TABLE nodes ADD COLUMN key_fingerprint TEXT NOT NULL DEFAULT '';
	ALTER TABLE nodes ADD COLUMN last_seen INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE nodes ADD COLUMN enrolled_by_key_id TEXT NOT NULL DEFAULT '';
	CREATE UNIQUE INDEX idx_nodes_public_key ON nodes (public_key) WHERE public_key IS NOT NULL;`,
	// The roster, settings of one value each such as its root, and when each
	// device was last seen here (decentralization-spec S8.6, S8.7).
	`CREATE TABLE meta (
		key   TEXT PRIMARY KEY,
		value BLOB NOT NULL
	);
	CREATE TABLE roster_statements (
		id        BLOB PRIMARY KEY,
		body      BLOB NOT NULL,
		signer    BLOB NOT NULL,
		signature BLOB NOT NULL
	);
	CREATE TABLE device_seen (
		device_id TEXT PRIMARY KEY,
		last_seen INTEGER NOT NULL
	);`,
	// Devices come from the roster, so tokens no longer reference the
	// devices table, which stays only for the roster's migration.
	`CREATE TABLE tokens_roster (
		hash      BLOB PRIMARY KEY,
		device_id TEXT NOT NULL,
		expires   INTEGER NOT NULL,
		renewed   INTEGER NOT NULL
	);
	INSERT INTO tokens_roster SELECT hash, device_id, expires, renewed FROM tokens;
	DROP TABLE tokens;
	ALTER TABLE tokens_roster RENAME TO tokens;`,
	// Tickets logged out on this entry, kept until they expire
	// (decentralization-spec S10.6).
	`CREATE TABLE ticket_logouts (
		id      BLOB PRIMARY KEY,
		expires INTEGER NOT NULL
	);`,
	`CREATE TABLE password_totp (
		device_id    TEXT PRIMARY KEY,
		username     TEXT NOT NULL UNIQUE,
		password_salt BLOB NOT NULL,
		password_hash BLOB NOT NULL,
		secret       BLOB NOT NULL,
		last_step    INTEGER NOT NULL
	);`,
}

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for ; version < len(migrations); version++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[version]); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

const (
	NodeKindSSH     = "ssh"
	NodeKindReverse = "reverse"
)

// Node is a persisted machine managed by the hub: reached over ssh/WSL or
// connected outbound via reverse enrollment.
type Node struct {
	ID    string
	Title string
	// Kind is NodeKindSSH or NodeKindReverse.
	Kind string
	// SSHHost is the ssh destination; empty for local WSL or reverse nodes.
	SSHHost string
	// WSLDistro is the WSL distribution the node runs in; empty for the
	// machine itself.
	WSLDistro string
	// PublicKey is the SubjectPublicKeyInfo DER of a reverse node's P-256 key.
	PublicKey      []byte
	KeyFingerprint string
	LastSeen       time.Time
	// EnrolledByKey records the join key id for phase-2 unattended enrollment.
	EnrolledByKey string
}

const nodeColumns = `id, title, kind, ssh_host, wsl_distro, public_key, key_fingerprint, last_seen, enrolled_by_key_id`

func scanNode(row interface{ Scan(...any) error }) (Node, error) {
	var n Node
	var lastSeen int64
	err := row.Scan(&n.ID, &n.Title, &n.Kind, &n.SSHHost, &n.WSLDistro, &n.PublicKey, &n.KeyFingerprint, &lastSeen, &n.EnrolledByKey)
	if lastSeen > 0 {
		n.LastSeen = time.UnixMilli(lastSeen)
	}
	return n, err
}

// Nodes returns the nodes in the order they were added.
func (s *Store) Nodes() ([]Node, error) {
	rows, err := s.db.Query(`SELECT ` + nodeColumns + ` FROM nodes ORDER BY added`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Node returns the persisted node with id, or sql.ErrNoRows.
func (s *Store) Node(id string) (Node, error) {
	return scanNode(s.db.QueryRow(`SELECT `+nodeColumns+` FROM nodes WHERE id = ?`, id))
}

// NodeByPublicKey returns the reverse node owning the given SPKI DER public key,
// or sql.ErrNoRows.
func (s *Store) NodeByPublicKey(spki []byte) (Node, error) {
	return scanNode(s.db.QueryRow(`SELECT `+nodeColumns+` FROM nodes WHERE public_key = ?`, spki))
}

// HasNode reports whether a persisted node with id exists.
func (s *Store) HasNode(id string) (bool, error) {
	var exists int
	err := s.db.QueryRow(`SELECT 1 FROM nodes WHERE id = ?`, id).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) AddNode(n Node) error {
	switch n.Kind {
	case NodeKindSSH:
	case NodeKindReverse:
		if len(n.PublicKey) == 0 {
			return fmt.Errorf("reverse node %q requires public_key", n.ID)
		}
	default:
		return fmt.Errorf("invalid node kind %q", n.Kind)
	}
	var pub any
	if len(n.PublicKey) > 0 {
		pub = n.PublicKey
	}
	var lastSeen int64
	if !n.LastSeen.IsZero() {
		lastSeen = n.LastSeen.UnixMilli()
	}
	_, err := s.db.Exec(
		`INSERT INTO nodes (id, title, kind, ssh_host, wsl_distro, public_key, key_fingerprint, last_seen, enrolled_by_key_id, added) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch('subsec') * 1000)`,
		n.ID, n.Title, n.Kind, n.SSHHost, n.WSLDistro, pub, n.KeyFingerprint, lastSeen, n.EnrolledByKey,
	)
	return err
}

// UpdateNodeLastSeen records the last time a node was observed online.
func (s *Store) UpdateNodeLastSeen(id string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE nodes SET last_seen = ? WHERE id = ?`, t.UnixMilli(), id)
	return err
}

func (s *Store) DeleteNode(id string) error {
	_, err := s.db.Exec(`DELETE FROM nodes WHERE id = ?`, id)
	return err
}

// Device is a row of the devices table, which the roster replaced: the
// roster's migration reads it.
type Device struct {
	ID         string
	Title      string
	Kind       int32
	PublicKey  []byte
	Credential []byte
	Created    time.Time
	LastSeen   time.Time
}

const deviceColumns = `id, title, kind, public_key, credential, created, last_seen`

func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var created, lastSeen int64
	err := row.Scan(&d.ID, &d.Title, &d.Kind, &d.PublicKey, &d.Credential, &created, &lastSeen)
	d.Created, d.LastSeen = time.UnixMilli(created), time.UnixMilli(lastSeen)
	return d, err
}

func (s *Store) Devices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceColumns + ` FROM devices ORDER BY created`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SetDeviceSeen records when a device was last seen here.
func (s *Store) SetDeviceSeen(id string, t time.Time) error {
	_, err := s.db.Exec(`INSERT INTO device_seen (device_id, last_seen) VALUES (?, ?) ON CONFLICT (device_id) DO UPDATE SET last_seen = excluded.last_seen`, id, t.UnixMilli())
	return err
}

// DevicesSeen returns when each device seen here was last seen, by id.
func (s *Store) DevicesSeen() (map[string]time.Time, error) {
	rows, err := s.db.Query(`SELECT device_id, last_seen FROM device_seen`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]time.Time)
	for rows.Next() {
		var id string
		var lastSeen int64
		if err := rows.Scan(&id, &lastSeen); err != nil {
			return nil, err
		}
		out[id] = time.UnixMilli(lastSeen)
	}
	return out, rows.Err()
}

// Tokens are the legacy session credential that tickets replace
// (decentralization-spec S10.7). Entries no longer issue them; the next
// version drops the table along with AddToken, Token, RenewToken,
// DeleteToken and DeleteDeviceTokens.

func (s *Store) AddToken(hash []byte, deviceID string, expires time.Time) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(`INSERT INTO tokens (hash, device_id, expires, renewed) VALUES (?, ?, ?, ?)`, hash, deviceID, expires.UnixMilli(), now)
	return err
}

// Token returns the device and expiry of an unexpired token, or sql.ErrNoRows.
func (s *Store) Token(hash []byte) (deviceID string, expires, renewed time.Time, err error) {
	var exp, ren int64
	err = s.db.QueryRow(`SELECT device_id, expires, renewed FROM tokens WHERE hash = ? AND expires > ?`, hash, time.Now().UnixMilli()).
		Scan(&deviceID, &exp, &ren)
	return deviceID, time.UnixMilli(exp), time.UnixMilli(ren), err
}

// RenewToken moves a token's expiry and records the device as seen.
func (s *Store) RenewToken(hash []byte, deviceID string, expires time.Time) error {
	now := time.Now()
	if _, err := s.db.Exec(`UPDATE tokens SET expires = ?, renewed = ? WHERE hash = ?`, expires.UnixMilli(), now.UnixMilli(), hash); err != nil {
		return err
	}
	return s.SetDeviceSeen(deviceID, now)
}

func (s *Store) DeleteToken(hash []byte) error {
	_, err := s.db.Exec(`DELETE FROM tokens WHERE hash = ?`, hash)
	return err
}

// DeleteDeviceTokens deletes every token of a device.
func (s *Store) DeleteDeviceTokens(deviceID string) error {
	_, err := s.db.Exec(`DELETE FROM tokens WHERE device_id = ?`, deviceID)
	return err
}

// AddTicketLogout records that the ticket with id, valid until expires, is
// logged out here.
func (s *Store) AddTicketLogout(id []byte, expires time.Time) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO ticket_logouts (id, expires) VALUES (?, ?)`, id, expires.UnixMilli())
	return err
}

// TicketLoggedOut reports whether the ticket with id is logged out here.
func (s *Store) TicketLoggedOut(id []byte) (bool, error) {
	var out bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ticket_logouts WHERE id = ?)`, id).Scan(&out)
	return out, err
}

// PruneTicketLogouts forgets the logouts of tickets expired by now.
func (s *Store) PruneTicketLogouts(now time.Time) error {
	_, err := s.db.Exec(`DELETE FROM ticket_logouts WHERE expires <= ?`, now.UnixMilli())
	return err
}

// ModelPriceRow is a user-defined per-million-token USD override stored on the hub.
type ModelPriceRow struct {
	ModelPattern         string
	InputPerMillion      float64
	OutputPerMillion     float64
	CacheReadPerMillion  float64
	CacheWritePerMillion float64
}

func (s *Store) CustomPrices() ([]ModelPriceRow, error) {
	rows, err := s.db.Query(`SELECT model_pattern, input_pm, output_pm, cache_read_pm, cache_write_pm FROM model_prices ORDER BY model_pattern`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelPriceRow
	for rows.Next() {
		var r ModelPriceRow
		if err := rows.Scan(&r.ModelPattern, &r.InputPerMillion, &r.OutputPerMillion, &r.CacheReadPerMillion, &r.CacheWritePerMillion); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ReplaceCustomPrices(prices []ModelPriceRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM model_prices`); err != nil {
		return err
	}
	for _, p := range prices {
		if _, err := tx.Exec(
			`INSERT INTO model_prices (model_pattern, input_pm, output_pm, cache_read_pm, cache_write_pm) VALUES (?, ?, ?, ?, ?)`,
			p.ModelPattern, p.InputPerMillion, p.OutputPerMillion, p.CacheReadPerMillion, p.CacheWritePerMillion,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Meta returns the value stored under key, or nil when there is none.
func (s *Store) Meta(key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// SetMeta stores value under key.
func (s *Store) SetMeta(key string, value []byte) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// RosterStatements returns every roster statement stored, as signed.
func (s *Store) RosterStatements() ([]*rosterv1.Signed, error) {
	rows, err := s.db.Query(`SELECT body, signer, signature FROM roster_statements`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*rosterv1.Signed
	for rows.Next() {
		st := &rosterv1.Signed{}
		if err := rows.Scan(&st.Body, &st.Signer, &st.Signature); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// AddRosterStatement stores a roster statement under its ID unless one is
// stored there already.
func (s *Store) AddRosterStatement(id []byte, st *rosterv1.Signed) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO roster_statements (id, body, signer, signature) VALUES (?, ?, ?, ?)`, id, st.Body, st.Signer, st.Signature)
	return err
}
