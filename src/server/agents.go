package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"slc/internal/proto"
)

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req proto.EnrollRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req) != nil {
		writeErr(w, 400, "bad json")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		req.Name = req.Hostname
	}
	if len(req.Name) > 64 {
		req.Name = req.Name[:64]
	}
	tx, err := s.db.Begin()
	if err != nil {
		writeErr(w, 500, "db")
		return
	}
	defer tx.Rollback()
	var uid int64
	var uname, gname string
	err = tx.QueryRow(`SELECT e.user_id, u.name, g.name FROM enroll e JOIN users u ON u.id=e.user_id JOIN groups g ON g.id=u.group_id
		WHERE e.code=? AND e.used=0 AND e.expires>?`, strings.TrimSpace(strings.ToLower(req.Code)), now()).Scan(&uid, &uname, &gname)
	if err != nil {
		time.Sleep(300 * time.Millisecond)
		writeErr(w, 403, "code is invalid or expired")
		return
	}
	tok := "slcd-" + randHex(24)
	res, err := tx.Exec(`INSERT INTO devices(user_id, name, os, arch, hostname, token_hash, tray, created) VALUES(?,?,?,?,?,?,?,?)`,
		uid, req.Name, req.OS, req.Arch, req.Hostname, hashKey(tok), b2i(req.Tray), now())
	if err != nil {
		writeErr(w, 500, "db")
		return
	}
	id, _ := res.LastInsertId()
	tx.Exec(`UPDATE enroll SET used=1 WHERE code=?`, req.Code)
	if tx.Commit() != nil {
		writeErr(w, 500, "db")
		return
	}
	s.notifyDevice(id)
	writeJSON(w, 201, proto.EnrollResponse{DeviceID: id, Token: tok, User: uname, Group: gname, ProviderHosts: s.cfg.ProviderHosts, DashboardURL: s.cfg.PublicURL})
}

// ---- connected agents ----

type agentConn struct {
	dev     int64
	gid     int64
	version string
	osArch  string
	send    chan proto.ServerMsg
	cancel  context.CancelFunc
	status  []proto.StatusLine
	updated string // version we already told it to update to
}

type agentRegistry struct {
	s     *Server
	mu    sync.Mutex
	conns map[int64]*agentConn
}

func newAgentRegistry(s *Server) *agentRegistry {
	a := &agentRegistry{s: s, conns: map[int64]*agentConn{}}
	go a.statusLoop()
	return a
}

func (a *agentRegistry) online(dev int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conns[dev] != nil
}

func (a *agentRegistry) sendTo(dev int64, m proto.ServerMsg) {
	a.mu.Lock()
	c := a.conns[dev]
	a.mu.Unlock()
	if c != nil {
		select {
		case c.send <- m:
		default:
		}
	}
}

func (a *agentRegistry) revoke(dev int64) {
	a.mu.Lock()
	c := a.conns[dev]
	a.mu.Unlock()
	if c != nil {
		select {
		case c.send <- proto.ServerMsg{Type: "revoked"}:
		default:
		}
		time.AfterFunc(2*time.Second, c.cancel)
	}
}

func (a *agentRegistry) configFor(dev int64) *proto.AgentConfig {
	var c proto.AgentConfig
	if a.s.db.QueryRow(`SELECT name, tray, paused FROM devices WHERE id=?`, dev).Scan(&c.DeviceName, &c.Tray, &c.Paused) != nil {
		return nil
	}
	c.ProviderHosts = a.s.cfg.ProviderHosts
	c.DashboardURL = a.s.cfg.PublicURL
	return &c
}

func (a *agentRegistry) pushConfig(dev int64) {
	if c := a.configFor(dev); c != nil {
		a.sendTo(dev, proto.ServerMsg{Type: "config", Config: c})
	}
}

