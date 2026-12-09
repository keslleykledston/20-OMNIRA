#!/usr/bin/env bash
# LOCAL SIMULATION stack for the WAHA group homologation roteiro — NOT the real homologation.
#
#   scripts/waha-homologation/sim/stack.sh up      disposable Postgres + NATS (labelled containers, loopback ports), migrations + dev seed,
#                                                  SIMULATED WAHA (fake-waha.py) + SIMULATED clamd, real api + worker binaries of THIS tree
#   scripts/waha-homologation/sim/stack.sh down    stop the processes, remove the containers AND their volumes
#
# State lives in $SIM_DIR (default: a fresh dir under ${TMPDIR:-/tmp}); nothing touches a running OMNIRA, the production database or a
# real WAHA: every address is 127.0.0.1, the WAHA is the fake one, and the worker runs with OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST.
# Every secret is random per run and kept in mode-600 files inside $SIM_DIR.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
SIM_DIR=${SIM_DIR:?set SIM_DIR to a directory outside the repository}
mkdir -p "$SIM_DIR"; chmod 700 "$SIM_DIR"
RUN=${SIM_RUN:-waha-sim-$$}
PG=omnira-test-pg-$RUN; NATS=omnira-test-nats-$RUN
GROUP_JID=${SIM_GROUP_JID:-120363000000000077@g.us}
# validated before it is written into any env file (the files are read literally below, never sourced)
[[ $GROUP_JID =~ ^[0-9]{5,20}(-[0-9]{1,20})?@g\.us$ ]] || { echo "SIM_GROUP_JID must look like <digits>@g.us" >&2; exit 2; }
OTHER_GROUP_JID=120363000000000078@g.us
PART_A=+5511988880001; PART_B=+5511988880002

free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
rnd() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }

up() {
  [ -f "$SIM_DIR/state.env" ] && { echo "already up ($SIM_DIR/state.env)"; return 0; }
  local key; key=$(rnd 32)
  docker run -d --name "$PG" --label com.omnira.integration-test=true --label "com.omnira.integration-test.run=$RUN" \
    -e POSTGRES_USER=omnira -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=postgres -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
  docker run -d --name "$NATS" --label com.omnira.integration-test=true --label "com.omnira.integration-test.run=$RUN" \
    -p 127.0.0.1::4222 nats:2.10-alpine -js >/dev/null
  for _ in $(seq 1 240); do [ "$(docker logs "$PG" 2>&1 | grep -c 'database system is ready to accept connections')" -ge 2 ] && break; sleep 0.5; done
  local pgport nport; pgport=$(docker port "$PG" 5432/tcp | head -1 | cut -d: -f2); nport=$(docker port "$NATS" 4222/tcp | head -1 | cut -d: -f2)
  docker exec "$PG" psql -U omnira -d postgres -X -q -c "CREATE DATABASE omnira_sim" >/dev/null
  # measure: the session-context guard logs instead of refusing (the sim seeds fixtures as the owner); the code paths are the same.
  docker run --rm --network "container:$PG" -v "$REPO/migrations:/migrations:ro" -v "$REPO/tools:/tools:ro" \
    -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=omnira_sim -e OMNIRA_SESSION_CTX_KEY="$key" -e SESSION_CTX_MODE=measure \
    postgres:16-alpine sh /tools/migrate-sql.sh up | tail -1
  docker exec "$PG" psql -U omnira -d postgres -X -q -c "GRANT CONNECT ON DATABASE omnira_sim TO omnira_app" >/dev/null
  docker exec -i "$PG" psql -U omnira -d omnira_sim -X -q -v ON_ERROR_STOP=1 <"$REPO/tools/seed-dev.sql" >/dev/null
  # the homologation marker, exactly as the doc's one-time setup (the preflight requires it through both connections)
  marker=$(python3 -c 'import uuid; print(uuid.uuid4())')
  docker exec -i "$PG" psql -U omnira -d omnira_sim -X -q -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE SCHEMA omnira_homolog;
CREATE TABLE omnira_homolog.marker (id uuid PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT now());
INSERT INTO omnira_homolog.marker (id) VALUES ('$marker');
GRANT USAGE ON SCHEMA omnira_homolog TO omnira_app;
GRANT SELECT ON omnira_homolog.marker TO omnira_app;
SQL

  local apiport wahaport clamport wahakey ctl credkey
  apiport=$(free_port); wahaport=$(free_port); clamport=$(free_port)
  wahakey=$(rnd 24); ctl=$(rnd 24); credkey=$(head -c 32 /dev/urandom | base64)
  mkdir -p "$SIM_DIR/media" "$SIM_DIR/logs"
  # the allowlist: ONLY the test group and the 2 authorized participants
  local allow="$GROUP_JID,$PART_A,$PART_B"
  umask 077
  cat >"$SIM_DIR/common.env" <<EOF
OMNIRA_ENV=test
OMNIRA_AUTH_MODE=mock
OMNIRA_DEV_AUTH_ENABLED=true
OMNIRA_DATABASE_URL=postgres://omnira_app:omnira_app@127.0.0.1:$pgport/omnira_sim?sslmode=disable
OMNIRA_SESSION_CTX_KEY=$key
OMNIRA_NATS_URL=nats://127.0.0.1:$nport
OMNIRA_CREDENTIALS_KEY=$credkey
OMNIRA_WAHA_ENABLED=true
OMNIRA_WAHA_BASE_URL=http://127.0.0.1:$wahaport
OMNIRA_WAHA_API_KEY=$wahakey
OMNIRA_WAHA_ENGINE=GOWS
OMNIRA_PUBLIC_BASE_URL=http://127.0.0.1:$apiport
OMNIRA_GROUP_CONVERSATIONS_ENABLED=true
OMNIRA_WORKSPACE_OPS_ENABLED=true
OMNIRA_HUB_API_ENABLED=true
OMNIRA_HUB_SERVE_ENABLED=true
OMNIRA_SERVICE_CONTEXT_ENABLED=true
OMNIRA_OUTBOUND_MEDIA_ENABLED=true
OMNIRA_MEDIA_DIR=$SIM_DIR/media
OMNIRA_CLAMAV_ADDR=127.0.0.1:$clamport
EOF
  { cat "$SIM_DIR/common.env"; echo "OMNIRA_HTTP_ADDR=127.0.0.1:$apiport"; } >"$SIM_DIR/api.env"
  { cat "$SIM_DIR/common.env"; echo "OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=$allow"; echo "OMNIRA_HUB_PROJECTOR_ENABLED=true"; echo "OMNIRA_HUB_PROJECTOR_INTERVAL_SECONDS=3"; } >"$SIM_DIR/worker.env"
  cat >"$SIM_DIR/fake.env" <<EOF
FAKE_WAHA_API_KEY=$wahakey
FAKE_WAHA_CONTROL_TOKEN=$ctl
FAKE_WAHA_LISTEN=127.0.0.1:$wahaport
FAKE_WAHA_GROUPS=[{"JID":"$GROUP_JID","Name":"Grupo de Teste (simulado)","ParticipantCount":3},{"JID":"$OTHER_GROUP_JID","Name":"Outro grupo (simulado)","ParticipantCount":5}]
FAKE_WAHA_GROUP_DEVICE_ACK=1
FAKE_CLAMD_LISTEN=127.0.0.1:$clamport
EOF
  local bin="$SIM_DIR/bin"; mkdir -p "$bin"
  (cd "$REPO" && GOFLAGS=-buildvcs=false go build -o "$bin/" ./apps/api/cmd/omnira-api ./apps/worker/cmd/omnira-worker)
  start fake-waha "$SIM_DIR/fake.env" python3 "$HERE/fake-waha.py"
  start fake-clamd "$SIM_DIR/fake.env" python3 "$HERE/fake-clamd.py"
  start api "$SIM_DIR/api.env" "$bin/omnira-api"
  start worker "$SIM_DIR/worker.env" "$bin/omnira-worker"
  for _ in $(seq 1 120); do curl -sf "http://127.0.0.1:$apiport/healthz" >/dev/null 2>&1 && break; sleep 0.5; done
  curl -sf "http://127.0.0.1:$apiport/healthz" >/dev/null || { echo "api did not become healthy; see $SIM_DIR/logs/api.log"; exit 1; }
  cat >"$SIM_DIR/state.env" <<EOF
SIM_RUN=$RUN
SIM_PG=$PG
SIM_NATS=$NATS
SIM_PG_PORT=$pgport
SIM_DB_MARKER=$marker
SIM_API=http://127.0.0.1:$apiport
SIM_WAHA=http://127.0.0.1:$wahaport
SIM_WAHA_KEY=$wahakey
SIM_CONTROL=$ctl
SIM_GROUP_JID=$GROUP_JID
SIM_OTHER_GROUP_JID=$OTHER_GROUP_JID
SIM_PART_A=$PART_A
SIM_PART_B=$PART_B
SIM_REPO=$REPO
EOF
  echo "sim stack up: $SIM_DIR (api http://127.0.0.1:$apiport, SIMULATED WAHA http://127.0.0.1:$wahaport)"
}

