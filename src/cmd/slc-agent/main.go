// slc-agent: device-side usage monitor for Claude Code and Codex.
//
//	slc-agent setup --server URL --code CODE [--name N] [--tray=true] [--backfill=true]
//	slc-agent run        (started at login)
//	slc-agent uninstall
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"slc/agent"
	"slc/internal/proto"
)

func main() {
	cmd := "run"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "setup":
		os.Exit(setup(os.Args[2:]))
	case "run":
		run()
	case "uninstall":
		stopRunning()
		agent.Uninstall()
		fmt.Println("Агент остановлен и удалён из автозапуска.")
	case "version":
		fmt.Println(agent.Version)
	default:
		fmt.Fprintln(os.Stderr, "usage: slc-agent setup|run|uninstall|version")
		os.Exit(2)
	}
}

func stopRunning() {
	c := &http.Client{Timeout: 3 * time.Second}
	if resp, err := c.Post("http://127.0.0.1:47821/quit", "text/plain", nil); err == nil {
		resp.Body.Close()
		time.Sleep(1500 * time.Millisecond)
	}
}

func setup(args []string) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	server := fs.String("server", "", "monitoring server URL")
	code := fs.String("code", "", "one-time install code")
	name := fs.String("name", "", "device name")
	tray := fs.Bool("tray", true, "show tray icon")
	backfill := fs.Bool("backfill", true, "import the last 7 days")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	srv := strings.TrimRight(*server, "/")
	if srv == "" || *code == "" {
		fmt.Fprintln(os.Stderr, "нужны --server и --code")
		return 2
	}
	host, _ := os.Hostname()
	if *name == "" {
		*name = host
	}
	stopRunning()

	body, _ := json.Marshal(proto.EnrollRequest{Code: *code, Name: *name, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Machine: agent.MachineID(), Tray: *tray})
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Post(srv+"/api/agent/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Сервер недоступен:", err)
		return 1
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 201 {
		var e struct{ Error string }
		json.Unmarshal(rb, &e)
		fmt.Fprintln(os.Stderr, "Ошибка регистрации:", e.Error)
		return 1
	}
	var er proto.EnrollResponse
	json.Unmarshal(rb, &er)

	cfg := &agent.Config{
		Server: srv, DeviceID: er.DeviceID, Token: er.Token, Name: *name, Tray: *tray, Backfill: *backfill,
		Since: time.Now().UnixMilli(), ProviderHosts: er.ProviderHosts, DashboardURL: er.DashboardURL,
	}
	os.MkdirAll(agent.DataDir(), 0o700)
	os.Remove(filepath.Join(agent.DataDir(), "state.json"))
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось сохранить настройки:", err)
		return 1
	}
	exe, _ := os.Executable()
	if err := agent.InstallAutostart(exe); err != nil {
		fmt.Fprintln(os.Stderr, "Автозапуск не настроен:", err)
	}
	if err := agent.StartAfterSetup(exe); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось запустить агент:", err)
	}

	if er.Reused {
		fmt.Printf("\nЭтот компьютер уже был подключён: устройство обновлено, новое не создано.\n")
	}
	fmt.Printf("\nГотово: «%s» → %s / %s\n", *name, er.Group, er.User)
	for _, l := range agent.DetectSummary(er.ProviderHosts) {
		fmt.Println("  " + l)
	}
	fmt.Println("  Панель:", er.DashboardURL)
	return 0
}

func run() {
	dir := agent.DataDir()
	os.MkdirAll(dir, 0o700)
	logPath := filepath.Join(dir, "agent.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 2<<20 {
		os.Rename(logPath, logPath+".1")
	}
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
	log.Printf("slc-agent %s starting", agent.Version)
	agent.CleanupOld()
	cfg, err := agent.LoadConfig()
	if err != nil {
		log.Println("not set up:", err)
		os.Exit(1)
	}
	a := agent.New(cfg)
	var restart bool
	if cfg.Tray {
		restart = agent.RunTray(a)
	} else {
		restart = a.Run()
	}
	if restart {
		log.Println("restarting")
		agent.RestartSelf()
	}
}
