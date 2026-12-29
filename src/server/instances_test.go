package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"slc/internal/proto"
)

// Several independent agents on one host (one per project / service user),
// all of the same SLC user and group, sharing one provider key.

type testEnv struct {
	s   *Server
	srv *httptest.Server
	g   *groupState
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	s, err := New(Config{DataDir: t.TempDir(), PublicURL: "http://x", ProviderHosts: []string{"ai.fffq.uk"}})
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec(`INSERT INTO groups(id, name, created) VALUES(1, 'g', 0)`)
	s.db.Exec(`INSERT INTO users(id, group_id, name, key_hash, created) VALUES(10, 1, 'Рома', ?, 0)`, hashKey("user-key"))
	g := &groupState{id: 1, keys: map[string]bool{"sk-acc00000": true},
		cur: map[string]*window{}, queue: map[string][]*qEntry{}, rate: map[string]float64{}}
	s.tracker.groups[1] = g
	srv := httptest.NewServer(s.routes())
	t.Cleanup(func() { srv.Close(); s.db.Close() })
	return &testEnv{s: s, srv: srv, g: g}
}

func (e *testEnv) enroll(t *testing.T, req proto.EnrollRequest) (proto.EnrollResponse, int) {
	t.Helper()
	code := randCode(10)
	e.s.db.Exec(`INSERT INTO enroll(code, user_id, expires) VALUES(?,?,?)`, code, 10, now()+60_000)
	req.Code = code
	b, _ := json.Marshal(req)
	resp, err := http.Post(e.srv.URL+"/api/agent/enroll", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r proto.EnrollResponse
	json.NewDecoder(resp.Body).Decode(&r)
	return r, resp.StatusCode
}

// fakeAgent speaks the agent protocol over a real websocket.
type fakeAgent struct {
	c    *websocket.Conn
	mu   sync.Mutex
	acks map[int64]bool
	got  []string
	done chan struct{}
}

func (e *testEnv) connect(t *testing.T, token string, hello proto.AgentMsg) *fakeAgent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+"/api/agent/ws",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal("dial:", err)
	}
	a := &fakeAgent{c: c, acks: map[int64]bool{}, done: make(chan struct{})}
	go func() {
		defer close(a.done)
		for {
			var m proto.ServerMsg
			if wsjson.Read(context.Background(), c, &m) != nil {
				return
			}
			a.mu.Lock()
			a.got = append(a.got, m.Type)
			if m.Type == "ack" {
				a.acks[m.Seq] = true
			}
			a.mu.Unlock()
		}
	}()
	hello.Type = "hello"
	wsjson.Write(context.Background(), c, hello)
	t.Cleanup(func() { c.CloseNow() })
	return a
}

func (a *fakeAgent) batch(t *testing.T, seq int64, events ...proto.Event) {
	t.Helper()
	if err := wsjson.Write(context.Background(), a.c, proto.AgentMsg{Type: "batch", Seq: seq, Events: events}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.acks[seq] }, "ack")
}

func (a *fakeAgent) received(typ string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, x := range a.got {
		if x == typ {
			return true
		}
	}
	return false
}

func (a *fakeAgent) closed() bool {
	select {
	case <-a.done:
		return true
	default:
		return false
	}
}

func waitFor(t *testing.T, f func() bool, what string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timeout waiting for", what)
}

func codexEvent(key string, cost float64) proto.Event {
	// gpt-5 pricing is per million tokens; scale input so cost ratios are exact enough
	return proto.Event{Key: key, Tool: "codex", TS: now(), Model: "gpt-5", Session: "s-" + key,
		Input: int64(cost * 1_000_000), Host: "ai.fffq.uk", KeyPrefix: "sk-acc00000"}
}

func (e *testEnv) count(q string, args ...any) int {
	var n int
	e.s.db.QueryRow(q, args...).Scan(&n)
	return n
}

const host = "vm-test"

