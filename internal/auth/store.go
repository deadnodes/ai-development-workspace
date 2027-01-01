package auth

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"releasecontrol/internal/sqlitefile"
)

type loginFlow struct {
	Nonce, Verifier, ReturnTo string
	Expires                   time.Time
	Provider                  string `json:",omitempty"`
}
type session struct {
	PersonID string
	KeyID    string
	Expires  time.Time
	// An older reader sees PersonID without a user row and grants no rights.
	EmergencyMAC string `json:",omitempty"`
}
type agent struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Owner       string     `json:"-"`
	Verifier    string     `json:"-"`
	Products    []string   `json:"products"`
	Permissions []string   `json:"permissions"`
	SignIn      bool       `json:"sign_in,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

// Disk records have their own encoding: never rely on the public agent JSON
// projection for private verifier/ownership persistence.
type agentRecord struct {
	Info            agent
	Owner, Verifier string
	Service         bool   `json:"service,omitempty"`
	Purpose         string `json:"purpose,omitempty"`
}
type userRecord struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Optional in version 2: old replicas may drop Email; the next sign-in fills it again.
	Email string `json:"email,omitempty"`
	// Label of the provider at the last sign-in; display only, kept like Email.
	Provider         string     `json:"provider,omitempty"`
	Role             string     `json:"role"`
	Products         []string   `json:"products"`
	ProductsAssigned bool       `json:"products_assigned"`
	Permissions      []string   `json:"permissions"`
	CreatedAt        time.Time  `json:"created_at"`
	DisabledAt       *time.Time `json:"disabled_at,omitempty"`
	LastSignIn       *time.Time `json:"last_sign_in,omitempty"`
	NoAccessAt       *time.Time `json:"no_access_at,omitempty"`
	IdleSince        *time.Time `json:"idle_since,omitempty"`
	FormerIDs        []string   `json:"-"`
}
type linkRecord struct {
	Person string    `json:"person"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
}
type authChange struct {
	ID      int64           `json:"id"`
	At      time.Time       `json:"at"`
	ByID    string          `json:"by_id"`
	Action  string          `json:"action"`
	Details json.RawMessage `json:"details"`
}
type device struct {
	Name, UserHash, Status, AgentID, Owner string
	Service                                bool
	Purpose, ApprovedBy                    string
	Products, Permissions                  []string
	Expires, LastPoll                      time.Time
	Interval                               int
	Attempts                               int
}
type authState struct {
	Version    int
	Flows      map[string]loginFlow
	Sessions   map[string]session
	Agents     map[string]agentRecord
	Devices    map[string]device
	Users      map[string]userRecord
	Links      map[string]linkRecord
	OwnerLimit bool
	Changes    []authChange `json:"-"`
}

