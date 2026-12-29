// slc-agent: device-side usage monitor for Claude Code and Codex.
//
//	slc-agent setup --server URL --code CODE [--name N] [--tray=true] [--backfill=true]
//	slc-agent run        (started at login, or by systemd)
//	slc-agent status | stop | uninstall | systemd-unit | version
//
// Every command acts on one installation. By default that is the single
// agent of the current OS user. Several independent agents on one computer
// (e.g. one per service on a server) are separate instances:
//
//	--instance NAME   own data directory, device, control socket and updates
//	--data-dir DIR    explicit data directory (the config in it names the instance)
//
// SLC_INSTANCE and SLC_DATA_DIR set the same from the environment.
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
	cmd, args := "run", os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "setup":
		os.Exit(setup(args))
	case "run":
		run(args)
	case "status":
		os.Exit(status(args))
	case "stop":
		os.Exit(stop(args))
	case "uninstall":
		os.Exit(uninstall(args))
	case "systemd-unit":
		os.Exit(systemdUnit(args))
	case "version":
		fmt.Println(agent.Version)
	default:
		fmt.Fprintln(os.Stderr, "usage: slc-agent setup|run|status|stop|uninstall|systemd-unit|version [--instance NAME] [--data-dir DIR]")
		os.Exit(2)
	}
}

// selection adds the installation flags to a command.
type selection struct{ instance, dataDir *string }

func selFlags(fs *flag.FlagSet) selection {
	return selection{
		instance: fs.String("instance", os.Getenv("SLC_INSTANCE"), "named agent instance (several independent agents on one computer)"),
		dataDir:  fs.String("data-dir", os.Getenv("SLC_DATA_DIR"), "data directory of the installation"),
	}
}

func (s selection) apply() bool {
	if err := agent.Select(*s.instance, *s.dataDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return false
	}
	return true
}

// current loads the config of the selected installation (nil if none) and
// binds the instance it names.
func current() *agent.Config {
	cfg, err := agent.LoadConfig()
	if err != nil {
		return nil
	}
	agent.Bind(cfg)
	return cfg
}

func parse(name string, args []string, extra func(*flag.FlagSet)) (selection, bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	sel := selFlags(fs)
	if extra != nil {
		extra(fs)
	}
	if fs.Parse(args) != nil || !sel.apply() {
		return sel, false
	}
	return sel, true
}

func status(args []string) int {
	if _, ok := parse("status", args, nil); !ok {
		return 2
	}
	cfg := current()
	if cfg == nil {
		fmt.Println("не установлен:", agent.DataDir())
		return 3
	}
	if r, ok := agent.Control(agent.ControlAddr(cfg), "status"); ok {
		fmt.Printf("%s · «%s» · устройство %d · %s\n", r, cfg.Name, cfg.DeviceID, agent.DataDir())
		return 0
	}
	fmt.Printf("не запущен · «%s» · устройство %d · %s\n", cfg.Name, cfg.DeviceID, agent.DataDir())
	return 3
}

func stop(args []string) int {
	if _, ok := parse("stop", args, nil); !ok {
		return 2
	}
	if agent.StopRunning(agent.ControlAddr(current())) {
		fmt.Println("Агент остановлен.")
	} else {
		fmt.Println("Агент не запущен.")
	}
	return 0
}

func uninstall(args []string) int {
	if _, ok := parse("uninstall", args, nil); !ok {
		return 2
	}
	cfg := current()
	agent.StopRunning(agent.ControlAddr(cfg))
	agent.Uninstall()
	fmt.Println("Агент остановлен и удалён из автозапуска:", agent.DataDir())
	if cfg != nil && cfg.Headless {
		fmt.Printf("Службу удалите сами: sudo systemctl disable --now %s\n", agent.ServiceName())
	}
	return 0
}

func systemdUnit(args []string) int {
	if _, ok := parse("systemd-unit", args, nil); !ok {
		return 2
	}
	current()
	exe := filepath.Join(agent.DataDir(), "slc-agent")
	if _, err := os.Stat(exe); err != nil {
		exe, _ = os.Executable()
	}
	fmt.Print(agent.SystemdUnit(exe))
	return 0
}

