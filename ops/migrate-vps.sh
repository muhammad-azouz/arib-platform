#!/usr/bin/env bash
# Move the Arib platform (MongoDB data + the files that live outside it) from
# this VPS to a new one.
#
# Run it ON THE OLD VPS, from the platform compose directory, with SSH access
# to the new VPS (agent forwarding is enough: `ssh -A old-vps`).
#
#   NEW_HOST=root@1.2.3.4 ./ops/migrate-vps.sh check     # preflight only, changes nothing
#   NEW_HOST=root@1.2.3.4 ./ops/migrate-vps.sh prepare   # no downtime: copy files, start empty mongo on new
#   NEW_HOST=root@1.2.3.4 ./ops/migrate-vps.sh cutover   # downtime: stop old, dump → restore, verify, start new
#   NEW_HOST=root@1.2.3.4 ./ops/migrate-vps.sh rollback  # stop new API, start old again
#
# Settings (environment variables):
#   NEW_HOST      required  ssh target of the new VPS, e.g. root@1.2.3.4
#   NEW_PORT      (unset)   ssh port of the new VPS; unset = 22 or the Port in ~/.ssh/config
#   NEW_DIR       /opt/arib/platform   compose directory on the new VPS
#                           (must already hold docker-compose.yml, plus the
#                           build contexts or images it refers to)
#   OLD_DIR       $PWD      compose directory on this (old) VPS
#   UPDATES_DIR   /srv/arib/updates    Velopack feed, same path on both
#   BACKUP_DIR    /var/backups/arib    where the dump archive is kept on the old VPS
#   APP_SERVICES  "api admin console"  services stopped on old / started on new
#   FORCE         0         1 = allow restoring over a non-empty database on new
#   COMPOSE_ENV_FILE  api/.env  env file compose interpolates MONGO_* from (on both sides)
#
# Mongo credentials are never passed through this script: each side uses the
# MONGO_INITDB_* variables already set inside its own mongodb container.

set -euo pipefail

NEW_HOST="${NEW_HOST:-}"
NEW_PORT="${NEW_PORT:-}"
NEW_DIR="${NEW_DIR:-/opt/arib/platform}"
OLD_DIR="${OLD_DIR:-$PWD}"
UPDATES_DIR="${UPDATES_DIR:-/srv/arib/updates}"
BACKUP_DIR="${BACKUP_DIR:-/var/backups/arib}"
APP_SERVICES="${APP_SERVICES:-api admin console}"
FORCE="${FORCE:-0}"
MONGO_VOLUME="platform_mongo_data" # external volume named in docker-compose.yml

# docker-compose.yml interpolates ${MONGO_USER}/${MONGO_PASS}/${MONGO_DB}. Compose
# only reads a .env next to the compose file by itself; ours live in api/.env, so
# every compose call names it. Set COMPOSE_ENV_FILE= (empty) to fall back to the default.
COMPOSE_ENV_FILE="${COMPOSE_ENV_FILE-api/.env}"
DC="docker compose${COMPOSE_ENV_FILE:+ --env-file $COMPOSE_ENV_FILE}"

# NEW_HOST may be a Host alias from ~/.ssh/config (key, user, port); only pass -p
# when NEW_PORT is set, so it never overrides that alias's Port.
SSH_OPTS=(-o BatchMode=yes -o ServerAliveInterval=15)
[[ -n $NEW_PORT ]] && SSH_OPTS=(-p "$NEW_PORT" "${SSH_OPTS[@]}")

