#!/usr/bin/env bash
# 20-second demo: an agent wipes a project and its database, `oops` brings both back.
# Runs in a throwaway folder with its own oops data folder; touches nothing else.
# Needs: oops on PATH (or OOPS_BIN), and sqlite3 or python3 for the database part.
set -euo pipefail

OOPS="${OOPS_BIN:-oops}"
DEMO="$(mktemp -d)"
trap 'rm -rf "$DEMO"' EXIT
export OOPS_HOME="$DEMO/.oops-data" NO_COLOR="${NO_COLOR:-}"
cd "$DEMO" && mkdir app && cd app && git init -q

bold() { printf '\n\033[1m%s\033[0m\n' "$*"; }
run()  { printf '\033[2m$ %s\033[0m\n' "$*"; eval "$@"; sleep "${PAUSE:-1}"; }
sql()  {
  if command -v sqlite3 >/dev/null; then sqlite3 app.db "$1"
  else python3 -c 'import sqlite3,sys; c=sqlite3.connect("app.db"); r=c.execute(sys.argv[1]).fetchall(); c.commit(); [print(*x, sep="|") for x in r]' "$1"; fi
}

bold "A small project with uncommitted work and a database"
mkdir -p src
printf 'def charge(card, amount):\n    return gateway.pay(card, amount)\n' > src/billing.py
printf 'API_KEY=sk-live-123\n' > .env
sql "create table users(name text)"
sql "insert into users values ('ada'), ('grace')"
run "ls -A; sql 'select count(*) from users'"

bold "The agent decides to 'clean up'. Its hook calls oops first:"
CMD='rm -rf src .env && sqlite3 app.db "DROP TABLE users"'
printf '{"cwd":"%s","tool_input":{"command":"%s"}}' "$PWD" "$(printf '%s' "$CMD" | sed 's/"/\\"/g')" | "$OOPS" hook claude
printf '\033[2m$ %s\033[0m\n' "$CMD"
rm -rf src .env; sql "drop table users"
run "ls -A; sql 'select count(*) from users' 2>&1 | tail -1 || true"

bold "One word:"
run "$OOPS"
run "$OOPS db restore 1 -y"
run "ls -A; cat src/billing.py; sql 'select name from users'"
bold "Files and database are back. (oops redo would undo the undo.)"