func vps(name, instance, machine string) proto.EnrollRequest {
	return proto.EnrollRequest{Name: name, OS: "linux", Arch: "amd64", Hostname: host, Machine: machine, Instance: instance}
}

func TestInstancesOnOneHost(t *testing.T) {
	e := newTestEnv(t)

	// Two instances of the same user on one VPS: separate devices.
	proja, _ := e.enroll(t, vps("A", "proja", "m-proja"))
	projb, _ := e.enroll(t, vps("B", "projb", "m-projb"))
	if proja.DeviceID == projb.DeviceID || proja.Reused || projb.Reused {
		t.Fatalf("instances must be separate devices: %+v %+v", proja, projb)
	}
	a := e.connect(t, proja.Token, proto.AgentMsg{Version: "v0.3.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-proja", Instance: "proja"})
	b := e.connect(t, projb.Token, proto.AgentMsg{Version: "v0.3.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-projb", Instance: "projb"})
	waitFor(t, func() bool { return e.s.agents.online(proja.DeviceID) && e.s.agents.online(projb.DeviceID) }, "both online")
	if n := e.count(`SELECT COUNT(*) FROM devices WHERE user_id=10`); n != 2 {
		t.Fatalf("hello must not merge instances: %d devices", n)
	}

	// Simultaneous spending of both, plus one request both of them see
	// (two instances pointed at the same CODEX_HOME): counted once.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		a.batch(t, 1, codexEvent("x:f1", 3), codexEvent("x:f2", 3), codexEvent("x:shared", 2))
	}()
	go func() { defer wg.Done(); b.batch(t, 1, codexEvent("x:y1", 2)) }()
	wg.Wait()
	b.batch(t, 2, codexEvent("x:shared", 2)) // b reports the shared one after a
	if n := e.count(`SELECT COUNT(*) FROM events WHERE key='x:shared'`); n != 1 {
		t.Fatalf("shared request stored %d times", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM events`); n != 4 {
		t.Fatalf("events: %d, want 4", n)
	}
	// The provider's percent grows by 10: split by cost 8:2, nothing doubled or lost.
	time.Sleep(2 * time.Millisecond)
	step7d(e.s.tracker, e.g, "codex", 0, 1)
	e.s.tracker.addCost(1, proja.DeviceID, "codex", "sk-acc00000", "gpt-5", "s", 8)
	e.s.tracker.addCost(1, projb.DeviceID, "codex", "sk-acc00000", "gpt-5", "s", 2)
	time.Sleep(2 * time.Millisecond)
	step7d(e.s.tracker, e.g, "codex", 10, 1)
	pf, py := devPct(e, proja.DeviceID), devPct(e, projb.DeviceID)
	if !near(pf, 8) || !near(py, 2) || !near(pf+py+devPct(e, 0), 10) {
		t.Fatalf("attribution proja %.3f projb %.3f untracked %.3f", pf, py, devPct(e, 0))
	}

	// A second setup of an instance whose agent is connected is refused
	// (it is another agent, not a reinstall); nothing changes.
	if _, code := e.enroll(t, vps("A 2", "proja", "m-proja")); code != 409 {
		t.Fatalf("enroll over a connected agent: %d", code)
	}
	if !e.s.agents.online(proja.DeviceID) || a.closed() {
		t.Fatal("refused setup disturbed the running agent")
	}

	// Reinstall of projb (its agent stopped first, as setup does): same
	// device and history, new token; proja is not touched.
	b.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !e.s.agents.online(projb.DeviceID) }, "projb offline")
	y2, code := e.enroll(t, vps("B", "projb", "m-projb"))
	if code != 201 || !y2.Reused || y2.DeviceID != projb.DeviceID || y2.Token == projb.Token {
		t.Fatalf("reinstall: %d %+v", code, y2)
	}
	if !e.s.agents.online(proja.DeviceID) || a.closed() {
		t.Fatal("reinstalling projb disturbed proja")
	}
	if n := e.count(`SELECT COUNT(*) FROM events WHERE device_id=?`, projb.DeviceID); n != 1 {
		t.Fatalf("projb history after reinstall: %d events", n)
	}
	// The old token is dead, the new one works: restart with the new config.
	if _, resp, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(e.srv.URL, "http")+"/api/agent/ws",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + projb.Token}}}); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatal("old token still accepted")
	}
	b = e.connect(t, y2.Token, proto.AgentMsg{Version: "v0.3.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-projb", Instance: "projb"})
	// after a restart the agent re-sends lines whose ack it missed: idempotent
	b.batch(t, 1, codexEvent("x:y1", 2))
	if n := e.count(`SELECT COUNT(*) FROM events`); n != 4 {
		t.Fatalf("resend doubled events: %d", n)
	}

	// Update: the agent comes back with a new version, same device and instance.
	b.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !e.s.agents.online(projb.DeviceID) }, "projb offline")
	b = e.connect(t, y2.Token, proto.AgentMsg{Version: "v0.4.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-projb", Instance: "projb"})
	waitFor(t, func() bool {
		var v, inst string
		e.s.db.QueryRow(`SELECT version, instance FROM devices WHERE id=?`, projb.DeviceID).Scan(&v, &inst)
		return v == "v0.4.0" && inst == "projb"
	}, "version after update")

	// Removing proja in the dashboard revokes only proja.
	req, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/api/devices/%d", e.srv.URL, proja.DeviceID), nil)
	req.Header.Set("Authorization", "Bearer user-key")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatal("delete device:", err, resp)
	}
	waitFor(t, func() bool { return a.received("revoked") || a.closed() }, "proja revoked")
	time.Sleep(50 * time.Millisecond)
	if !e.s.agents.online(projb.DeviceID) || b.closed() {
		t.Fatal("deleting proja disconnected projb")
	}
	b.batch(t, 2, codexEvent("x:y2", 1))
}

// A hand-made per-project build (machine id "slc-machine:projb:…", no
// instance field, version dev) moves to the official build.
func TestMigrateHandMadeInstance(t *testing.T) {
	e := newTestEnv(t)
	proja, _ := e.enroll(t, vps("Проект А", "", "m-default"))
	old, _ := e.enroll(t, vps("Проект Б", "", "m-projb"))
	e.s.db.Exec(`UPDATE devices SET version='dev' WHERE id=?`, old.DeviceID)
	a := e.connect(t, proja.Token, proto.AgentMsg{Version: "v0.3.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-default"})
	o := e.connect(t, old.Token, proto.AgentMsg{Version: "dev", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-projb"})
	o.batch(t, 1, codexEvent("x:old1", 1))
	e.s.db.Exec(`INSERT INTO attrib(window_id, device_id, pct) VALUES(1, ?, 5)`, old.DeviceID)

	// 1) The official binary runs the existing config with --instance projb:
	// same token, same machine id, the device just learns its instance name.
	o.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !e.s.agents.online(old.DeviceID) }, "old offline")
	o = e.connect(t, old.Token, proto.AgentMsg{Version: "v0.4.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-projb", Instance: "projb"})
	waitFor(t, func() bool {
		var inst, v string
		e.s.db.QueryRow(`SELECT instance, version FROM devices WHERE id=?`, old.DeviceID).Scan(&inst, &v)
		return inst == "projb" && v == "v0.4.0"
	}, "instance adopted")

	// 2) Or a fresh official setup with --instance projb: the same device.
	o.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !e.s.agents.online(old.DeviceID) }, "old offline")
	r, _ := e.enroll(t, vps("Проект Б", "projb", "m-projb"))
	if !r.Reused || r.DeviceID != old.DeviceID {
		t.Fatalf("official setup must keep the device: %+v", r)
	}
	if n := e.count(`SELECT COUNT(*) FROM events WHERE device_id=?`, old.DeviceID); n != 1 {
		t.Fatalf("history lost: %d", n)
	}
	var pct float64
	e.s.db.QueryRow(`SELECT pct FROM attrib WHERE device_id=?`, old.DeviceID).Scan(&pct)
	if pct != 5 {
		t.Fatalf("attribution lost: %v", pct)
	}

	// 3) A mistake: the projb config run without its instance reports proja's
	// machine id. That must not fold projb into proja (or the other way).
	o = e.connect(t, r.Token, proto.AgentMsg{Version: "v0.4.0", OS: "linux", Arch: "amd64", Hostname: host, Machine: "m-default"})
	o.batch(t, 1, codexEvent("x:old2", 1))
	if n := e.count(`SELECT COUNT(*) FROM devices WHERE revoked=0`); n != 2 {
		t.Fatalf("devices merged by a wrong machine id: %d", n)
	}
	var m string
	e.s.db.QueryRow(`SELECT machine FROM devices WHERE id=?`, old.DeviceID).Scan(&m)
	if m != "m-projb" {
		t.Fatalf("machine id overwritten: %q", m)
	}
	if a.closed() || !e.s.agents.online(proja.DeviceID) {
		t.Fatal("proja disturbed")
	}
}

// Legacy devices (no machine id) on the same host are folded into the
// default instance only, and never while their agent is connected.
func TestNoWrongMerge(t *testing.T) {
	e := newTestEnv(t)
	e.s.db.Exec(`INSERT INTO devices(id, user_id, name, os, arch, hostname, token_hash, created) VALUES(50, 10, 'legacy', 'linux', 'amd64', ?, ?, 0)`, host, hashKey("legacy-token"))
	e.s.db.Exec(`INSERT INTO events(device_id, key, tool, ts, model, session, input, output, cr, cw, cw1h, rs, ws, sub, effort, host, kp, backfill, cost)
		VALUES(50, 'x:legacy', 'codex', 1, 'm', 's', 1, 1, 0, 0, 0, 0, 0, 0, '', 'ai.fffq.uk', '', 1, 1)`)

	// a named instance never takes legacy devices
	n1, _ := e.enroll(t, vps("svc", "svc", "m-svc"))
	if e.count(`SELECT COUNT(*) FROM devices WHERE id=50`) != 1 {
		t.Fatal("named instance merged a legacy device")
	}
	// a connected legacy agent is a live separate agent: not merged either
	l := e.connect(t, "legacy-token", proto.AgentMsg{Version: "v0.1.0", OS: "linux", Arch: "amd64", Hostname: host})
	waitFor(t, func() bool { return e.s.agents.online(50) }, "legacy online")
	d, _ := e.enroll(t, vps("default", "", "m-default"))
	if e.count(`SELECT COUNT(*) FROM devices WHERE id=50`) != 1 || l.closed() {
		t.Fatal("connected legacy device merged")
	}
	// once it is gone, the default instance takes it over (previous behaviour)
	l.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, func() bool { return !e.s.agents.online(50) }, "legacy offline")
	if !e.s.mergeDuplicates(d.DeviceID) || e.count(`SELECT COUNT(*) FROM events WHERE device_id=?`, d.DeviceID) != 1 {
		t.Fatal("offline legacy device not merged into the default instance")
	}
	if e.count(`SELECT COUNT(*) FROM devices WHERE id=?`, n1.DeviceID) != 1 {
		t.Fatal("named instance removed")
	}
}

func step7d(tr *tracker, g *groupState, svc string, used float64, gen int) {
	reset := time.Now().Add(48 * time.Hour).Format(time.RFC3339)
	pw := provWindow{Available: true, UsedOfLimit: used, ResetAt: &reset, Generation: gen}
	tr.mu.Lock()
	tr.updateWindow(g, svc, "7d", 7*24*time.Hour, pw, now(), now())
	tr.mu.Unlock()
}

func devPct(e *testEnv, dev int64) float64 {
	var v float64
	e.s.db.QueryRow(`SELECT COALESCE(SUM(l.pct),0) FROM attrib_log l JOIN windows w ON w.id=l.window_id WHERE l.device_id=? AND w.end_ts IS NULL`, dev).Scan(&v)
	return v
}
