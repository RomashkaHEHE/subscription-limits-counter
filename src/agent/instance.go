package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Several independent agents can run on one computer (for example one per
// service account on a server). Each is an *instance*: it has its own data
// directory (config, state, log, binary), its own control socket, its own
// device on the server and updates on its own. The default instance has an
// empty name and behaves exactly like before instances existed.

const defaultControl = "127.0.0.1:47821"

var instanceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidInstance reports whether s can be used as an instance name.
func ValidInstance(s string) bool { return s == "" || instanceRe.MatchString(s) }

var (
	selInstance string // --instance / SLC_INSTANCE
	selDataDir  string // --data-dir / SLC_DATA_DIR
)

// Select chooses the installation the commands act on. Both values may be
// empty (the default instance in the default directory).
func Select(instance, dataDir string) error {
	instance = strings.TrimSpace(instance)
	if !ValidInstance(instance) {
		return fmt.Errorf("instance name must be 1-32 chars of a-z 0-9 _ - : %q", instance)
	}
	if dataDir != "" {
		abs, err := filepath.Abs(dataDir)
		if err != nil {
			return err
		}
		dataDir = abs
	}
	selInstance, selDataDir = instance, dataDir
	return nil
}

// SelectedInstance is the instance named on the command line (may be empty
// even if the config names one).
func SelectedInstance() string { return selInstance }

// DataDir is where the binary, config, state and log live.
func DataDir() string {
	if selDataDir != "" {
		return selDataDir
	}
	d := baseDataDir()
	if selInstance != "" {
		return filepath.Join(d, "instances", selInstance)
	}
	return d
}

// explicitDir: the installation lives outside the default location, so it
// must not use the shared default control port either.
func explicitDir() bool { return selDataDir != "" || selInstance != "" }

// RunArgs are the arguments that start this installation again (autostart,
// restart after an update).
func RunArgs() []string {
	args := []string{"run"}
	if selDataDir != "" {
		args = append(args, "--data-dir", selDataDir)
	} else if selInstance != "" {
		args = append(args, "--instance", selInstance)
	}
	return args
}

// autostartName distinguishes autostart entries of instances.
func autostartName(sep string) string {
	if selInstance != "" {
		return "slc-agent" + sep + selInstance
	}
	if selDataDir != "" {
		return "slc-agent" + sep + shortHash(selDataDir)
	}
	return "slc-agent"
}

// ControlAddr is where the running agent of this installation listens:
// "unix:/path" or "host:port". The default instance keeps the historical TCP
// port (old installers stop it there); other installations use a unix socket
// inside their own data directory, so instances never collide and one OS user
// cannot stop another user's agent.
func ControlAddr(c *Config) string {
	if c != nil && c.Control != "" {
		return c.Control
	}
	if !explicitDir() {
		return defaultControl
	}
	p := filepath.Join(DataDir(), "control.sock")
	if len(p) <= 100 { // sun_path limit
		return "unix:" + p
	}
	return fmt.Sprintf("127.0.0.1:%d", 47900+int(fnv32(p)%90))
}

func splitAddr(addr string) (network, address string) {
	if strings.HasPrefix(addr, "unix:") {
		return "unix", strings.TrimPrefix(addr, "unix:")
	}
	return "tcp", addr
}

var controlRetries = 30 // × 0.5 s

// listenControl binds the control address, which also guarantees a single
// running agent per installation. It waits a little for a previous process
// that is exiting after an update.
func listenControl(addr string) (net.Listener, error) {
	network, address := splitAddr(addr)
	var err error
	for i := 0; i < controlRetries; i++ {
		var ln net.Listener
		if network == "unix" {
			os.MkdirAll(filepath.Dir(address), 0o700)
		}
		if ln, err = net.Listen(network, address); err == nil {
			if network == "unix" {
				os.Chmod(address, 0o600)
			}
			return ln, nil
		}
		if network == "unix" {
			// A socket file left by a crashed agent: nobody answers on it.
			if c, derr := net.DialTimeout("unix", address, time.Second); derr != nil {
				os.Remove(address)
				continue
			} else {
				c.Close()
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, err
}

// ControlClient talks to the running agent of an installation.
func ControlClient(addr string) *http.Client {
	network, address := splitAddr(addr)
	d := &net.Dialer{Timeout: 3 * time.Second}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, address)
		}},
	}
}

// Control sends a command ("quit", "restart") or reads "status" from the
// running agent. ok is false when no agent is running.
func Control(addr, cmd string) (reply string, ok bool) {
	c := ControlClient(addr)
	var resp *http.Response
	var err error
	if cmd == "status" {
		resp, err = c.Get("http://slc-agent/status")
	} else {
		resp, err = c.Post("http://slc-agent/"+cmd, "text/plain", nil)
	}
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	b := make([]byte, 512)
	n, _ := resp.Body.Read(b)
	return strings.TrimSpace(string(b[:n])), resp.StatusCode == 200
}

// StopRunning stops the running agent of the selected installation, if any,
// and waits until it has released its control address.
func StopRunning(addr string) bool {
	if _, ok := Control(addr, "quit"); !ok {
		return false
	}
	for i := 0; i < 20; i++ {
		time.Sleep(250 * time.Millisecond)
		if _, ok := Control(addr, "status"); !ok {
			break
		}
	}
	return true
}

var errInstanceMismatch = errors.New("instance mismatch")

// Bind takes the instance name from the config of an installation selected
// by its directory, so names derived from it (autostart, service) match.
func Bind(c *Config) {
	if c != nil && selDataDir != "" && selInstance == "" {
		selInstance = c.Instance
	}
}

// AdoptInstance reconciles the instance named on the command line with the
// config: an installation made before instances existed takes the name it is
// given (this keeps its machine id stable when a hand-made variant with a
// custom machine-id prefix moves to the official build).
func AdoptInstance(c *Config) error {
	if selInstance == "" || c.Instance == selInstance {
		return nil
	}
	if c.Instance != "" {
		return fmt.Errorf("%w: config is for instance %q, not %q", errInstanceMismatch, c.Instance, selInstance)
	}
	c.Instance = selInstance
	return c.Save()
}

func fnv32(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func shortHash(s string) string { return fmt.Sprintf("%08x", fnv32(s)) }
