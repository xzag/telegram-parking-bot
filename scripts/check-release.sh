#!/usr/bin/env bash
# Check the actual release files, including the contents of the config template.
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")/../dist"
archive=$1
sha256sum --strict --check "$archive.sha256"

expected=$(printf '%s\n' LICENSE MIGRATION.md README.MD parking-bot \
  packaging/parking-bot.service packaging/parking.env.example scripts/deploy.sh | sort)
actual=$(tar -tzf "$archive" | sort)
[[ $actual == "$expected" ]] || { echo "Unexpected release contents" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
tar --no-same-owner -xzf "$archive" -C "$work"
cd "$work"
test -x ./scripts/deploy.sh
test -x ./parking-bot
if ! printf 'BOT_TOKEN=\nPARKING_SPOTS=\nDB_PATH=/var/lib/parking-bot/parking.db\n' | cmp -s - packaging/parking.env.example; then
  echo "Unexpected configuration in the release template" >&2
  exit 1
fi
if LC_ALL=C grep -raEq '[0-9]{6,}:[A-Za-z0-9_-]{30,}' .; then
  echo "Possible Telegram token in release" >&2
  exit 1
fi

# Exercise only a native binary, without Telegram or production credentials.
case "$(uname -sm)/$archive" in
  "Linux x86_64/parking-bot-linux-amd64.tar.gz"|"Linux aarch64/parking-bot-linux-arm64.tar.gz")
    export BOT_TOKEN=offline-test-only PARKING_SPOTS=A1,A2 DB_PATH="$work/parking.db"
    ./parking-bot -init-db
    ./parking-bot -backup "$work/snapshot.db"
    DB_PATH="$work/snapshot.db" ./parking-bot -check
    ;;
esac
