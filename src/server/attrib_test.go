package server

import (
	"math"
	"testing"
	"time"
)

func testTracker(t *testing.T) (*tracker, *groupState) {
	t.Helper()
	s, err := New(Config{DataDir: t.TempDir(), PublicURL: "http://x", ProviderHosts: []string{"ai.fffq.uk"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	tr := s.tracker
	g := &groupState{id: 1, keys: map[string]bool{"ck-acc00000": true, "ck-cla00000": true},
		cur: map[string]*window{}, queue: map[string][]*qEntry{}, rate: map[string]float64{}}
	tr.groups[1] = g
	return tr, g
}

func pctOf(t *testing.T, tr *tracker, dev int64, over bool) float64 {
	var v float64
	tr.s.db.QueryRow(`SELECT COALESCE(SUM(pct),0) FROM attrib_log l JOIN windows w ON w.id=l.window_id
		WHERE l.device_id=? AND l.over=? AND w.end_ts IS NULL AND w.kind='7d'`, dev, b2i(over)).Scan(&v)
	return v
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func step(tr *tracker, g *groupState, used float64, gen int) {
	reset := time.Now().Add(48 * time.Hour).Format(time.RFC3339)
	pw := provWindow{Available: true, UsedOfLimit: used, ResetAt: &reset, Generation: gen}
	cutoff := now()
	tr.mu.Lock()
	tr.updateWindow(g, "claude", "7d", 7*24*time.Hour, pw, now(), cutoff)
	tr.mu.Unlock()
}

func TestConcurrentDevices(t *testing.T) {
	tr, g := testTracker(t)
	step(tr, g, 10, 1) // first sight: 10% before monitoring

	// Two devices spend at the same time, 3:1 by cost.
	tr.addCost(1, 1, "claude", "ck-acc00000", "opus", "s1", 3)
	tr.addCost(1, 2, "claude", "ck-cla00000", "opus", "s2", 1)
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 14, 1)
	if a, b := pctOf(t, tr, 1, false), pctOf(t, tr, 2, false); !near(a, 3) || !near(b, 1) {
		t.Fatalf("split 3:1 of 4%%: got %.4f / %.4f", a, b)
	}

	// A foreign key is ignored; growth with nothing queued is "untracked".
	tr.addCost(1, 1, "claude", "ck-other000", "opus", "s1", 5)
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 15, 1)
	if a, u := pctOf(t, tr, 1, false), pctOf(t, tr, 0, false); !near(a, 3) || !near(u, 1) {
		t.Fatalf("foreign key / untracked: dev1 %.4f untracked %.4f", a, u)
	}

	// A request that reaches us after the provider was asked waits for the next growth.
	tr.mu.Lock()
	g.queue["claude/7d"] = append(g.queue["claude/7d"], &qEntry{arrived: now() + 60_000, dev: 2, model: "opus", session: "s2", cost: 1})
	tr.mu.Unlock()
	tr.addCost(1, 1, "claude", "", "opus", "s1", 1)
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 16, 1)
	if a, b := pctOf(t, tr, 1, false), pctOf(t, tr, 2, false); !near(a, 4) || !near(b, 1) {
		t.Fatalf("late arrival must not take this growth: %.4f / %.4f", a, b)
	}
	tr.mu.Lock()
	g.queue["claude/7d"][0].arrived = now() - 1
	tr.mu.Unlock()
	step(tr, g, 17, 1)
	if b := pctOf(t, tr, 2, false); !near(b, 2) {
		t.Fatalf("late arrival gets the next growth: %.4f", b)
	}

	// Share exhausted: percent stops at 100, spending is converted with the window's rate.
	tr.addCost(1, 1, "claude", "", "opus", "s1", 83) // rate so far: 6% / 6$ = 1 %/$
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 100, 1)
	tr.addCost(1, 2, "claude", "", "opus", "s2", 2)
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 100, 1)
	if o := pctOf(t, tr, 2, true); !near(o, 2) {
		t.Fatalf("over limit for 2$ at 1%%/$: %.4f", o)
	}

	// Unplanned reset: new window, growth counted from zero.
	tr.addCost(1, 1, "claude", "", "opus", "s1", 1)
	time.Sleep(2 * time.Millisecond)
	step(tr, g, 0.5, 2)
	if a := pctOf(t, tr, 1, false); !near(a, 0.5) {
		t.Fatalf("after reset: %.4f", a)
	}
	var n int
	tr.s.db.QueryRow(`SELECT COUNT(*) FROM windows WHERE end_ts IS NOT NULL`).Scan(&n)
	if n != 1 {
		t.Fatalf("closed windows: %d", n)
	}
}
