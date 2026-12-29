package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reset(t *testing.T) {
	t.Cleanup(func() { selInstance, selDataDir = "", "" })
}

func TestMachineIDCompat(t *testing.T) {
	raw := "0123ABCDef"
	want := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:16]) }
	// unchanged for every existing installation
	if got := machineHash(raw, ""); got != want("slc-machine:0123abcdef") {
		t.Fatal("default instance machine id changed")
	}
	// the formula of the hand-made projb build ("slc-machine:projb:" prefix)
	if got := machineHash(raw, "projb"); got != want("slc-machine:projb:0123abcdef") {
		t.Fatal("instance machine id differs from the hand-made build")
	}
	if machineHash(raw, "a") == machineHash(raw, "b") || machineHash("", "a") != "" {
		t.Fatal("instances must differ; no raw id → no machine id")
	}
}

func TestSelection(t *testing.T) {
	reset(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	base := baseDataDir()

	Select("", "")
	if DataDir() != base || ControlAddr(nil) != defaultControl || strings.Join(RunArgs(), " ") != "run" || autostartName("-") != "slc-agent" {
		t.Fatal("default installation must stay as it was")
	}
	Select("projb", "")
	if DataDir() != filepath.Join(base, "instances", "projb") {
		t.Fatal("instance dir:", DataDir())
	}
	if a := ControlAddr(nil); a != "unix:"+filepath.Join(DataDir(), "control.sock") {
		t.Fatal("instance control:", a)
	}
	if strings.Join(RunArgs(), " ") != "run --instance projb" || autostartName("-") != "slc-agent-projb" || ServiceName() != "slc-agent-projb" {
		t.Fatal("instance names:", RunArgs(), autostartName("-"))
	}
	dir := t.TempDir()
	Select("", dir)
	if DataDir() != dir || RunArgs()[2] != dir {
		t.Fatal("data dir selection")
	}
	Bind(&Config{Instance: "projb"})
	if ServiceName() != "slc-agent-projb" || DataDir() != dir {
		t.Fatal("bind by data dir")
	}
	if ControlAddr(&Config{Control: "127.0.0.1:47822"}) != "127.0.0.1:47822" {
		t.Fatal("explicit control address")
	}
	for _, bad := range []string{"Projb", "a b", "../x", strings.Repeat("a", 33), "-x"} {
		if Select(bad, "") == nil {
			t.Fatal("accepted instance", bad)
		}
	}
}

// An installation made before instances existed takes the instance it is
// run with; a config of another instance is refused.
func TestAdoptInstance(t *testing.T) {
	reset(t)
	Select("projb", t.TempDir())
	c := &Config{Token: "t", DeviceID: 13}
	if err := AdoptInstance(c); err != nil || c.Instance != "projb" {
		t.Fatal("adopt:", err, c.Instance)
	}
	saved, err := LoadConfig()
	if err != nil || saved.Instance != "projb" || saved.Token != "t" || saved.DeviceID != 13 {
		t.Fatal("adopted config not saved with its credentials:", err, saved)
	}
	Select("proja", "")
	if err := AdoptInstance(c); !errors.Is(err, errInstanceMismatch) {
		t.Fatal("instance mismatch not detected:", err)
	}
}

// Two agents of one user on one computer: each answers on its own control
// socket, and stopping one leaves the other running.
func TestIndependentControl(t *testing.T) {
	reset(t)
	start := func(dir string) (*Agent, string) {
		Select("", dir)
		addr := ControlAddr(nil)
		ln, err := listenControl(addr)
		if err != nil {
			t.Fatal(err)
		}
		a := &Agent{cfg: &Config{}, quit: make(chan struct{})}
		go a.control(ln)
		t.Cleanup(func() { ln.Close() })
		return a, addr
	}
	a, addrA := start(t.TempDir())
	b, addrB := start(t.TempDir())
	if addrA == addrB {
		t.Fatal("same control address")
	}
	// a second agent of the same installation cannot start
	controlRetries = 2
	t.Cleanup(func() { controlRetries = 30 })
	if ln, err := listenControl(addrA); err == nil {
		ln.Close()
		t.Fatal("two agents of one installation")
	}
	if _, ok := Control(addrA, "quit"); !ok {
		t.Fatal("quit a")
	}
	select {
	case <-a.quit:
	case <-time.After(2 * time.Second):
		t.Fatal("a did not quit")
	}
	select {
	case <-b.quit:
		t.Fatal("stopping a stopped b")
	case <-time.After(100 * time.Millisecond):
	}
	if r, ok := Control(addrB, "status"); !ok || !strings.HasPrefix(r, "offline") {
		t.Fatal("b status:", r, ok)
	}
	if _, ok := Control(addrB, "restart"); !ok || !b.restart {
		t.Fatal("restart b")
	}
}

// A crashed agent leaves its socket file behind; the next start must not
// be blocked by it.
func TestStaleSocket(t *testing.T) {
	reset(t)
	Select("", t.TempDir())
	addr := ControlAddr(nil)
	_, path := splitAddr(addr)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("test setup: socket file gone")
	}
	ln2, err := listenControl(addr)
	if err != nil {
		t.Fatal("stale socket blocks the next start:", err)
	}
	ln2.Close()
}

func TestSystemdUnit(t *testing.T) {
	reset(t)
	Select("projb", t.TempDir())
	t.Setenv("CODEX_HOME", "/var/lib/projb/.codex")
	exe := filepath.Join(DataDir(), "slc-agent")
	u := SystemdUnit(exe)
	for _, want := range []string{
		"ExecStart=" + systemdQuote(exe) + " run --data-dir " + systemdQuote(DataDir()),
		"ReadWritePaths=" + systemdQuote(DataDir()), // the binary updates itself in there
		"ProtectSystem=strict",
		"Environment=CODEX_HOME=/var/lib/projb/.codex",
		"Restart=on-failure",
		"Description=SLC agent (projb)",
	} {
		if !strings.Contains(u, want) {
			t.Fatalf("unit lacks %q:\n%s", want, u)
		}
	}
	if systemdQuote("/var/lib/a b") != `"/var/lib/a b"` || systemdQuote("/var/lib/x") != "/var/lib/x" {
		t.Fatal("quoting")
	}
}