# envfile_args FILE: its KEY=VALUE lines as literal env(1) arguments — no shell expansion, no command substitution, nothing executed.
envfile_args() {
  local line
  ENV_ARGS=()
  while IFS= read -r line || [ -n "$line" ]; do
    [[ $line =~ ^[A-Za-z_][A-Za-z0-9_]*= ]] && ENV_ARGS+=("$line")
  done <"$1"
}
state() { sed -n "s/^$1=//p" "$SIM_DIR/state.env" | head -1; }

start() { # name envfile cmd...
  local name=$1 envf=$2; shift 2
  envfile_args "$envf"
  env -i PATH="$PATH" HOME="$HOME" "${ENV_ARGS[@]}" "$@" >"$SIM_DIR/logs/$name.log" 2>&1 &
  echo $! >"$SIM_DIR/$name.pid"
}

restart_worker() {
  kill "$(cat "$SIM_DIR/worker.pid")" 2>/dev/null || true; sleep 1
  start worker "$SIM_DIR/worker.env" "$SIM_DIR/bin/omnira-worker"
}

down() {
  for n in worker api fake-clamd fake-waha; do
    [ -f "$SIM_DIR/$n.pid" ] && kill "$(cat "$SIM_DIR/$n.pid")" 2>/dev/null || true
    rm -f "$SIM_DIR/$n.pid"
  done
  if [ -f "$SIM_DIR/state.env" ]; then
    docker rm -fv "$(state SIM_PG)" "$(state SIM_NATS)" >/dev/null 2>&1 || true
    rm -f "$SIM_DIR/state.env"
  fi
  echo "sim stack down"
}

case ${1:-} in
  up) up ;;
  down) down ;;
  restart-worker) restart_worker ;;
  *) echo "usage: $0 up|down|restart-worker" >&2; exit 2 ;;
esac
