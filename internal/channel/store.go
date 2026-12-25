package channel

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
	_ "modernc.org/sqlite" // the "sqlite" driver
)

// schemaVersion is the PRAGMA user_version this code writes. A file with a
// higher one was written by a newer CuliBox and is refused.
const schemaVersion = 1

// schemaV1 is the whole of channels.db. Times are unix seconds, 0 = never.
//
// No column holds a word of a message, a question or an answer: print, content
// and picks are hashes, numbers and flags.
const schemaV1 = `
CREATE TABLE channels (
  name TEXT PRIMARY KEY,                      -- a row exists while a bot is connected
  person_id TEXT NOT NULL DEFAULT '',
  person_name TEXT NOT NULL DEFAULT '',
  person_chat TEXT NOT NULL DEFAULT '',
  paired_at INTEGER NOT NULL DEFAULT 0,
  paused INTEGER NOT NULL DEFAULT 0,
  drop_queue INTEGER NOT NULL DEFAULT 1,      -- 1: what waits at the service is thrown away before anything is accepted
  cursor INTEGER NOT NULL DEFAULT 0,
  address TEXT NOT NULL DEFAULT '',
  host_ok INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE levels (
  channel TEXT NOT NULL,
  project TEXT NOT NULL,
  level TEXT NOT NULL,
  changed_at INTEGER NOT NULL,
  PRIMARY KEY(channel, project)
);
CREATE TABLE switches (                       -- a row exists while the switch is on
  channel TEXT NOT NULL,
  project TEXT NOT NULL,
  app TEXT NOT NULL,
  on_at INTEGER NOT NULL,
  PRIMARY KEY(channel, project, app)
);
CREATE TABLE settings (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
CREATE TABLE items (
  id TEXT PRIMARY KEY,                        -- 16 random hex characters
  source TEXT NOT NULL,
  ref TEXT NOT NULL,
  prompt TEXT NOT NULL,
  kind TEXT NOT NULL,
  project TEXT NOT NULL,
  title TEXT NOT NULL,
  state TEXT NOT NULL,                        -- open | answered | gone | expired
  since INTEGER NOT NULL,
  picks TEXT NOT NULL DEFAULT '',             -- JSON progress: which choices, never their words
  created_at INTEGER NOT NULL,
  closed_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE(source, ref, prompt)
);
CREATE INDEX items_by_state ON items(state);
CREATE TABLE messages (
  channel TEXT NOT NULL,
  msg_id TEXT NOT NULL,
  item_id TEXT NOT NULL,                      -- '' = about no item
  ref TEXT NOT NULL,                          -- source:ref
  kind TEXT NOT NULL,                         -- item | summary | which | cap | status
  print TEXT NOT NULL,                        -- sha256 of the text as the channel holds it
  content TEXT NOT NULL,                      -- sha256 of what the source said; '' = the message shows none of it
  step INTEGER NOT NULL DEFAULT 0,            -- the question on screen
  sent_at INTEGER NOT NULL,
  buttons TEXT NOT NULL,                      -- which buttons it has now, see the mode constants
  PRIMARY KEY(channel, msg_id, item_id)
);
CREATE INDEX messages_by_item ON messages(item_id);
CREATE INDEX messages_by_ref ON messages(channel, ref, sent_at);
CREATE TABLE counts (                         -- for Stats
  channel TEXT NOT NULL,
  day INTEGER NOT NULL,
  what TEXT NOT NULL,                         -- sent | answered | refused
  n INTEGER NOT NULL,
  PRIMARY KEY(channel, day, what)
);
`

// States of an item.
const (
	itemOpen     = "open"
	itemAnswered = "answered"
	itemGone     = "gone"
	itemExpired  = "expired"
)

// Kinds of a message.
const (
	msgItem    = "item"
	msgSummary = "summary"
	msgWhich   = "which"
	msgCap     = "cap"
	msgStatus  = "status"
)

