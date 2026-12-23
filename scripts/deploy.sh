#!/usr/bin/env bash
set -euo pipefail
umask 077

# Run from a verified release archive. Only "update" may stop or start a bot.
release=$(cd -- "$(dirname -- "$0")/.." && pwd)
binary=/usr/local/bin/parking-bot
config=/etc/parking-bot/parking.env
data=/var/lib/parking-bot
unit=/etc/systemd/system/parking-bot.service
service=parking-bot.service
candidate=
staged=

fail() { echo "$*" >&2; exit 1; }

cleanup() {
  if [[ -n "$candidate" ]]; then rm -f -- "$candidate"; fi
  # Opening a WAL-mode copy read-only can still create SQLite sidecars.
  if [[ -n "$staged" ]]; then
    rm -f -- "$staged" "$staged-wal" "$staged-shm" "$staged-journal"
  fi
}
trap cleanup EXIT

[[ $EUID -eq 0 ]] || fail "Run with sudo."
action=${1:-}
if [[ $action == verify || $action == restore ]]; then
  [[ $# == 2 && -f $2 ]] || fail "Supply a standalone snapshot from -backup."
else
  [[ $# == 1 ]] || fail "Usage: $0 install|init|check|verify FILE|restore FILE|backup|update"
fi

# The legacy binary ignored CLI options. Always run offline commands using
# the executable from this release, including a reverse migration.
if [[ ! -e $config && -f /opt/parking-bot/.env ]]; then
  [[ $action != init && $action != install ]] || fail "An existing installation was found."
  data=/opt/parking-bot
  binary=$data/parking-bot
  config=$data/.env
fi

# Let systemd parse EnvironmentFile. Never evaluate its contents as shell code.
offline() {
  systemd-run --quiet --wait --collect --pipe \
    -p User=parking -p Group=parking -p UMask=0077 \
    -p "WorkingDirectory=$data" -p "EnvironmentFile=$config" -- "$@"
}

stage_binary() {
  candidate=$(mktemp /usr/local/bin/.parking-bot.XXXXXXXX)
  install -o root -g root -m 0755 "$release/parking-bot" "$candidate"
  env -i "$candidate" -h >/dev/null 2>&1 || fail "Cannot run this binary. Check the CPU architecture."
}

backup() {
  local output
  output="$data/parking-$(date -u +%Y%m%dT%H%M%S%N).db"
  offline "$candidate" -backup "$output" || return 1
  echo "$output"
}

case "$action" in
  install)
    for path in "$unit" "$binary" "$config" "$data" /opt/parking-bot/.env; do
      [[ ! -e $path && ! -L $path ]] || fail "Already present: $path. Refusing to overwrite."
    done
    stage_binary
    if id parking >/dev/null 2>&1; then
      fail "User parking already exists. Check for an existing installation."
    fi
    useradd --system --user-group --home-dir "$data" --no-create-home --shell /usr/sbin/nologin parking
    install -d -m 0700 -o parking -g parking "$data"
    install -d -m 0700 -o root -g root /etc/parking-bot
    install -m 0600 -o root -g root "$release/packaging/parking.env.example" "$config"
    install -m 0644 -o root -g root "$release/packaging/parking-bot.service" "$unit"
    mv -T -- "$candidate" "$binary"
    systemctl daemon-reload
    echo "Installed, stopped. Configure $config, then use restore (migration) or init (empty database)."
    ;;
  init|check)
    stage_binary
    if [[ $action == init ]]; then offline "$candidate" -init-db; fi
    offline "$candidate" -check
    ;;
  verify|restore)
    stage_binary
    [[ -s $2 ]] || fail "Empty snapshot."
    # Verify the actual service path before temporarily overriding DB_PATH.
    case "$(offline /usr/bin/printenv DB_PATH)" in
      "$data/parking.db"|parking.db|./parking.db) ;;
      *) fail "Set DB_PATH=$data/parking.db in $config before migration." ;;
    esac
    for suffix in -wal -shm -journal; do
      [[ ! -e $2$suffix ]] || fail "Not a standalone snapshot. Use -backup."
    done
    staged=$(mktemp "$data/.parking-restore.XXXXXXXX")
    install -o parking -g parking -m 0600 -- "$2" "$staged"
    offline /usr/bin/env "DB_PATH=$staged" "$candidate" -check
    if [[ $action == restore ]]; then
      [[ $(systemctl show -p ActiveState --value "$service") == inactive ]] || fail "Service must be stopped."
      for suffix in '' -wal -shm -journal; do
        [[ ! -e $data/parking.db$suffix ]] || fail "Existing database or journal. Refusing to overwrite."
      done
      ln -T -- "$staged" "$data/parking.db"
      offline "$candidate" -check
      echo "Database restored. Service is still stopped."
    fi
    ;;
  backup)
    stage_binary
    backup
    ;;
  update)
    systemctl is-active --quiet "$service" || fail "Update requires an active service."
    [[ -f $binary && ! -L $binary && -x $binary ]] || fail "Check the installed executable."
    stage_binary
    offline "$candidate" -check
    previous="$binary.previous"
    install -o root -g root -m 0755 "$binary" "$previous"
    systemctl stop "$service"
    if ! backup || ! mv -T -- "$candidate" "$binary"; then
      systemctl start "$service"
      fail "Update aborted."
    fi
    if ! systemctl start "$service" || ! systemctl is-active --quiet "$service"; then
      systemctl stop "$service"
      mv -T -- "$previous" "$binary"
      systemctl start "$service"
      fail "Previous binary restored."
    fi
    echo "Updated. Check journalctl -u $service and /parking. Previous binary: $previous"
    ;;
  *)
    fail "Usage: $0 install|init|check|verify FILE|restore FILE|backup|update"
    ;;
esac