// These are the complete version 1 wire shapes. Decode them strictly before any
// migration write, so a damaged or future record cannot be partly upgraded.
type v1Session struct {
	Principal Principal
	KeyID     string
	Expires   time.Time
}
type v1UserRecord struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Products    []string   `json:"products"`
	Permissions []string   `json:"permissions"`
	CreatedAt   time.Time  `json:"created_at"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
}
type v1AuthState struct {
	Version  int
	Flows    map[string]loginFlow
	Sessions map[string]v1Session
	Agents   map[string]agentRecord
	Devices  map[string]device
	Users    map[string]v1UserRecord
}

func emptyState() authState {
	return authState{Version: 2, Flows: map[string]loginFlow{}, Sessions: map[string]session{}, Agents: map[string]agentRecord{}, Devices: map[string]device{}, Users: map[string]userRecord{}, Links: map[string]linkRecord{}}
}
func (s *authState) prune(now time.Time) {
	for k, v := range s.Flows {
		if !now.Before(v.Expires) {
			delete(s.Flows, k)
		}
	}
	for k, v := range s.Sessions {
		if !now.Before(v.Expires) {
			delete(s.Sessions, k)
		}
	}
	for k, v := range s.Devices {
		if now.After(v.Expires.Add(time.Hour)) {
			delete(s.Devices, k)
		}
	}
}

type privateStore struct {
	db                           *sql.DB
	pool                         *pgxpool.Pool
	aead                         cipher.AEAD
	mode                         string
	startupOwners, startupAgents int
}

func openStore(ctx context.Context, c Config) (*privateStore, error) {
	block, err := aes.NewCipher(c.EncryptionKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &privateStore{aead: aead, mode: c.Mode}
	if c.DatabaseURL != "" {
		s.pool, err = pgxpool.New(ctx, c.DatabaseURL)
		if err != nil {
			return nil, err
		}
		_, err = s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS rcp_auth_private (id integer PRIMARY KEY CHECK (id=1), payload bytea NOT NULL)`)
		if err == nil {
			_, err = s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS rcp_auth_changes (id bigserial PRIMARY KEY, at timestamptz NOT NULL, by_id text NOT NULL, action text NOT NULL, details jsonb NOT NULL)`)
		}
		if err == nil {
			var b []byte
			b, err = s.encode(emptyState())
			if err == nil {
				_, err = s.pool.Exec(ctx, `INSERT INTO rcp_auth_private (id,payload) VALUES (1,$1) ON CONFLICT (id) DO NOTHING`, b)
			}
		}
	} else {
		s.db, err = sqlitefile.Open(ctx, c.FilePath)
		if err == nil {
			_, err = s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rcp_auth_private (id integer PRIMARY KEY CHECK (id=1), payload blob NOT NULL)`)
		}
		if err == nil {
			_, err = s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rcp_auth_changes (id integer PRIMARY KEY AUTOINCREMENT, at text NOT NULL, by_id text NOT NULL, action text NOT NULL, details text NOT NULL)`)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	if err = s.update(ctx, func(st *authState) error {
		now := time.Now()
		limitOn := c.Mode == "oidc" && c.OwnerMaxIdle != nil && *c.OwnerMaxIdle > 0
		if c.Mode == "oidc" {
			for key, session := range st.Sessions {
				if builtinPersonID(session.PersonID) {
					delete(st.Sessions, key)
				}
			}
			for _, a := range st.Agents {
				if a.Info.RevokedAt != nil || a.Owner == "" {
					continue
				}
				if _, ok := st.Users[a.Owner]; !ok {
					st.Users[a.Owner] = userRecord{ID: a.Owner, Role: "member", ProductsAssigned: false, Permissions: []string{"read", "write", "deploy"}, CreatedAt: now, IdleSince: &now}
				}
			}
			for _, d := range st.Devices {
				if d.Status != "approved" || d.Owner == "" || !now.Before(d.Expires) {
					continue
				}
				if _, ok := st.Users[d.Owner]; !ok {
					st.Users[d.Owner] = userRecord{ID: d.Owner, Role: "member", ProductsAssigned: false, Permissions: []string{"read", "write", "deploy"}, CreatedAt: now, IdleSince: &now}
				}
			}
		}
		if limitOn && !st.OwnerLimit {
			for id, u := range st.Users {
				u.IdleSince = &now
				st.Users[id] = u
			}
		}
		st.OwnerLimit = limitOn
		if c.Mode == "oidc" {
			unconfirmed := map[string]bool{}
			for _, a := range st.Agents {
				if a.Info.RevokedAt == nil {
					if u, ok := st.Users[a.Owner]; ok && u.LastSignIn == nil {
						s.startupAgents++
						unconfirmed[a.Owner] = true
					}
				}
			}
			for _, d := range st.Devices {
				if d.Status == "approved" && d.Owner != "" && now.Before(d.Expires) {
					if u, ok := st.Users[d.Owner]; ok && u.LastSignIn == nil {
						unconfirmed[d.Owner] = true
					}
				}
			}
			s.startupOwners = len(unconfirmed)
		}
		return nil
	}); err != nil {
		s.Close()
		return nil, fmt.Errorf("opening encrypted auth state: %w", err)
	}
	return s, nil
}
func (s *privateStore) Close() error {
	if s.pool != nil {
		s.pool.Close()
	}
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}
func (s *privateStore) encode(st authState) ([]byte, error) {
	b, e := json.Marshal(st)
	if e != nil {
		return nil, e
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return nil, e
	}
	// Keep the authenticated-data label so an old binary decrypts the envelope
	// and rejects Version 2 with its explicit schema check.
	return s.aead.Seal(nonce, nonce, b, []byte("rcp-auth-private-v1")), nil
}
func strictAuthJSON(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("invalid auth state schema")
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return errors.New("invalid auth state schema")
	}
	return nil
}
func (s *privateStore) decode(b []byte) (authState, error) {
	if len(b) == 0 {
		return emptyState(), nil
	}
	n := s.aead.NonceSize()
	if len(b) < n {
		return authState{}, errors.New("invalid encrypted auth state")
	}
	plain, e := s.aead.Open(nil, b[:n], b[n:], []byte("rcp-auth-private-v1"))
	if e != nil {
		return authState{}, errors.New("invalid auth encryption key or ciphertext")
	}
	var envelope struct{ Version int }
	// Probe the version without trusting any other field. Only the legacy
	// upgrade uses strict field decoding.
	var probe map[string]json.RawMessage
	if json.Unmarshal(plain, &probe) != nil || json.Unmarshal(probe["Version"], &envelope.Version) != nil {
		return authState{}, errors.New("invalid auth state schema")
	}
	if envelope.Version == 1 {
		var old v1AuthState
		if strictAuthJSON(plain, &old) != nil || old.Flows == nil || old.Sessions == nil || old.Agents == nil || old.Devices == nil {
			return authState{}, errors.New("invalid auth state schema")
		}
		st := authState{Version: 1, Flows: old.Flows, Sessions: map[string]session{}, Agents: old.Agents, Devices: old.Devices, Users: map[string]userRecord{}, Links: map[string]linkRecord{}}
		if hasServiceAgent(st) {
			return authState{}, errors.New("invalid auth state schema")
		}
		for id, u := range old.Users {
			st.Users[id] = userRecord{ID: u.ID, Name: u.Name, Role: u.Role, Products: u.Products, ProductsAssigned: true, Permissions: u.Permissions, CreatedAt: u.CreatedAt, DisabledAt: u.DisabledAt}
		}
		if s.mode != "oidc" {
			for key, oldSession := range old.Sessions {
				st.Sessions[key] = session{PersonID: oldSession.Principal.ID, KeyID: oldSession.KeyID, Expires: oldSession.Expires}
			}
		}
		return st, nil
	}
	var st authState
	// A version 2 reader ignores unknown fields and drops them on write. The
	// first link raises the version so an older program refuses the record.
	if (envelope.Version != 2 && envelope.Version != 3 && envelope.Version != 4) || json.Unmarshal(plain, &st) != nil || st.Flows == nil || st.Sessions == nil || st.Agents == nil || st.Devices == nil || st.Users == nil {
		return authState{}, errors.New("invalid auth state schema")
	}
	if st.Version < 4 && hasServiceAgent(st) {
		return authState{}, errors.New("invalid auth state schema")
	}
	if st.Links == nil {
		st.Links = map[string]linkRecord{}
	}
	return st, nil
}

func hasServiceAgent(st authState) bool {
	for _, a := range st.Agents {
		if a.Service {
			return true
		}
	}
	for _, d := range st.Devices {
		if d.Service && (d.Status == "approved" || d.Status == "issued") {
			return true
		}
	}
	return false
}
func (s *privateStore) update(ctx context.Context, fn func(*authState) error) error {
	apply := func(b []byte) ([]byte, []authChange, error) {
		st, e := s.decode(b)
		if e != nil {
			return nil, nil, e
		}
		upgrading := st.Version == 1
		if upgrading {
			st.Version = 2
		} else {
			st.prune(time.Now())
		}
		version := st.Version
		if e = fn(&st); e != nil {
			return nil, nil, e
		}
		// A lower version would make the next read refuse the record for everybody.
		if st.Version < version {
			return nil, nil, errors.New("auth state version cannot go down")
		}
		encoded, e := s.encode(st)
		if e != nil {
			return nil, nil, e
		}
		if upgrading {
			checked, e := s.decode(encoded)
			if e != nil || checked.Version != 2 {
				return nil, nil, errors.New("invalid auth state schema")
			}
		}
		return encoded, st.Changes, nil
	}
	if s.db != nil {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var payload []byte
		if err := tx.QueryRowContext(ctx, `SELECT payload FROM rcp_auth_private WHERE id=1`).Scan(&payload); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		encoded, changes, err := apply(payload)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rcp_auth_private (id,payload) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, encoded); err != nil {
			return err
		}
		for _, change := range changes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO rcp_auth_changes (at,by_id,action,details) VALUES($1,$2,$3,$4)`, change.At.Format(time.RFC3339Nano), change.ByID, change.Action, string(change.Details)); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		logAuthChanges(changes)
		return nil
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var b []byte
	if e = tx.QueryRow(ctx, `SELECT payload FROM rcp_auth_private WHERE id=1 FOR UPDATE`).Scan(&b); e != nil {
		return e
	}
	var changes []authChange
	b, changes, e = apply(b)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE rcp_auth_private SET payload=$1 WHERE id=1`, b); e != nil {
		return e
	}
	for _, change := range changes {
		if _, e = tx.Exec(ctx, `INSERT INTO rcp_auth_changes (at,by_id,action,details) VALUES($1,$2,$3,$4)`, change.At, change.ByID, change.Action, change.Details); e != nil {
			return e
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	logAuthChanges(changes)
	return nil
}

func (st *authState) appendChange(at time.Time, by, action string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	st.Changes = append(st.Changes, authChange{At: at, ByID: by, Action: action, Details: b})
	return nil
}

func logAuthChanges(changes []authChange) {
	for _, change := range changes {
		if change.Action == "emergency_sign_in" || change.Action == "emergency_sign_in_refused" {
			slog.Warn("auth change", "at", change.At, "by_id", change.ByID, "action", change.Action, "details", string(change.Details))
			continue
		}
		slog.Info("auth change", "at", change.At, "by_id", change.ByID, "action", change.Action, "details", string(change.Details))
	}
}

func (s *privateStore) listChanges(ctx context.Context, before int64) ([]authChange, error) {
	result := []authChange{}
	if s.db != nil {
		rows, err := s.db.QueryContext(ctx, `SELECT id,at,by_id,action,details FROM rcp_auth_changes WHERE ($1=0 OR id<$1) ORDER BY id DESC LIMIT 100`, before)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c authChange
			var at, details string
			if err := rows.Scan(&c.ID, &at, &c.ByID, &c.Action, &details); err != nil {
				return nil, err
			}
			if c.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
				return nil, err
			}
			c.Details = json.RawMessage(details)
			result = append(result, c)
		}
		return result, rows.Err()
	}
	rows, err := s.pool.Query(ctx, `SELECT id,at,by_id,action,details FROM rcp_auth_changes WHERE ($1::bigint=0 OR id<$1) ORDER BY id DESC LIMIT 100`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c authChange
		if err := rows.Scan(&c.ID, &c.At, &c.ByID, &c.Action, &c.Details); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (s *privateStore) recentEmergencySignIns(ctx context.Context, since time.Time) ([]authChange, error) {
	result := []authChange{}
	if s.db != nil {
		rows, err := s.db.QueryContext(ctx, `SELECT id,at,by_id,action,details FROM rcp_auth_changes WHERE action='emergency_sign_in' AND julianday(at)>=julianday($1) ORDER BY id DESC LIMIT 20`, since.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c authChange
			var at, details string
			if err := rows.Scan(&c.ID, &at, &c.ByID, &c.Action, &details); err != nil {
				return nil, err
			}
			if c.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
				return nil, err
			}
			c.Details = json.RawMessage(details)
			result = append(result, c)
		}
		return result, rows.Err()
	}
	rows, err := s.pool.Query(ctx, `SELECT id,at,by_id,action,details FROM rcp_auth_changes WHERE action='emergency_sign_in' AND at >= $1 ORDER BY id DESC LIMIT 20`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c authChange
		if err := rows.Scan(&c.ID, &c.At, &c.ByID, &c.Action, &c.Details); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}