type channelRow struct {
	name     string
	person   Person
	pairedAt time.Time
	paused   bool
	drop     bool
	address  string
	hostOK   bool
}

type item struct {
	id, source, ref, prompt string
	kind                    Kind
	project, title, state   string
	since, created          time.Time
	prog                    progress
}

type message struct {
	channel, id, item, ref, kind string
	print, content               string
	step                         int
	sentAt                       time.Time
	buttons                      string
}

// store is channels.db.
type store struct{ db *sql.DB }

// openStore opens (creating if needed) the database at path. The file and its
// -wal and -shm are 0600, its folder 0700.
func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		if err := refuseNewer(path); err != nil {
			return nil, err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// Create the file 0600 first: SQLite gives -wal and -shm the main file's mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	// synchronous(FULL): an answer that was taken, and the place in the queue,
	// must be on the disk before anything is typed.
	db, err := sql.Open("sqlite", "file:"+dsnPath(path)+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	st := &store{db: db}
	if err := st.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(f); err == nil && fi.Mode().Perm() != 0o600 {
			_ = os.Chmod(f, 0o600)
		}
	}
	return st, nil
}

// dsnPath escapes the characters that would end the path part of a file: URI.
func dsnPath(p string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
}

// refuseNewer errors when the file is from a newer CuliBox. It looks through a
// read-only connection, so such a file is not touched.
func refuseNewer(path string) error {
	db, err := sql.Open("sqlite", "file:"+dsnPath(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return fmt.Errorf("read user_version of %s: %w", path, err)
	}
	if v > schemaVersion {
		return datacompat.Newer(path, fmt.Sprintf("schema version %d, this build understands %d", v, schemaVersion))
	}
	return nil
}

func (st *store) migrate() error {
	return st.tx(func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
			return fmt.Errorf("read user_version: %w", err)
		}
		if v >= schemaVersion {
			return nil
		}
		if _, err := tx.Exec(schemaV1); err != nil {
			return fmt.Errorf("channels schema: %w", err)
		}
		_, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
		return err
	})
}

func (st *store) tx(fn func(*sql.Tx) error) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (st *store) exec(q string, args ...any) error {
	_, err := st.db.Exec(q, args...)
	return err
}

func (st *store) close() error { return st.db.Close() }

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// --- channels ---

// channel reads the row of a connected channel; ok is false without one.
func (st *store) channel(name string) (r channelRow, ok bool, err error) {
	var paired int64
	err = st.db.QueryRow(`SELECT name, person_id, person_name, person_chat, paired_at, paused, drop_queue, address, host_ok
  FROM channels WHERE name = ?`, name).Scan(&r.name, &r.person.ID, &r.person.Name, &r.person.Chat, &paired, &r.paused, &r.drop, &r.address, &r.hostOK)
	if errors.Is(err, sql.ErrNoRows) {
		return channelRow{}, false, nil
	}
	r.pairedAt = fromUnix(paired)
	return r, err == nil, err
}

func (st *store) addChannel(name string) error {
	return st.exec(`INSERT INTO channels (name) VALUES (?)`, name)
}

func (st *store) pair(name string, p Person, at time.Time) error {
	return st.exec(`UPDATE channels SET person_id = ?, person_name = ?, person_chat = ?, paired_at = ? WHERE name = ?`,
		p.ID, p.Name, p.Chat, unix(at), name)
}

// setPaused also marks the queue: what waits there when the pause ends is not used.
func (st *store) setPaused(name string, on bool) error {
	return st.exec(`UPDATE channels SET paused = ?, drop_queue = 1 WHERE name = ?`, on, name)
}

func (st *store) setDrop(name string, on bool) error {
	return st.exec(`UPDATE channels SET drop_queue = ? WHERE name = ?`, on, name)
}

func (st *store) setDropAll() error { return st.exec(`UPDATE channels SET drop_queue = 1`) }

func (st *store) setAddress(name, address string) error {
	return st.exec(`UPDATE channels SET address = ? WHERE name = ?`, address, name)
}