// statusLoop forwards limit changes to the tray of every agent in the group.
func (a *agentRegistry) statusLoop() {
	ch := a.s.hub.subscribe()
	for gid := range ch {
		lines := a.s.statusLines(gid)
		a.mu.Lock()
		for _, c := range a.conns {
			if c.gid == gid && !reflect.DeepEqual(c.status, lines) {
				c.status = lines
				select {
				case c.send <- proto.ServerMsg{Type: "status", Status: lines}:
				default:
				}
			}
		}
		a.mu.Unlock()
	}
}

// offerUpdates sends the current release to every agent running another version.
func (a *agentRegistry) offerUpdates() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.conns {
		a.offerUpdateLocked(c)
	}
}

func (a *agentRegistry) offerUpdateLocked(c *agentConn) {
	if c.version == "" || c.version == "dev" {
		return // self-built agents are never replaced
	}
	u := a.s.releases.updateFor(c.osArch)
	if u == nil || u.Version == c.version || u.Version == c.updated {
		return
	}
	c.updated = u.Version
	select {
	case c.send <- proto.ServerMsg{Type: "update", Update: u}:
		log.Printf("device %d: update %s -> %s", c.dev, c.version, u.Version)
	default:
	}
}

func (a *agentRegistry) handleWS(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var dev, gid int64
	err := a.s.db.QueryRow(`SELECT d.id, u.group_id FROM devices d JOIN users u ON u.id=d.user_id WHERE d.token_hash=? AND d.revoked=0`, hashKey(tok)).Scan(&dev, &gid)
	if err != nil {
		writeErr(w, 401, "unknown device")
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	ws.SetReadLimit(8 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &agentConn{dev: dev, gid: gid, send: make(chan proto.ServerMsg, 64), cancel: cancel}

	a.mu.Lock()
	if old := a.conns[dev]; old != nil {
		old.cancel()
	}
	a.conns[dev] = c
	a.mu.Unlock()
	a.s.hub.notify(gid)
	defer func() {
		a.mu.Lock()
		if a.conns[dev] == c {
			delete(a.conns, dev)
		}
		a.mu.Unlock()
		a.s.db.Exec(`UPDATE devices SET last_seen=? WHERE id=?`, now(), dev)
		a.s.hub.notify(gid)
		ws.CloseNow()
	}()

	// writer
	go func() {
		ping := time.NewTicker(30 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-c.send:
				wctx, wc := context.WithTimeout(ctx, 20*time.Second)
				err := wsjson.Write(wctx, ws, m)
				wc()
				if err != nil {
					cancel()
					return
				}
				if m.Type == "revoked" {
					ws.Close(websocket.StatusPolicyViolation, "revoked")
					cancel()
					return
				}
			case <-ping.C:
				pctx, pc := context.WithTimeout(ctx, 20*time.Second)
				err := ws.Ping(pctx)
				pc()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	if cfg := a.configFor(dev); cfg != nil {
		c.send <- proto.ServerMsg{Type: "config", Config: cfg}
	}
	if st := a.s.statusLines(gid); st != nil {
		c.status = st
		c.send <- proto.ServerMsg{Type: "status", Status: st}
	}

	for {
		var m proto.AgentMsg
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			return
		}
		switch m.Type {
		case "hello":
			a.mu.Lock()
			c.version, c.osArch = m.Version, m.OS+"_"+m.Arch
			a.offerUpdateLocked(c)
			a.mu.Unlock()
			a.s.db.Exec(`UPDATE devices SET version=?, os=?, arch=?, hostname=?, last_seen=? WHERE id=?`, m.Version, m.OS, m.Arch, m.Hostname, now(), dev)
		case "batch":
			if err := a.s.ingest(dev, gid, m.Events, m.Calls); err != nil {
				log.Printf("device %d ingest: %v", dev, err)
				continue // no ack: the agent resends
			}
			c.send <- proto.ServerMsg{Type: "ack", Seq: m.Seq}
			a.s.hub.notify(gid)
		case "detect":
			if m.Detect != nil {
				b, _ := json.Marshal(m.Detect)
				a.s.db.Exec(`UPDATE devices SET detect=? WHERE id=?`, string(b), dev)
				a.s.hub.notify(gid)
			}
		}
		a.s.db.Exec(`UPDATE devices SET last_seen=? WHERE id=?`, now(), dev)
	}
}

func (s *Server) hostAllowed(h string) bool {
	for _, x := range s.cfg.ProviderHosts {
		if strings.EqualFold(x, h) {
			return true
		}
	}
	return false
}

// ingest stores a batch idempotently. Claude writes one log line per content
// block with the same message id, so rows are merged with max() per field.
func (s *Server) ingest(dev, gid int64, events []proto.Event, calls []proto.ToolCall) error {
	var paused bool
	s.db.QueryRow(`SELECT paused FROM devices WHERE id=?`, dev).Scan(&paused)
	if paused {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type liveCost struct {
		tool, kp, model, session string
		cost                     float64
	}
	var live []liveCost
	for i := range events {
		e := &events[i]
		if (e.Tool != "claude" && e.Tool != "codex") || e.Key == "" || !s.hostAllowed(e.Host) {
			continue
		}
		var old proto.Event
		var oldCost float64
		var oldBackfill bool
		err := tx.QueryRow(`SELECT input, output, cr, cw, cw1h, rs, ws, cost, backfill FROM events WHERE device_id=? AND key=?`, dev, e.Key).
			Scan(&old.Input, &old.Output, &old.CacheRead, &old.CacheW5m, &old.CacheW1h, &old.Reasoning, &old.WebSearch, &oldCost, &oldBackfill)
		exists := err == nil
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if exists {
			e.Input = max(e.Input, old.Input)
			e.Output = max(e.Output, old.Output)
			e.CacheRead = max(e.CacheRead, old.CacheRead)
			e.CacheW5m = max(e.CacheW5m, old.CacheW5m)
			e.CacheW1h = max(e.CacheW1h, old.CacheW1h)
			e.Reasoning = max(e.Reasoning, old.Reasoning)
			e.WebSearch = max(e.WebSearch, old.WebSearch)
			e.Backfill = e.Backfill && oldBackfill
		}
		cost := eventCost(e)
		_, err = tx.Exec(`INSERT INTO events(device_id, key, tool, ts, model, session, input, output, cr, cw, cw1h, rs, ws, sub, effort, host, kp, backfill, cost)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(device_id, key) DO UPDATE SET input=excluded.input, output=excluded.output, cr=excluded.cr, cw=excluded.cw, cw1h=excluded.cw1h,
			rs=excluded.rs, ws=excluded.ws, cost=excluded.cost, backfill=excluded.backfill,
			model=CASE WHEN excluded.model<>'' THEN excluded.model ELSE model END`,
			dev, e.Key, e.Tool, e.TS, e.Model, hashSession(s.sessKey, e.Session), e.Input, e.Output, e.CacheRead, e.CacheW5m, e.CacheW1h,
			e.Reasoning, e.WebSearch, b2i(e.Subagent), e.Effort, e.Host, e.KeyPrefix, b2i(e.Backfill), cost)
		if err != nil {
			return err
		}
		// Only fresh spending can explain a fresh growth of the provider's percent.
		if !e.Backfill && cost > oldCost && now()-e.TS < queueTTL.Milliseconds() {
			live = append(live, liveCost{e.Tool, e.KeyPrefix, e.Model, hashSession(s.sessKey, e.Session), cost - oldCost})
		}
	}
	for _, c := range calls {
		if c.ID == "" || c.Name == "" || !s.hostAllowed(c.Host) {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO calls(device_id, id, tool, ts, name, backfill) VALUES(?,?,?,?,?,?)`,
			dev, c.ID, c.Tool, c.TS, proto.ToolCategory(c.Name), b2i(c.Backfill)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, l := range live {
		s.tracker.addCost(gid, dev, l.tool, l.kp, l.model, l.session, l.cost)
	}
	return nil
}

// hostOf extracts the host of a base URL.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
