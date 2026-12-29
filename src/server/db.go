package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"time"

	_ "modernc.org/sqlite"

	"slc/internal/proto"
)

const schema = `
CREATE TABLE IF NOT EXISTS groups (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  provider_key TEXT NOT NULL DEFAULT '',
  created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY,
  group_id INTEGER REFERENCES groups(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  is_admin INTEGER NOT NULL DEFAULT 0,
  created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS devices (
  id INTEGER PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  os TEXT NOT NULL DEFAULT '',
  arch TEXT NOT NULL DEFAULT '',
  hostname TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL UNIQUE,
  version TEXT NOT NULL DEFAULT '',
  tray INTEGER NOT NULL DEFAULT 1,
  paused INTEGER NOT NULL DEFAULT 0,
  detect TEXT NOT NULL DEFAULT '',
  machine TEXT NOT NULL DEFAULT '',
  revoked INTEGER NOT NULL DEFAULT 0,
  created INTEGER NOT NULL,
  last_seen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS enroll (
  code TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires INTEGER NOT NULL,
  used INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS events (
  device_id INTEGER NOT NULL,
  key TEXT NOT NULL,
  tool TEXT NOT NULL,
  ts INTEGER NOT NULL,
  model TEXT NOT NULL,
  session TEXT NOT NULL,
  input INTEGER NOT NULL, output INTEGER NOT NULL,
  cr INTEGER NOT NULL, cw INTEGER NOT NULL, cw1h INTEGER NOT NULL,
  rs INTEGER NOT NULL, ws INTEGER NOT NULL,
  sub INTEGER NOT NULL, effort TEXT NOT NULL,
  host TEXT NOT NULL, kp TEXT NOT NULL,
  backfill INTEGER NOT NULL,
  cost REAL NOT NULL,
  PRIMARY KEY (device_id, key)
);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
CREATE INDEX IF NOT EXISTS events_dev_ts ON events(device_id, ts);
CREATE INDEX IF NOT EXISTS events_key ON events(key);
CREATE TABLE IF NOT EXISTS calls (
  device_id INTEGER NOT NULL,
  id TEXT NOT NULL,
  tool TEXT NOT NULL,
  ts INTEGER NOT NULL,
  name TEXT NOT NULL,
  backfill INTEGER NOT NULL,
  PRIMARY KEY (device_id, id)
);
CREATE INDEX IF NOT EXISTS calls_ts ON calls(ts);
CREATE INDEX IF NOT EXISTS calls_id ON calls(id);
CREATE TABLE IF NOT EXISTS windows (
  id INTEGER PRIMARY KEY,
  group_id INTEGER NOT NULL,
  service TEXT NOT NULL,
  kind TEXT NOT NULL,
  reset_at INTEGER NOT NULL,
  generation INTEGER NOT NULL,
  start INTEGER NOT NULL,
  end_ts INTEGER,
  used REAL NOT NULL,
  first_used REAL NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  att_pct REAL NOT NULL DEFAULT 0,
  att_cost REAL NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS windows_g ON windows(group_id, service, kind);
CREATE TABLE IF NOT EXISTS attrib (
  window_id INTEGER NOT NULL,
  device_id INTEGER NOT NULL, -- 0 = not tracked by any device
  pct REAL NOT NULL,
  PRIMARY KEY (window_id, device_id)
);
CREATE TABLE IF NOT EXISTS attrib_log (
  window_id INTEGER NOT NULL,
  ts INTEGER NOT NULL,
  device_id INTEGER NOT NULL, -- 0 = not tracked by any device
  model TEXT NOT NULL,
  session TEXT NOT NULL,
  pct REAL NOT NULL,
  cost REAL NOT NULL,
  over INTEGER NOT NULL -- 1 = spent after the share was exhausted
);
CREATE INDEX IF NOT EXISTS attrib_log_w ON attrib_log(window_id);
CREATE INDEX IF NOT EXISTS attrib_log_ts ON attrib_log(ts);
CREATE TABLE IF NOT EXISTS used_history (
  group_id INTEGER NOT NULL,
  service TEXT NOT NULL,
  kind TEXT NOT NULL,
  ts INTEGER NOT NULL,
  used REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS used_history_g ON used_history(group_id, service, kind, ts);
CREATE TABLE IF NOT EXISTS snapshots (
  group_id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
`

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // sqlite: serialize writers, avoids SQLITE_BUSY
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		return nil, err
	}
	return db, nil
}

func hasColumn(db *sql.DB, table, col string) bool {
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, col).Scan(&n)
	return n > 0
}

// migrate brings old databases to the anonymized schema: no project names,
// no real session ids, tool categories instead of tool names.
func migrate(db *sql.DB) error {
	if !hasColumn(db, "devices", "machine") {
		db.Exec(`ALTER TABLE devices ADD COLUMN machine TEXT NOT NULL DEFAULT ''`)
	}
	if !hasColumn(db, "devices", "instance") {
		db.Exec(`ALTER TABLE devices ADD COLUMN instance TEXT NOT NULL DEFAULT ''`)
	}
	if !hasColumn(db, "windows", "att_pct") {
		db.Exec(`ALTER TABLE windows ADD COLUMN att_pct REAL NOT NULL DEFAULT 0`)
		db.Exec(`ALTER TABLE windows ADD COLUMN att_cost REAL NOT NULL DEFAULT 0`)
	}
	if !hasColumn(db, "events", "project") {
		return nil
	}
	key := sessionKey(db)
	rows, err := db.Query(`SELECT DISTINCT session FROM events`)
	if err != nil {
		return err
	}
	var sess []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		sess = append(sess, s)
	}
	rows.Close()
	for _, s := range sess {
		db.Exec(`UPDATE events SET session=? WHERE session=?`, hashSession(key, s), s)
	}
	rows, err = db.Query(`SELECT DISTINCT name FROM calls`)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		names = append(names, s)
	}
	rows.Close()
	for _, n := range names {
		db.Exec(`UPDATE calls SET name=? WHERE name=?`, proto.ToolCategory(n), n)
	}
	for _, q := range []string{
		`ALTER TABLE events DROP COLUMN project`,
		`ALTER TABLE calls DROP COLUMN project`,
		`ALTER TABLE calls DROP COLUMN session`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	db.Exec(`VACUUM`)
	return nil
}

// sessionKey is a server secret: session ids are hashed again on arrival, so
// even an old or modified agent cannot get a real session id stored.
func sessionKey(db *sql.DB) []byte {
	var v string
	if db.QueryRow(`SELECT v FROM meta WHERE k='session_key'`).Scan(&v) != nil {
		v = randHex(32)
		db.Exec(`INSERT INTO meta(k, v) VALUES('session_key', ?)`, v)
	}
	return []byte(v)
}

func hashSession(key []byte, s string) string {
	if s == "" {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

func now() int64 { return time.Now().UnixMilli() }

func hashKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// randCode is a short human-typable code (no ambiguous chars).
func randCode(n int) string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
