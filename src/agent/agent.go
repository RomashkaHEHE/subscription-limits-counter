package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"slc/internal/proto"
)

// Agent is the long-running monitor.
type Agent struct {
	cfg  *Config
	tail *tailer

	connMu sync.Mutex
	conn   *websocket.Conn
	ctx    context.Context

	acks    chan int64
	connUp  chan struct{}
	quit    chan struct{}
	quitOne sync.Once

	statusMu sync.Mutex
	status   []proto.StatusLine
	online   bool
	onStatus func() // tray refresh

	restart bool // exit with the intent to re-exec (update / tray toggle)
	update  *proto.Update
}

func New(cfg *Config) *Agent {
	if cfg.Salt == "" {
		cfg.Salt = randomHex(32)
		cfg.Save()
	}
	if cfg.Headless {
		cfg.Tray = false
	}
	setEnvOverrides(cfg)
	return &Agent{cfg: cfg, tail: newTailer(cfg), acks: make(chan int64, 8), connUp: make(chan struct{}, 1), quit: make(chan struct{})}
}

func (a *Agent) Quit() { a.quitOne.Do(func() { close(a.quit) }) }

// Run blocks until the agent quits. It returns true if the caller should
// restart the binary (after an update or a config change).
func (a *Agent) Run() bool {
	ln, err := listenControl(ControlAddr(a.cfg))
	if err != nil {
		log.Println("another agent of this installation is running:", err)
		return false
	}
	go a.control(ln)
	ctx, cancel := context.WithCancel(context.Background())
	a.ctx = ctx
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a.connLoop(ctx) }()
	go func() { defer wg.Done(); a.pump(ctx) }()
	<-a.quit
	cancel()
	ln.Close()
	wg.Wait()
	a.tail.save()
	if a.update != nil {
		if err := applyUpdate(a.update); err != nil {
			log.Println("update failed:", err)
			return false
		}
		return true
	}
	return a.restart
}

// control serves a tiny local API: the installer stops a running agent with it.
func (a *Agent) control(ln net.Listener) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /quit", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
		go a.Quit()
	})
	// restart: re-read the config (a headless re-setup uses it instead of
	// stopping the agent, which systemd would not start again).
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
		a.restart = true
		go a.Quit()
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		a.statusMu.Lock()
		defer a.statusMu.Unlock()
		if a.online {
			w.Write([]byte("online " + Version + " " + a.cfg.Instance + "\n"))
		} else {
			w.Write([]byte("offline " + Version + " " + a.cfg.Instance + "\n"))
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	srv.Serve(ln)
}

func (a *Agent) Status() ([]proto.StatusLine, bool) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	return a.status, a.online
}

func (a *Agent) setOnline(v bool) {
	a.statusMu.Lock()
	a.online = v
	f := a.onStatus
	a.statusMu.Unlock()
	if f != nil {
		f()
	}
}

func (a *Agent) Dashboard() string {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if a.cfg.DashboardURL != "" {
		return a.cfg.DashboardURL
	}
	return a.cfg.Server
}

func wsURL(server string) string {
	if strings.HasPrefix(server, "https://") {
		return "wss://" + strings.TrimPrefix(server, "https://") + "/api/agent/ws"
	}
	return "ws://" + strings.TrimPrefix(server, "http://") + "/api/agent/ws"
}

