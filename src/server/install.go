package server

import (
	"net/http"
	"regexp"
	"strings"
)

var codeRe = regexp.MustCompile(`^[a-z0-9]{6,32}$`)

func (s *Server) codeValid(code string) bool {
	if !codeRe.MatchString(code) {
		return false
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM enroll WHERE code=? AND used=0 AND expires>?`, code, now()).Scan(&n)
	return n == 1
}

func (s *Server) handleInstallSh(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if !s.codeValid(code) {
		w.Write([]byte("#!/bin/sh\necho 'Код установки недействителен или истёк. Получите новую команду на сайте.' >&2\nexit 1\n"))
		return
	}
	rep := strings.NewReplacer("@SERVER@", s.cfg.PublicURL, "@CODE@", code)
	w.Write([]byte(rep.Replace(installSh)))
}

func (s *Server) handleInstallPs(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if !s.codeValid(code) {
		w.Write([]byte("Write-Host 'Код установки недействителен или истёк. Получите новую команду на сайте.' -ForegroundColor Red\n"))
		return
	}
	rep := strings.NewReplacer("@SERVER@", s.cfg.PublicURL, "@CODE@", code)
	w.Write([]byte(rep.Replace(installPs)))
}

const installSh = `#!/bin/sh
# slc-agent installer (macOS / Linux). Source: see the link at the bottom of the dashboard.
#   curl -fsSL URL | sh                                   desktop, asks a few questions
#   curl -fsSL URL | sh -s -- --headless --instance NAME  server (systemd), several agents per host
# Options: --instance NAME  --data-dir DIR  --name NAME  --headless  --no-backfill
#          --codex-home DIR  --claude-home DIR  --control ADDR  --replace
set -e
SERVER="@SERVER@"
CODE="@CODE@"

INSTANCE=""; DATADIR=""; NAME=""; HEADLESS=""; BF=""; EXTRA=""
while [ $# -gt 0 ]; do
  case "$1" in
    --instance) INSTANCE="$2"; shift 2 ;;
    --data-dir) DATADIR="$2"; shift 2 ;;
    --name) NAME="$2"; shift 2 ;;
    --headless) HEADLESS=1; shift ;;
    --no-backfill) BF=false; shift ;;
    --codex-home|--claude-home|--control) EXTRA="$EXTRA $1=$2"; shift 2 ;;
    --replace) EXTRA="$EXTRA --replace"; shift ;;
    *) echo "Неизвестный параметр: $1" >&2; exit 2 ;;
  esac
done
case "$INSTANCE" in *[!a-z0-9_-]*) echo "--instance: только a-z 0-9 _ -" >&2; exit 2 ;; esac

case "$(uname -s)" in
  Darwin) OS=darwin; BASE="$HOME/Library/Application Support/slc" ;;
  Linux)  OS=linux;  BASE="${XDG_DATA_HOME:-$HOME/.local/share}/slc" ;;
  *) echo "Неподдерживаемая ОС: $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) echo "Неподдерживаемая архитектура: $(uname -m)" >&2; exit 1 ;;
esac
if [ -n "$DATADIR" ]; then DIR="$DATADIR"
elif [ -n "$INSTANCE" ]; then DIR="$BASE/instances/$INSTANCE"
else DIR="$BASE"; fi

mkdir -p "$DIR"
# The default agent of this user is stopped by its historical port; other
# installations are handled by setup itself.
if [ -z "$INSTANCE$DATADIR$HEADLESS" ]; then
  curl -fsS -m 3 -X POST http://127.0.0.1:47821/quit >/dev/null 2>&1 && sleep 1 || true
fi
echo "Загрузка агента ($OS/$ARCH)…"
curl -fsSL "$SERVER/dl/latest/$OS/$ARCH" -o "$DIR/slc-agent.new"
chmod +x "$DIR/slc-agent.new"
mv -f "$DIR/slc-agent.new" "$DIR/slc-agent"
[ "$OS" = darwin ] && xattr -d com.apple.quarantine "$DIR/slc-agent" 2>/dev/null || true

HOST="$(hostname -s 2>/dev/null || hostname)"
[ "$OS" = darwin ] && HOST="$(scutil --get ComputerName 2>/dev/null || echo "$HOST")"
[ -n "$INSTANCE" ] && HOST="$HOST · $INSTANCE"
TRAY=""
if [ -z "$HEADLESS" ] && [ -r /dev/tty ] && ( : </dev/tty ) 2>/dev/null; then
  [ -z "$NAME" ] && { printf "Название устройства [%s]: " "$HOST"; read -r NAME </dev/tty || true; }
  printf "Значок в трее? [Y/n]: "; read -r TRAY </dev/tty || true
  [ -z "$BF" ] && { printf "Загрузить историю за 7 дней? [Y/n]: "; read -r BF </dev/tty || true; }
fi
[ -z "$NAME" ] && NAME="$HOST"
case "$TRAY" in n|N|н|Н|no|нет) TRAY=false ;; *) TRAY=true ;; esac
case "$BF" in n|N|н|Н|no|нет|false) BF=false ;; *) BF=true ;; esac

set -- setup --server "$SERVER" --code "$CODE" --name "$NAME" --backfill="$BF"
if [ -n "$HEADLESS" ]; then set -- "$@" --headless; else set -- "$@" --tray="$TRAY"; fi
if [ -n "$DATADIR" ]; then set -- "$@" --data-dir "$DIR"; fi
if [ -n "$INSTANCE" ]; then set -- "$@" --instance "$INSTANCE"; fi
# shellcheck disable=SC2086
"$DIR/slc-agent" "$@" $EXTRA
`

const installPs = `# slc-agent installer (Windows). Source: see the link at the bottom of the dashboard.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$server = '@SERVER@'
$code = '@CODE@'
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$dir = Join-Path $env:LOCALAPPDATA 'slc'
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$exe = Join-Path $dir 'slc-agent.exe'

try { Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:47821/quit' -TimeoutSec 3 | Out-Null; Start-Sleep -Seconds 2 } catch {}
Write-Host "Загрузка агента (windows/$arch)..."
Invoke-WebRequest -UseBasicParsing -Uri "$server/dl/latest/windows/$arch" -OutFile "$exe.new"
Move-Item -Force "$exe.new" $exe
Unblock-File $exe

$name = Read-Host "Название устройства [$env:COMPUTERNAME]"
if (-not $name) { $name = $env:COMPUTERNAME }
$name = $name -replace '"', ''
$tray = Read-Host 'Значок в трее? [Y/n]'
$tray = if ($tray -match '^(n|no|н|нет)$') { 'false' } else { 'true' }
$bf = Read-Host 'Загрузить историю за 7 дней? [Y/n]'
$bf = if ($bf -match '^(n|no|н|нет)$') { 'false' } else { 'true' }

$out = Join-Path $env:TEMP 'slc-setup.out'
$err = Join-Path $env:TEMP 'slc-setup.err'
$p = Start-Process -FilePath $exe -Wait -PassThru -NoNewWindow -RedirectStandardOutput $out -RedirectStandardError $err ` + "`" + `
  -ArgumentList "setup --server $server --code $code --name ` + "`\"$name`\"" + ` --tray=$tray --backfill=$bf"
Get-Content -Encoding UTF8 $out, $err -ErrorAction SilentlyContinue | Write-Host
Remove-Item $out, $err -ErrorAction SilentlyContinue
if ($p.ExitCode -ne 0) { Write-Host 'Установка не удалась.' -ForegroundColor Red } else { Start-Process -FilePath $exe -ArgumentList 'run' }
`