# --- output -------------------------------------------------------------------

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m ok\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m !!\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERR\033[0m %s\n' "$*" >&2; exit 1; }

# --- running things on each side ------------------------------------------------

# run_on old|new "<shell command>" — runs in that side's compose directory.
run_on() {
  local side=$1 cmd=$2
  if [[ $side == old ]]; then
    (cd "$OLD_DIR" && bash -c "$cmd")
  else
    ssh "${SSH_OPTS[@]}" "$NEW_HOST" "cd $(printf %q "$NEW_DIR") && $cmd"
  fi
}

# in_mongo old|new '<sh command>' — runs inside the mongodb container, where
# $MONGO_INITDB_ROOT_USERNAME / _PASSWORD / _DATABASE are set.
in_mongo() {
  local side=$1 inner=$2
  run_on "$side" "$DC exec -T mongodb sh -c $(printf %q "$inner")"
}

AUTH='-u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin'

# "<collection> <count>" per line, sorted — the fingerprint compared after restore.
# collection_counts old|new [epoch seconds]: with a time, documents that a TTL
# index deletes before then are not counted. Mongo deletes those by itself on
# both sides, at its own moment, so their number may differ after a good restore.
collection_counts() {
  # One line on purpose: a newline would make `printf %q` emit bash-only $'…'
  # quoting, which a non-bash login shell on the new VPS cannot parse.
  local js='const until = '"${2:-0}"'; const d = db.getSiblingDB(process.env.MONGO_INITDB_DATABASE); d.getCollectionNames().sort().forEach(c => { const ttl = d.getCollection(c).getIndexes().filter(i => i.expireAfterSeconds >= 0).map(i => { const f = Object.keys(i.key)[0]; return {$or: [{[f]: {$gt: new Date((until - i.expireAfterSeconds) * 1000)}}, {[f]: {$not: {$type: "date"}}}]}; }); print(c + " " + d.getCollection(c).countDocuments(until && ttl.length ? {$and: ttl} : {})); })'
  in_mongo "$1" "mongosh --quiet $AUTH --eval '$js'"
}

mongo_version() { in_mongo "$1" "mongosh --quiet $AUTH --eval 'db.version()'"; }

# drop_extra_collections "<name> <count> lines of old" — removes from the new
# database what old does not have. mongorestore --drop replaces only the
# collections in the dump, so anything else would stay and fail the comparison.
drop_extra_collections() {
  local keep js
  keep=$(awk '{printf "%s\"%s\"", (NR > 1 ? ", " : ""), $1}' <<<"$1")
  [[ -n $keep ]] || die "could not list the old collections; nothing was dropped on new"
  js='const keep = ['"$keep"']; const d = db.getSiblingDB(process.env.MONGO_INITDB_DATABASE); d.getCollectionNames().filter(c => !keep.includes(c)).forEach(c => { d.getCollection(c).drop(); print("dropped " + c); })'
  in_mongo new "mongosh --quiet $AUTH --eval '$js'"
}

wait_mongo_healthy() {
  # Asked by container name, not localhost: on an empty volume the image first
  # runs a temporary mongod that listens on localhost only, and then restarts.
  local side=$1
  for _ in $(seq 1 30); do
    if in_mongo "$side" "mongosh --quiet --host \"\$HOSTNAME\" --eval 'db.adminCommand({ping:1}).ok'" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  die "mongodb on $side did not become ready"
}

wait_api_healthy() {
  local side=$1
  for _ in $(seq 1 30); do
    if run_on "$side" "$DC exec -T api wget -qO- http://localhost:8080/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 3
  done
  return 1
}

docker_access_hint() { # docker_access_hint old|new <user>
  printf '%s VPS: user "%s" cannot use Docker (permission denied on /var/run/docker.sock).\n' "$1" "$2"
  printf '    Fix: sudo usermod -aG docker %s   then log out and back in (check with: docker ps)\n' "$2"
  printf '    Or run as root. Under sudo keep the SSH agent: sudo --preserve-env=SSH_AUTH_SOCK,NEW_HOST,NEW_DIR %s ...' "$0"
}

rsync_to_new() { # rsync_to_new <src> <dest-on-new> [extra rsync args]
  local src=$1 dest=$2; shift 2
  rsync -az "$@" -e "ssh ${SSH_OPTS[*]}" "$src" "$NEW_HOST:$dest"
}

# --- steps ----------------------------------------------------------------------

preflight() {
  log "Preflight"
  [[ -n $NEW_HOST ]] || die "set NEW_HOST (e.g. NEW_HOST=root@1.2.3.4)"
  [[ -f $OLD_DIR/docker-compose.yml ]] || die "no docker-compose.yml in OLD_DIR=$OLD_DIR (run from the platform directory or set OLD_DIR)"
  command -v rsync >/dev/null || die "rsync is not installed on the old VPS"

  [[ -f $OLD_DIR/api/.env ]] || die "missing $OLD_DIR/api/.env"
  docker info >/dev/null 2>&1 || die "$(docker_access_hint old "$(id -un)")"
  run_on old "$DC ps --status running --services 2>/dev/null | grep -qx mongodb" \
    || die "mongodb is not running in $OLD_DIR (checked with: $DC ps)"
  mkdir -p "$BACKUP_DIR" 2>/dev/null && [[ -w $BACKUP_DIR ]] \
    || die "cannot write BACKUP_DIR=$BACKUP_DIR — set BACKUP_DIR to a folder you own (e.g. BACKUP_DIR=\$HOME/arib-backups)"
  # What matters is that the RUNNING mongo container has credentials, whichever
  # way compose got them when it was started.
  in_mongo old '[ -n "$MONGO_INITDB_ROOT_USERNAME" ] && [ -n "$MONGO_INITDB_DATABASE" ]' \
    || die "old mongodb container has no MONGO_INITDB_ROOT_USERNAME/DATABASE set — this script needs them to authenticate"
  [[ -d $OLD_DIR/api/keys ]] && [[ -n $(ls -A "$OLD_DIR/api/keys") ]] \
    || die "missing or empty $OLD_DIR/api/keys — the license-signing keys must exist before migrating"
  [[ -d $UPDATES_DIR ]] || warn "$UPDATES_DIR does not exist on old VPS — no update feed will be copied"
  # rsync runs as you: everything it copies must be readable.
  local unreadable
  unreadable=$(find "$OLD_DIR/api/.env" "$OLD_DIR/api/keys" ${UPDATES_DIR:+$( [[ -d $UPDATES_DIR ]] && echo "$UPDATES_DIR")} \
    \( ! -readable -o \( -type d ! -executable \) \) -print 2>/dev/null | head -5)
  [[ -z $unreadable ]] || die "$(printf 'cannot read on old VPS (as %s):\n%s\n    Fix: sudo chown -R %s: %s/api/keys; sudo chmod -R a+rX %s' \
    "$(id -un)" "$(sed 's/^/      /' <<<"$unreadable")" "$(id -un)" "$OLD_DIR" "$UPDATES_DIR")"
  ok "old: compose dir, api/.env, api/keys, mongo credentials present"

  local ssh_err
  if ! ssh_err=$(run_on new "true" 2>&1); then
    printf '%s\n' "$ssh_err" | sed 's/^/     ssh: /' >&2
    die "cannot ssh to $NEW_HOST without a password. If you set up a Host alias in ~/.ssh/config, pass it: NEW_HOST=<alias>. Test with: ssh -o BatchMode=yes $NEW_HOST true"
  fi
  run_on new "command -v docker >/dev/null && docker compose version >/dev/null" \
    || die "docker / docker compose missing on new VPS"
  run_on new "docker info >/dev/null 2>&1" || die "$(docker_access_hint new "${NEW_HOST%@*}")"
  run_on new "command -v rsync >/dev/null" || die "rsync is not installed on the new VPS"
  run_on new "test -f docker-compose.yml" || die "no docker-compose.yml in NEW_DIR=$NEW_DIR on new VPS"
  run_on new "test -w . && mkdir -p api/keys && test -w api" \
    || die "NEW_DIR=$NEW_DIR on new VPS is not writable by the ssh user — sudo chown -R <user>: $NEW_DIR"
  run_on new "mkdir -p $(printf %q "$UPDATES_DIR") 2>/dev/null && test -w $(printf %q "$UPDATES_DIR")" \
    || die "$UPDATES_DIR on new VPS is not writable by the ssh user — sudo mkdir -p $UPDATES_DIR && sudo chown -R <user>: $UPDATES_DIR"
  ok "new: ssh, docker, rsync, compose file, writable NEW_DIR and UPDATES_DIR"

  wait_mongo_healthy old
  ok "old: mongodb $(mongo_version old) up"
  log "Data on old: $(collection_counts old | awk '{n+=$2; c++} END {print c+0 " collections, " n+0 " documents"}')"
}

copy_files() {
  log "Copying files to new VPS (existing files there are kept as *.pre-migrate)"
  run_on new "mkdir -p api/keys $(printf %q "$UPDATES_DIR")"
  if [[ -f $OLD_DIR/.env ]]; then
    rsync_to_new "$OLD_DIR/.env" "$NEW_DIR/.env" --backup --suffix=.pre-migrate
  fi
  rsync_to_new "$OLD_DIR/api/.env"  "$NEW_DIR/api/.env"  --backup --suffix=.pre-migrate
  rsync_to_new "$OLD_DIR/api/keys/" "$NEW_DIR/api/keys/" --backup --suffix=.pre-migrate
  ok "env files, api/keys"
  if [[ -d $UPDATES_DIR ]]; then
    rsync_to_new "$UPDATES_DIR/" "$UPDATES_DIR/" --delete
    ok "update feed $UPDATES_DIR ($(du -sh "$UPDATES_DIR" | cut -f1))"
  fi
}

start_new_mongo() {
  log "Starting mongodb on new VPS"
  # Mongo creates its root user only on the first start of an empty volume, so
  # the credentials must resolve now, not after.
  if run_on new "$DC config -q 2>&1 | grep -q 'variable is not set'"; then
    die "on new VPS docker-compose.yml has unset variables (MONGO_USER/MONGO_PASS/MONGO_DB?) — provide them before starting mongo"
  fi
  run_on new "docker volume create $MONGO_VOLUME >/dev/null && $DC up -d mongodb"
  wait_mongo_healthy new
  # Fails here (auth error) if the volume was initialised earlier with other credentials.
  local v_old v_new
  v_old=$(mongo_version old); v_new=$(mongo_version new)
  ok "new: mongodb $v_new up, credentials accepted (old is $v_old)"
  [[ ${v_old%%.*} == "${v_new%%.*}" ]] || warn "major versions differ ($v_old → $v_new); mongodump/restore handles this, but test the app"
}

check_new_db_empty() {
  local counts
  counts=$(collection_counts new)
  if [[ -n $counts ]]; then
    if [[ $FORCE == 1 ]]; then
      warn "database on new is not empty; FORCE=1 so it will be overwritten (--drop)"
    else
      printf '%s\n' "$counts" >&2
      die "database on new VPS already has data (above). Re-run with FORCE=1 to overwrite it."
    fi
  fi
}

confirm() {
  printf '\n\033[1mThis stops [%s] on the old VPS (%s), so the platform is down until DNS points\nat the new one. POS devices keep working offline meanwhile.\033[0m\n' "$APP_SERVICES" "$(hostname)"
  read -r -p 'Type "migrate" to continue: ' answer
  [[ $answer == migrate ]] || die "aborted"
}

cutover() {
  preflight
  start_new_mongo
  check_new_db_empty
  confirm

  log "Stopping [$APP_SERVICES] on old VPS"
  run_on old "$DC stop $APP_SERVICES"

  mkdir -p "$BACKUP_DIR"
  local archive
  archive="$BACKUP_DIR/arib-$(date +%Y%m%d-%H%M%S).archive.gz"
  log "Dumping old database → $archive"
  in_mongo old "mongodump $AUTH --db \"\$MONGO_INITDB_DATABASE\" --archive --gzip --quiet" > "$archive"
  [[ -s $archive ]] || die "dump is empty — old services are stopped; run '$0 rollback' to start them again"
  ok "dump $(du -h "$archive" | cut -f1)"

  copy_files # final sync: anything that changed since `prepare`

  if [[ $FORCE == 1 ]]; then
    log "Removing collections on new that old does not have"
    drop_extra_collections "$(collection_counts old)"
  fi

  log "Restoring into new database"
  in_mongo new "mongorestore $AUTH --archive --gzip --drop --quiet" < "$archive"

  log "Verifying per-collection document counts"
  # One hour ahead, so nothing expires between the two counts, also when the
  # clocks of the two servers differ a little.
  local old_counts new_counts until
  until=$(($(date +%s) + 3600))
  old_counts=$(collection_counts old "$until")
  new_counts=$(collection_counts new "$until")
  if [[ $old_counts != "$new_counts" ]]; then
    diff <(printf '%s\n' "$old_counts") <(printf '%s\n' "$new_counts") >&2 || true
    die "counts differ (old < > new). New stack NOT started. Old is stopped: '$0 rollback' brings it back."
  fi
  printf '%s\n' "$new_counts" | sed 's/^/     /'
  ok "all $(printf '%s\n' "$new_counts" | wc -l | tr -d ' ') collections match"

  log "Starting full stack on new VPS"
  run_on new "$DC up -d"
  if wait_api_healthy new; then
    ok "new API healthy"
  else
    die "new API did not pass /healthz — check 'docker compose logs api' on new. Old is stopped: '$0 rollback' brings it back."
  fi

  cat <<EOF

$(printf '\033[1;32mMigration done.\033[0m')
  Backup archive (keep it): $archive
  Next:
    1. Check on the new VPS: admin login, console login, one device license check.
    2. Point DNS (and the reverse proxy / TLS) at the new VPS.
    3. Leave the old VPS as is (app stopped, mongodb still running) for a few days.
  If something is wrong before DNS moves: $0 rollback
EOF
}

prepare() {
  preflight
  copy_files
  start_new_mongo
  check_new_db_empty
  # Build now, while the old stack is still serving, so cutover's `up -d` only starts containers.
  log "Building images on new VPS (old keeps running)"
  run_on new "$DC build"
  ok "images built"
  ok "prepared — run '$0 cutover' when ready (it re-syncs files and copies the data)"
}

rollback() {
  [[ -n $NEW_HOST ]] || die "set NEW_HOST"
  log "Stopping [$APP_SERVICES] on new VPS"
  run_on new "$DC stop $APP_SERVICES" || warn "could not stop services on new VPS"
  log "Starting [$APP_SERVICES] on old VPS"
  run_on old "$DC start $APP_SERVICES"
  if wait_api_healthy old; then ok "old API healthy — DNS should still point here"; else die "old API not healthy — check 'docker compose logs api'"; fi
}

case "${1:-}" in
  check)    preflight; ok "preflight passed" ;;
  prepare)  prepare ;;
  cutover)  cutover ;;
  rollback) rollback ;;
  *) sed -n '2,27p' "$0" | sed 's/^# \{0,1\}//'; exit 1 ;;
esac