func setup(args []string) int {
	var server, code, name, control, codexHome, claudeHome *string
	var tray, backfill, headless, replace *bool
	sel, ok := parse("setup", args, func(fs *flag.FlagSet) {
		server = fs.String("server", "", "monitoring server URL")
		code = fs.String("code", "", "one-time install code")
		name = fs.String("name", "", "device name")
		tray = fs.Bool("tray", true, "show tray icon")
		backfill = fs.Bool("backfill", true, "import the last 7 days")
		headless = fs.Bool("headless", false, "server install for systemd: no tray, no desktop autostart")
		control = fs.String("control", "", "control address: unix:/path or 127.0.0.1:PORT (default: per installation)")
		codexHome = fs.String("codex-home", "", "Codex home (default: $CODEX_HOME or ~/.codex)")
		claudeHome = fs.String("claude-home", "", "Claude Code config dir (default: $CLAUDE_CONFIG_DIR or ~/.claude)")
		replace = fs.Bool("replace", false, "take the device over even if its agent is connected right now")
	})
	if !ok {
		return 2
	}
	srv := strings.TrimRight(*server, "/")
	if srv == "" || *code == "" {
		fmt.Fprintln(os.Stderr, "нужны --server и --code")
		return 2
	}
	if *control != "" && !strings.HasPrefix(*control, "unix:") && !strings.Contains(*control, ":") {
		fmt.Fprintln(os.Stderr, "--control: unix:/путь или 127.0.0.1:ПОРТ")
		return 2
	}
	// Re-running setup for an existing installation keeps what is not given.
	old, _ := agent.LoadConfig()
	instance := *sel.instance
	if old != nil && old.Instance != "" {
		if instance != "" && instance != old.Instance {
			fmt.Fprintf(os.Stderr, "В %s установлен экземпляр %q, а не %q.\n", agent.DataDir(), old.Instance, instance)
			return 2
		}
		instance = old.Instance
	}
	agent.Select(instance, *sel.dataDir)
	if *headless {
		*tray = false
	}
	if old != nil {
		if *control == "" {
			*control = old.Control
		}
		if *codexHome == "" {
			*codexHome = old.CodexHome
		}
		if *claudeHome == "" {
			*claudeHome = old.ClaudeHome
		}
	}
	host, _ := os.Hostname()
	if *name == "" {
		*name = host
		if instance != "" {
			*name += " · " + instance
		}
	}
	addr := agent.ControlAddr(&agent.Config{Control: *control})
	// A desktop agent is stopped now and started again below. A headless one
	// keeps running and is told to restart with the new config instead:
	// systemd would not start a cleanly stopped service again.
	wasRunning := false
	if *headless {
		_, wasRunning = agent.Control(addr, "status")
	} else {
		agent.StopRunning(addr)
	}

	body, _ := json.Marshal(proto.EnrollRequest{Code: *code, Name: *name, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host,
		Machine: agent.MachineID(instance), Instance: instance, Tray: *tray, Replace: *replace || wasRunning})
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
		if resp.StatusCode == 409 {
			fmt.Fprintln(os.Stderr, "На этом компьютере уже работает агент этого пользователя:", e.Error)
			fmt.Fprintln(os.Stderr, "Для отдельного агента (другой проект, другой системный пользователь) задайте --instance ИМЯ.")
			fmt.Fprintln(os.Stderr, "Чтобы заменить работающий агент этим, добавьте --replace. Код установки не израсходован.")
			return 1
		}
		fmt.Fprintln(os.Stderr, "Ошибка регистрации:", e.Error)
		return 1
	}
	var er proto.EnrollResponse
	json.Unmarshal(rb, &er)

	cfg := &agent.Config{
		Server: srv, DeviceID: er.DeviceID, Token: er.Token, Name: *name, Tray: *tray, Backfill: *backfill,
		Since: time.Now().UnixMilli(), ProviderHosts: er.ProviderHosts, DashboardURL: er.DashboardURL,
		Instance: instance, Headless: *headless, CodexHome: *codexHome, ClaudeHome: *claudeHome,
	}
	if *control != "" && *control != agent.ControlAddr(nil) {
		cfg.Control = *control
	}
	if old != nil && old.Salt != "" {
		cfg.Salt = old.Salt // same session hashes as before
	}
	os.MkdirAll(agent.DataDir(), 0o700)
	if !wasRunning {
		os.Remove(filepath.Join(agent.DataDir(), "state.json"))
	}
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось сохранить настройки:", err)
		return 1
	}

	if er.Reused {
		fmt.Printf("\nЭто устройство уже было подключено: оно обновлено, новое не создано.\n")
	}
	fmt.Printf("\nГотово: «%s» → %s / %s (устройство %d)\n", *name, er.Group, er.User, er.DeviceID)
	for _, l := range agent.DetectSummary(er.ProviderHosts) {
		fmt.Println("  " + l)
	}
	fmt.Println("  Панель:", er.DashboardURL)

	if *headless {
		return finishHeadless(addr, wasRunning)
	}
	exe, _ := os.Executable()
	if err := agent.InstallAutostart(exe); err != nil {
		fmt.Fprintln(os.Stderr, "Автозапуск не настроен:", err)
	}
	if err := agent.StartAfterSetup(exe); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось запустить агент:", err)
	}
	return 0
}