func (a *Agent) connLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.session(ctx)
		a.setOnline(false)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errRevoked) {
			// A reinstall of this installation may have written a new config with
			// a new token meanwhile: then start over with it. Otherwise the device
			// was removed on the server and this installation cleans itself up.
			if cur, err := LoadConfig(); err == nil && cur.Token != a.cfg.Token {
				log.Println("token replaced by a new setup; restarting")
				a.restart = true
			} else {
				log.Println("device was removed on the server; exiting")
				os.Remove(configPath())
				if !a.cfg.Headless {
					removeAutostart()
				}
			}
			a.Quit()
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		log.Printf("connection lost: %v (retry in %s)", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

var errRevoked = errors.New("revoked")

func (a *Agent) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(dctx, wsURL(a.cfg.Server), &websocket.DialOptions{
		HTTPHeader:      http.Header{"Authorization": {"Bearer " + a.cfg.Token}},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		if resp != nil && resp.StatusCode == 401 {
			return errRevoked
		}
		return err
	}
	c.SetReadLimit(1 << 20)
	defer c.CloseNow()
	host, _ := os.Hostname()
	if err := wsjson.Write(ctx, c, proto.AgentMsg{Type: "hello", Version: Version, Protocol: proto.Protocol, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Machine: MachineID(a.cfg.Instance), Instance: a.cfg.Instance}); err != nil {
		return err
	}
	a.connMu.Lock()
	a.conn = c
	a.connMu.Unlock()
	defer func() {
		a.connMu.Lock()
		a.conn = nil
		a.connMu.Unlock()
	}()
	a.setOnline(true)
	select {
	case a.connUp <- struct{}{}:
	default:
	}
	log.Println("connected to", a.cfg.Server)

	// detection: on connect and whenever it changes
	go func() {
		var last *proto.Detect
		for {
			d := detect(a.tail.hosts())
			if !reflect.DeepEqual(d, last) {
				if a.send(proto.AgentMsg{Type: "detect", Detect: d}) == nil {
					last = d
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
			a.connMu.Lock()
			alive := a.conn == c
			a.connMu.Unlock()
			if !alive {
				return
			}
		}
	}()

	for {
		var m proto.ServerMsg
		if err := wsjson.Read(ctx, c, &m); err != nil {
			if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
				return errRevoked
			}
			return err
		}
		switch m.Type {
		case "ack":
			select {
			case a.acks <- m.Seq:
			default:
			}
		case "config":
			a.applyConfig(m.Config)
		case "status":
			a.statusMu.Lock()
			a.status = m.Status
			f := a.onStatus
			a.statusMu.Unlock()
			if f != nil {
				f()
			}
		case "update":
			if m.Update != nil && m.Update.Version != Version {
				log.Printf("update to %s", m.Update.Version)
				if err := downloadUpdate(m.Update); err != nil {
					log.Println("download update:", err)
					continue
				}
				a.update = m.Update
				a.Quit()
			}
		case "revoked":
			return errRevoked
		}
	}
}

func (a *Agent) send(m proto.AgentMsg) error {
	a.connMu.Lock()
	c := a.conn
	a.connMu.Unlock()
	if c == nil {
		return errors.New("offline")
	}
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	a.connMu.Lock()
	defer a.connMu.Unlock()
	return wsjson.Write(ctx, c, m)
}

func (a *Agent) applyConfig(c *proto.AgentConfig) {
	if c == nil {
		return
	}
	cfgMu.Lock()
	if a.cfg.Headless {
		c.Tray = false // no desktop session on a server
	}
	trayChanged := a.cfg.Tray != c.Tray
	a.cfg.Name, a.cfg.Tray, a.cfg.Paused = c.DeviceName, c.Tray, c.Paused
	a.cfg.ProviderHosts, a.cfg.DashboardURL = c.ProviderHosts, c.DashboardURL
	cfgMu.Unlock()
	a.cfg.Save()
	if trayChanged && TraySupported {
		log.Println("tray setting changed; restarting")
		a.restart = true
		a.Quit()
	}
	if f := a.onStatus; f != nil {
		f()
	}
}

func (a *Agent) paused() bool {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return a.cfg.Paused
}

// pump reads new log lines and ships them, one batch in flight at a time.
func (a *Agent) pump(ctx context.Context) {
	var seq int64
	t := a.tail
	saveTick := time.NewTicker(10 * time.Second)
	defer saveTick.Stop()
	wait := tickEvery
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-a.connUp:
		case <-saveTick.C:
			t.save()
			continue
		}
		wait = tickEvery
		if len(t.hosts()) == 0 {
			continue // no config from the server yet
		}
		t.scan()
		out, next, more := t.readBatch()
		if len(next) == 0 {
			continue
		}
		if a.paused() || (len(out.events) == 0 && len(out.calls) == 0) {
			t.commit(next) // nothing to send: just move past the lines
			if more {
				wait = 50 * time.Millisecond
			}
			continue
		}
		seq++
		if err := a.send(proto.AgentMsg{Type: "batch", Seq: seq, Events: out.events, Calls: out.calls}); err != nil {
			continue // offline: offsets stay, the same lines are read again later
		}
		acked := false
		timeout := time.After(45 * time.Second)
	waitAck:
		for {
			select {
			case <-ctx.Done():
				return
			case s := <-a.acks:
				if s == seq {
					acked = true
					break waitAck
				}
			case <-timeout:
				break waitAck
			}
		}
		if acked {
			t.commit(next)
			if more {
				wait = 50 * time.Millisecond
			}
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
