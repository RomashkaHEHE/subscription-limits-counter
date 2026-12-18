package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"slc/internal/proto"
)

func enroll(t *testing.T, s *Server, uid int64, req proto.EnrollRequest) proto.EnrollResponse {
	t.Helper()
	code := randCode(10)
	s.db.Exec(`INSERT INTO enroll(code, user_id, expires) VALUES(?,?,?)`, code, uid, now()+60_000)
	req.Code = code
	b, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	s.handleEnroll(rec, httptest.NewRequest("POST", "/api/agent/enroll", bytes.NewReader(b)))
	if rec.Code != 201 {
		t.Fatalf("enroll: %d %s", rec.Code, rec.Body)
	}
	var r proto.EnrollResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	return r
}

func TestOneDevicePerComputer(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicURL: "http://x", ProviderHosts: []string{"ai.fffq.uk"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	s.db.Exec(`INSERT INTO groups(id, name, created) VALUES(1, 'g', 0)`)
	s.db.Exec(`INSERT INTO users(id, group_id, name, key_hash, created) VALUES(10, 1, 'Миша', 'h10', 0), (11, 1, 'Рома', 'h11', 0)`)

	// Two legacy devices (no machine id yet) of the same Mac with the same history.
	for _, id := range []int64{2, 3} {
		s.db.Exec(`INSERT INTO devices(id, user_id, name, os, arch, hostname, token_hash, created, revoked) VALUES(?, 10, 'MacBook', 'darwin', 'arm64', 'mb.local', ?, 0, 1)`, id, randHex(8))
		for _, k := range []string{"a", "b"} {
			s.db.Exec(`INSERT INTO events(device_id, key, tool, ts, model, session, input, output, cr, cw, cw1h, rs, ws, sub, effort, host, kp, backfill, cost)
				VALUES(?, ?, 'claude', 1, 'm', 's', 1, 1, 0, 0, 0, 0, 0, 0, '', 'ai.fffq.uk', '', 1, 1)`, id, k)
		}
		s.db.Exec(`INSERT INTO attrib(window_id, device_id, pct) VALUES(1, ?, 2)`, id)
	}

	mac := proto.EnrollRequest{Name: "mac", OS: "darwin", Arch: "arm64", Hostname: "mb.local", Machine: "m1"}
	r1 := enroll(t, s, 10, mac)
	if r1.Reused {
		t.Fatal("first enrollment of this machine id must be new")
	}
	// enrollment already folded the legacy twins in
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE user_id=10`).Scan(&n)
	if n != 1 {
		t.Fatalf("devices after merge: %d", n)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	if n != 2 {
		t.Fatalf("events after merge (no doubling): %d", n)
	}
	var pct float64
	s.db.QueryRow(`SELECT pct FROM attrib WHERE device_id=?`, r1.DeviceID).Scan(&pct)
	if pct != 4 {
		t.Fatalf("attributed percent kept: %v", pct)
	}

	// Reinstall on the same computer: same device, new token.
	mac.Name = "MacBook Миши"
	r2 := enroll(t, s, 10, mac)
	if !r2.Reused || r2.DeviceID != r1.DeviceID || r2.Token == r1.Token {
		t.Fatalf("reinstall: %+v vs %+v", r2, r1)
	}
	var name string
	s.db.QueryRow(`SELECT name FROM devices WHERE id=?`, r1.DeviceID).Scan(&name)
	if name != "MacBook Миши" {
		t.Fatalf("name not updated: %q", name)
	}

	// Another user on the same computer gets their own device.
	r3 := enroll(t, s, 11, mac)
	if r3.Reused || r3.DeviceID == r1.DeviceID {
		t.Fatalf("other user must not take the device: %+v", r3)
	}
}