func (st *store) setHostOK(name string, on bool) error {
	return st.exec(`UPDATE channels SET host_ok = ? WHERE name = ?`, on, name)
}

// forget removes a channel with its person, levels, switches and messages, and
// closes the open items no other channel shows. The counts stay.
func (st *store) forget(name string, now time.Time) error {
	return st.tx(func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM channels WHERE name = ?`, `DELETE FROM levels WHERE channel = ?`,
			`DELETE FROM switches WHERE channel = ?`, `DELETE FROM messages WHERE channel = ?`,
		} {
			if _, err := tx.Exec(q, name); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE items SET state = 'gone', closed_at = ?
  WHERE state = 'open' AND id NOT IN (SELECT item_id FROM messages)`, unix(now))
		return err
	})
}

// forgetProject removes the levels and switches of a project on every channel
// and closes its open items. It gives the ids of all its items.
func (st *store) forgetProject(project string, now time.Time) (ids []string, err error) {
	err = st.tx(func(tx *sql.Tx) error {
		for _, q := range []string{`DELETE FROM levels WHERE project = ?`, `DELETE FROM switches WHERE project = ?`} {
			if _, err := tx.Exec(q, project); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'gone', closed_at = ? WHERE state = 'open' AND project = ?`, unix(now), project); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT id FROM items WHERE project = ?`, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

// cursor is a channel's Cursor.
type cursor struct {
	st   *store
	name string
}

func (c cursor) Cursor() (n int64, err error) {
	err = c.st.db.QueryRow(`SELECT cursor FROM channels WHERE name = ?`, c.name).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil // asked while the bot is being connected
	}
	return n, err
}

func (c cursor) SetCursor(n int64) error {
	return c.st.exec(`UPDATE channels SET cursor = ? WHERE name = ?`, n, c.name)
}

// --- levels, switches, settings ---

func (st *store) levels(channel string) (map[string]Level, error) {
	rows, err := st.db.Query(`SELECT project, level FROM levels WHERE channel = ?`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Level{}
	for rows.Next() {
		var p string
		var l Level
		if err := rows.Scan(&p, &l); err != nil {
			return nil, err
		}
		out[p] = l
	}
	return out, rows.Err()
}

func (st *store) setLevels(channel string, levels map[string]Level, now time.Time) error {
	return st.tx(func(tx *sql.Tx) error {
		for p, l := range levels {
			if _, err := tx.Exec(`INSERT INTO levels (channel, project, level, changed_at) VALUES (?, ?, ?, ?)
  ON CONFLICT(channel, project) DO UPDATE SET level = excluded.level, changed_at = excluded.changed_at`, channel, p, l, unix(now)); err != nil {
				return err
			}
		}
		return nil
	})
}

// switches are the apps that may tell and since when, by project and app.
type switches map[string]map[string]time.Time

func (st *store) switches(channel string) (switches, error) {
	rows, err := st.db.Query(`SELECT project, app, on_at FROM switches WHERE channel = ?`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]time.Time{}
	for rows.Next() {
		var p, a string
		var at int64
		if err := rows.Scan(&p, &a, &at); err != nil {
			return nil, err
		}
		if out[p] == nil {
			out[p] = map[string]time.Time{}
		}
		out[p][a] = fromUnix(at)
	}
	return out, rows.Err()
}

func (st *store) setSwitch(channel, project, app string, on bool, now time.Time) error {
	if !on {
		return st.exec(`DELETE FROM switches WHERE channel = ? AND project = ? AND app = ?`, channel, project, app)
	}
	return st.exec(`INSERT INTO switches (channel, project, app, on_at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		channel, project, app, unix(now))
}

func (st *store) setting(key string, or int) (n int, err error) {
	err = st.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return or, nil
	}
	return n, err
}

func (st *store) setSetting(key string, n int) error {
	return st.exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, n)
}

// --- items ---

const itemCols = `id, source, ref, prompt, kind, project, title, state, since, picks, created_at`

func scanItem(row interface{ Scan(...any) error }) (it item, err error) {
	var since, created int64
	var picks string
	if err = row.Scan(&it.id, &it.source, &it.ref, &it.prompt, &it.kind, &it.project, &it.title, &it.state, &since, &picks, &created); err != nil {
		return item{}, err
	}
	it.since, it.created = fromUnix(since), fromUnix(created)
	if picks != "" {
		err = json.Unmarshal([]byte(picks), &it.prog)
	}
	return it, err
}

// item reads one by its id; ok is false without one.
func (st *store) item(id string) (it item, ok bool, err error) {
	return oneItem(st.db.QueryRow(`SELECT `+itemCols+` FROM items WHERE id = ?`, id))
}

// itemOf reads the item of exactly this prompt.
func (st *store) itemOf(source, ref, prompt string) (it item, ok bool, err error) {
	return oneItem(st.db.QueryRow(`SELECT `+itemCols+` FROM items WHERE source = ? AND ref = ? AND prompt = ?`, source, ref, prompt))
}

func oneItem(row *sql.Row) (item, bool, error) {
	it, err := scanItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return item{}, false, nil
	}
	return it, err == nil, err
}

// ensureItem gives the item of an entry, a new open one when there is none.
func (st *store) ensureItem(source string, e Entry, now time.Time) (item, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return item{}, err
	}
	state := itemOpen
	if !e.Kind.Waits() {
		state = itemGone // told once, nothing to answer
	}
	if err := st.exec(`INSERT INTO items (id, source, ref, prompt, kind, project, title, state, since, created_at)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(source, ref, prompt) DO NOTHING`,
		hex.EncodeToString(raw), source, e.Ref, e.Prompt, e.Kind, e.Project, e.Title, state, unix(e.Since), unix(now)); err != nil {
		return item{}, err
	}
	it, ok, err := st.itemOf(source, e.Ref, e.Prompt)
	if err == nil && !ok {
		err = errors.New("the item was not kept")
	}
	return it, err
}

func (st *store) openItems() ([]item, error) {
	return st.items(`SELECT ` + itemCols + ` FROM items WHERE state = 'open'`)
}

// openShown are the open items that have a message of their own in a channel,
// the newest message first.
func (st *store) openShown(channel string) ([]item, error) {
	return st.items(`SELECT `+itemCols+` FROM items JOIN
  (SELECT item_id, max(sent_at) AS at FROM messages WHERE channel = ? AND kind = 'item' GROUP BY item_id) ON item_id = id
  WHERE state = 'open' ORDER BY at DESC, id`, channel)
}

func (st *store) items(q string, args ...any) ([]item, error) {
	rows, err := st.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// move takes an item from one state to another in one step. It reports false
// when the item was not in the first state: somebody else was faster.
func (st *store) move(id, from, to string, now time.Time) (bool, error) {
	closed := unix(now)
	if to == itemOpen {
		closed = 0
	}
	res, err := st.db.Exec(`UPDATE items SET state = ?, closed_at = ? WHERE id = ? AND state = ?`, to, closed, id, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (st *store) setProgress(id string, p progress) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return st.exec(`UPDATE items SET picks = ? WHERE id = ?`, string(b), id)
}

// --- messages ---

const msgCols = `channel, msg_id, item_id, m.ref, m.kind, print, content, step, sent_at, buttons`

func scanMessage(row interface{ Scan(...any) error }) (m message, err error) {
	var at int64
	err = row.Scan(&m.channel, &m.id, &m.item, &m.ref, &m.kind, &m.print, &m.content, &m.step, &at, &m.buttons)
	m.sentAt = fromUnix(at)
	return m, err
}

func (st *store) addMessage(ms ...message) error {
	return st.tx(func(tx *sql.Tx) error {
		for _, m := range ms {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO messages (channel, msg_id, item_id, ref, kind, print, content, step, sent_at, buttons)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.channel, m.id, m.item, m.ref, m.kind, m.print, m.content, m.step, unix(m.sentAt), m.buttons); err != nil {
				return err
			}
		}
		return nil
	})
}

// message reads the message with this id. A summary is one message about
// several items: item then picks the row, "" takes any.
func (st *store) message(channel, id, item string) (message, bool, error) {
	return oneMessage(st.db.QueryRow(`SELECT `+msgCols+` FROM messages m
  WHERE channel = ?1 AND msg_id = ?2 AND (?3 = '' OR item_id = ?3) LIMIT 1`, channel, id, item))
}

// shown is the newest message of a channel that shows what an item says.
func (st *store) shown(channel, item string) (message, bool, error) {
	return oneMessage(st.db.QueryRow(`SELECT `+msgCols+` FROM messages m
  WHERE channel = ? AND item_id = ? AND m.kind = 'item' AND content <> '' ORDER BY sent_at DESC, rowid DESC LIMIT 1`, channel, item))
}

func oneMessage(row *sql.Row) (message, bool, error) {
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return message{}, false, nil
	}
	return m, err == nil, err
}

// told reports whether a channel has a message about an item.
func (st *store) told(channel, item string) (bool, error) {
	var n int
	err := st.db.QueryRow(`SELECT count(*) FROM messages WHERE channel = ? AND item_id = ? AND kind IN ('item', 'summary')`, channel, item).Scan(&n)
	return n > 0, err
}

// dressable are the messages whose buttons may have to change.
func (st *store) dressable(channel string) ([]message, error) {
	rows, err := st.db.Query(`SELECT `+msgCols+` FROM messages m JOIN items i ON i.id = m.item_id
  WHERE m.channel = ? AND m.kind = 'item' AND m.buttons <> 'none' AND
    (i.state = 'open' OR m.buttons = 'answer' OR (i.state = 'gone' AND m.buttons = 'plain')) ORDER BY m.sent_at`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (st *store) setButtons(m message, mode string) error {
	return st.exec(`UPDATE messages SET buttons = ? WHERE channel = ? AND msg_id = ? AND item_id = ?`, mode, m.channel, m.id, m.item)
}

// sentSince counts the items of one ref that a channel was told since then, and
// says when it was last told that there are too many.
func (st *store) sentSince(channel, ref string, since time.Time) (n int, capped time.Time, err error) {
	var at int64
	err = st.db.QueryRow(`SELECT count(DISTINCT CASE WHEN kind = 'item' THEN item_id END), coalesce(max(CASE WHEN kind = 'cap' THEN sent_at END), 0)
  FROM messages WHERE channel = ? AND ref = ? AND sent_at > ?`, channel, ref, unix(since)).Scan(&n, &at)
	return n, fromUnix(at), err
}

// --- counts and cleaning ---

const daySeconds = 24 * 60 * 60

func (st *store) count(channel, what string, now time.Time) error {
	return st.exec(`INSERT INTO counts (channel, day, what, n) VALUES (?, ?, ?, 1)
  ON CONFLICT(channel, day, what) DO UPDATE SET n = n + 1`, channel, unix(now)/daySeconds, what)
}

func (st *store) stats(channel string, now time.Time) (s Stats, err error) {
	err = st.db.QueryRow(`SELECT coalesce(sum(CASE WHEN what = 'sent' THEN n END), 0), coalesce(sum(CASE WHEN what = 'answered' THEN n END), 0),
  coalesce(sum(CASE WHEN what = 'refused' THEN n END), 0) FROM counts WHERE channel = ? AND day > ?`,
		channel, unix(now)/daySeconds-28).Scan(&s.Sent, &s.Answered, &s.Refused)
	return s, err
}

// purge removes what is older than 30 days. An item that is still open stays
// until it expires.
func (st *store) purge(now time.Time) error {
	old := unix(now) - 30*daySeconds
	return st.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM items WHERE created_at < ? AND state <> 'open'`, old); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM messages WHERE sent_at < ?`, old); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM counts WHERE day < ?`, old/daySeconds)
		return err
	})
}