// finishHeadless puts the binary where it can update itself and writes the
// systemd unit next to it.
func finishHeadless(addr string, wasRunning bool) int {
	exe, err := agent.InstallBinary()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось скопировать агент в", agent.DataDir()+":", err)
		return 1
	}
	unit := filepath.Join(agent.DataDir(), agent.ServiceName()+".service")
	os.WriteFile(unit, []byte(agent.SystemdUnit(exe)), 0o600)
	fmt.Println("  Данные и агент:", agent.DataDir())
	if wasRunning {
		if _, ok := agent.Control(addr, "restart"); ok {
			fmt.Println("  Работающий агент перезапущен с новыми настройками.")
			return 0
		}
	}
	fmt.Printf("\nЗапуск через systemd (от root):\n  sudo cp %s /etc/systemd/system/%s.service\n  sudo systemctl daemon-reload && sudo systemctl enable --now %s\n",
		unit, agent.ServiceName(), agent.ServiceName())
	fmt.Printf("Проверка: slc-agent status%s\n", selArgs())
	return 0
}

func selArgs() string {
	if a := agent.RunArgs()[1:]; len(a) > 0 {
		return " " + strings.Join(a, " ")
	}
	return ""
}

func run(args []string) {
	if _, ok := parse("run", args, nil); !ok {
		os.Exit(2)
	}
	dir := agent.DataDir()
	os.MkdirAll(dir, 0o700)
	logPath := filepath.Join(dir, "agent.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 2<<20 {
		os.Rename(logPath, logPath+".1")
	}
	var logFile *os.File
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		logFile = f
		log.SetOutput(f)
	}
	agent.CleanupOld()
	cfg, err := agent.LoadConfig()
	if err != nil {
		log.Println("not set up:", err)
		os.Exit(1)
	}
	if err := agent.AdoptInstance(cfg); err != nil {
		log.Println(err)
		os.Exit(2)
	}
	agent.Bind(cfg)
	if cfg.Headless && logFile != nil {
		log.SetOutput(io.MultiWriter(logFile, os.Stderr)) // journald
	}
	log.Printf("slc-agent %s starting (instance %q, %s)", agent.Version, cfg.Instance, dir)
	a := agent.New(cfg)
	var restart bool
	if cfg.Tray && !cfg.Headless {
		restart = agent.RunTray(a)
	} else {
		restart = a.Run()
	}
	if restart {
		log.Println("restarting")
		agent.RestartSelf()
	}
}
