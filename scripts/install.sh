#!/usr/bin/env bash
# NineGuard installer and updater (Linux, headless server build).
#
#   curl -fsSL https://raw.githubusercontent.com/aribrilliantsyah/nineguard/main/scripts/install.sh | sudo bash
#
# First run installs; every later run updates in place. Settings live in /etc/nineguard/nineguard.env
# and are never overwritten by an update. Options (flags or environment variables):
#   --port N   / NINEGUARD_PORT    listen port for a fresh install   (default 20129)
#   --ref REF  / NINEGUARD_REF     branch, tag or commit to build     (default main)
#   --repo URL / NINEGUARD_REPO    git repository                     (default upstream GitHub)
#   --keep-backups N / NINEGUARD_KEEP_BACKUPS  pre-update database copies to keep (default 1, 0 = none).
#                    A copy is made only when the disk stays at most 80% used afterwards; otherwise
#                    the update skips it and deletes older copies, because the disk is needed more.
set -euo pipefail

REPO="${NINEGUARD_REPO:-https://github.com/aribrilliantsyah/nineguard.git}"
REF="${NINEGUARD_REF:-main}"
PORT="${NINEGUARD_PORT:-20129}"
PORT_SET="${NINEGUARD_PORT:+1}"
KEEP_BACKUPS="${NINEGUARD_KEEP_BACKUPS:-1}"

while [ $# -gt 0 ]; do
  case "$1" in
    --port) PORT="${2:?--port needs a value}"; PORT_SET=1; shift 2 ;;
    --ref) REF="${2:?--ref needs a value}"; shift 2 ;;
    --repo) REPO="${2:?--repo needs a value}"; shift 2 ;;
    --keep-backups) KEEP_BACKUPS="${2:?--keep-backups needs a value}"; shift 2 ;;
    -h|--help) sed -n '2,13p' "$0" 2>/dev/null || true; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

APP_DIR=/opt/nineguard          # binary, source checkout, private Go toolchain
DATA_DIR=/var/lib/nineguard     # database, master key, auth file
ENV_DIR=/etc/nineguard
ENV_FILE="$ENV_DIR/nineguard.env"
UNIT=/etc/systemd/system/nineguard.service
SVC_USER=nineguard
case "$KEEP_BACKUPS" in ''|*[!0-9]*) echo "invalid --keep-backups: $KEEP_BACKUPS" >&2; exit 2 ;; esac

say() { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

[ "$(uname -s)" = Linux ] || die "this installer supports Linux only; on macOS/Windows build with 'make build'"
[ "$(id -u)" -eq 0 ] || die "run as root: curl -fsSL <url> | sudo bash"
case "$PORT" in ''|*[!0-9]*) die "invalid port: $PORT" ;; esac
[ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "invalid port: $PORT"
command -v systemctl >/dev/null || die "systemd is required"

case "$(uname -m)" in
  x86_64|amd64) GOARCH=amd64 ;;
  aarch64|arm64) GOARCH=arm64 ;;
  armv7l|armv6l) GOARCH=armv6l ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac

need_pkgs=()
command -v git >/dev/null || need_pkgs+=(git)
command -v curl >/dev/null || need_pkgs+=(curl)
command -v tar >/dev/null || need_pkgs+=(tar)
if [ ${#need_pkgs[@]} -gt 0 ]; then
  say "Installing ${need_pkgs[*]}"
  if command -v apt-get >/dev/null; then apt-get update -qq && apt-get install -y -qq "${need_pkgs[@]}" ca-certificates
  elif command -v dnf >/dev/null; then dnf install -y -q "${need_pkgs[@]}" ca-certificates
  elif command -v yum >/dev/null; then yum install -y -q "${need_pkgs[@]}" ca-certificates
  elif command -v pacman >/dev/null; then pacman -Sy --noconfirm --needed "${need_pkgs[@]}" ca-certificates
  elif command -v apk >/dev/null; then apk add --no-cache "${need_pkgs[@]}" ca-certificates
  elif command -v zypper >/dev/null; then zypper -q install -y "${need_pkgs[@]}" ca-certificates
  else die "install ${need_pkgs[*]} manually, then rerun"
  fi
fi

mkdir -p "$APP_DIR" "$DATA_DIR/backups" "$ENV_DIR"

# ── Source ──
SRC="$APP_DIR/src"
if [ -d "$SRC/.git" ]; then
  say "Fetching $REF"
  git -C "$SRC" remote set-url origin "$REPO"
  git -C "$SRC" fetch --quiet --tags --force origin
else
  say "Cloning $REPO"
  rm -rf "$SRC"
  git clone --quiet "$REPO" "$SRC"
fi
if git -C "$SRC" rev-parse --verify --quiet "origin/$REF^{commit}" >/dev/null; then
  git -C "$SRC" checkout --quiet --force --detach "origin/$REF"
else
  git -C "$SRC" checkout --quiet --force --detach "$REF" || die "unknown ref: $REF"
fi
COMMIT="$(git -C "$SRC" rev-parse --short HEAD)"
VERSION="$(git -C "$SRC" describe --tags --always 2>/dev/null || true)"
[ -n "$VERSION" ] && [ "$VERSION" != "$COMMIT" ] ||
  VERSION="$(sed -n 's/.*Version *= *"\(v[^"]*\)".*/\1/p' "$SRC/internal/version/version.go" | head -1)"

# ── Go toolchain (private copy; the system Go is used when it is new enough) ──
GO_NEED="$(sed -n 's/^go \([0-9.]*\).*/\1/p' "$SRC/go.mod")"
ver_ge() { [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | head -1)" = "$2" ]; }
go_version() { "$1" env GOVERSION 2>/dev/null | sed 's/^go//; s/[^0-9.].*//'; }
GO=""
for cand in "$APP_DIR/go/bin/go" "$(command -v go || true)" /usr/local/go/bin/go; do
  [ -n "$cand" ] && [ -x "$cand" ] && ver_ge "$(go_version "$cand")" "$GO_NEED" && { GO="$cand"; break; }
done
if [ -z "$GO" ]; then
  GO_LATEST="$(curl -fsSL 'https://go.dev/dl/?mode=json' | sed -n 's/.*"version": *"go\([0-9.]*\)".*/\1/p' | head -1)"
  [ -n "$GO_LATEST" ] || die "cannot determine the latest Go release"
  ver_ge "$GO_LATEST" "$GO_NEED" || die "Go $GO_NEED is required but the latest release is $GO_LATEST"
  say "Installing Go $GO_LATEST into $APP_DIR/go"
  tmp="$(mktemp -d)"
  curl -fsSL "https://go.dev/dl/go${GO_LATEST}.linux-${GOARCH}.tar.gz" | tar -xz -C "$tmp"
  rm -rf "$APP_DIR/go" && mv "$tmp/go" "$APP_DIR/go" && rm -rf "$tmp"
  GO="$APP_DIR/go/bin/go"
fi

# ── Build (before stopping the running service, so a failed build changes nothing) ──
say "Building NineGuard $VERSION ($COMMIT) with $("$GO" env GOVERSION)"
export GOCACHE="$APP_DIR/.cache/go-build" GOMODCACHE="$APP_DIR/.cache/go-mod" GOFLAGS=-mod=mod GOTOOLCHAIN=local
(cd "$SRC" && CGO_ENABLED=0 "$GO" build -tags server -trimpath \
  -ldflags="-s -w -X 'nineguard/internal/version.Version=${VERSION}' -X 'nineguard/internal/version.Commit=${COMMIT}'" \
  -o "$APP_DIR/nineguard.new" ./cmd/nineguard)

# ── Service account and settings ──
if ! id "$SVC_USER" >/dev/null 2>&1; then
  say "Creating system user $SVC_USER"
  useradd --system --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$SVC_USER" 2>/dev/null ||
    adduser -S -D -H -h "$DATA_DIR" -s /sbin/nologin "$SVC_USER"
fi

if [ ! -f "$ENV_FILE" ]; then
  say "Writing $ENV_FILE (port $PORT)"
  cat >"$ENV_FILE" <<EOF
# NineGuard settings. Edit, then: systemctl restart nineguard
NINEGUARD_PORT=$PORT
NINEGUARD_AUTH_ENABLED=true
NINEGUARD_DB_FILE=$DATA_DIR/nineguard.db
NINEGUARD_AUTH_FILE=$DATA_DIR/auth.json
EOF
elif [ -n "$PORT_SET" ]; then
  say "Setting port $PORT in $ENV_FILE"
  if grep -q '^NINEGUARD_PORT=' "$ENV_FILE"; then sed -i "s/^NINEGUARD_PORT=.*/NINEGUARD_PORT=$PORT/" "$ENV_FILE"
  else echo "NINEGUARD_PORT=$PORT" >>"$ENV_FILE"; fi
fi
chmod 640 "$ENV_FILE"
chown root:"$SVC_USER" "$ENV_FILE"
PORT="$(sed -n 's/^NINEGUARD_PORT=//p' "$ENV_FILE" | tail -1)"

cat >"$UNIT" <<EOF
[Unit]
Description=NineGuard AI Gateway
After=network-online.target
Wants=network-online.target

[Service]
User=$SVC_USER
Group=$SVC_USER
EnvironmentFile=$ENV_FILE
WorkingDirectory=$DATA_DIR
ExecStart=$APP_DIR/nineguard --daemon
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR

[Install]
WantedBy=multi-user.target
EOF

# ── Swap in the new binary; back up the database while the service is stopped ──
WAS_INSTALLED=""
[ -x "$APP_DIR/nineguard" ] && WAS_INSTALLED=1
systemctl daemon-reload
if systemctl is-active --quiet nineguard; then
  say "Stopping nineguard"
  systemctl stop nineguard
  # From here on, any failure must not leave the gateway down.
  trap 'echo "update failed; restarting the previous nineguard" >&2; systemctl start nineguard || true' ERR
fi
DB="$DATA_DIR/nineguard.db"
BK="$DATA_DIR/backups"
MAX_USED_PCT=80
# Leftovers of earlier failed copies are never useful.
rm -f "$BK"/nineguard-*.db.partial "$BK"/nineguard-*.db-wal.partial
drop_backups() { # keep the newest $1 copies
  { ls -1t "$BK"/nineguard-*.db 2>/dev/null || true; } | tail -n +"$(( $1 + 1 ))" |
    while read -r old; do rm -f "$old" "$old-wal"; done
}
backed_up=""
if [ -f "$DB" ] && [ "$KEEP_BACKUPS" -gt 0 ]; then
  # Count the space older copies use as reclaimable: they are rotated out either way.
  drop_backups $(( KEEP_BACKUPS - 1 ))
  need=$(( $(stat -c %s "$DB") + $( [ -f "$DB-wal" ] && stat -c %s "$DB-wal" || echo 0) ))
  # df reports KiB; multiply in bash: awk prints large products in exponent form (mawk).
  read -r total_kb avail_kb <<<"$(df -Pk "$BK" | awk 'NR==2 {print $2, $4}')"
  total=$(( total_kb * 1024 )); avail=$(( avail_kb * 1024 ))
  used_after=$(( (total - avail + need) * 100 / total ))
  if [ "$used_after" -gt "$MAX_USED_PCT" ]; then
    printf '\033[1;33mwarning:\033[0m no pre-update backup: the disk would be %s%% used (limit %s%%)\n' "$used_after" "$MAX_USED_PCT" >&2
  else
    stamp="$(date -u +%Y%m%d-%H%M%S)"
    say "Backing up database to $BK/nineguard-$stamp.db (disk ${used_after}% used after)"
    # Copy under a temporary name so an interrupted copy never looks like a usable backup.
    if cp -p "$DB" "$BK/nineguard-$stamp.db.partial" &&
       { [ ! -f "$DB-wal" ] || cp -p "$DB-wal" "$BK/nineguard-$stamp.db-wal.partial"; }; then
      mv "$BK/nineguard-$stamp.db.partial" "$BK/nineguard-$stamp.db"
      if [ -f "$BK/nineguard-$stamp.db-wal.partial" ]; then
        mv "$BK/nineguard-$stamp.db-wal.partial" "$BK/nineguard-$stamp.db-wal"
      fi
      backed_up=1
    else
      rm -f "$BK/nineguard-$stamp.db.partial" "$BK/nineguard-$stamp.db-wal.partial"
      printf '\033[1;33mwarning:\033[0m pre-update backup failed; continuing without it\n' >&2
    fi
  fi
fi
# Without a fresh copy, older ones only hold disk the gateway needs.
[ -n "$backed_up" ] || drop_backups 0
mv -f "$APP_DIR/nineguard.new" "$APP_DIR/nineguard"
chmod 755 "$APP_DIR/nineguard"
chown -R "$SVC_USER:$SVC_USER" "$DATA_DIR"
chmod 700 "$DATA_DIR"

systemctl enable --quiet nineguard
systemctl start nineguard

say "Waiting for http://127.0.0.1:$PORT/healthz"
for _ in $(seq 1 30); do
  if curl -fsS "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; then
    echo
    if [ -n "$WAS_INSTALLED" ]; then say "NineGuard updated to $VERSION ($COMMIT)"
    else say "NineGuard $VERSION ($COMMIT) installed"; fi
    echo "    Dashboard:  http://<server-ip>:$PORT/   (first visit sets up the admin account)"
    echo "    OpenAI:     http://<server-ip>:$PORT/v1"
    echo "    Settings:   $ENV_FILE"
    echo "    Data:       $DATA_DIR   (backups in $DATA_DIR/backups)"
    echo "    Logs:       journalctl -u nineguard -f"
    echo "    Update:     rerun this same command"
    exit 0
  fi
  sleep 1
done
journalctl -u nineguard -n 40 --no-pager >&2 || true
die "nineguard did not become healthy on port $PORT"
