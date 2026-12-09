#!/bin/bash
# run.sh <db> <outdir> <nmsg> <nopen> <migration files...>   (files are paths inside the container under /mig)
# Writers: 4 ingest clients at 20 tx/s total, 2 send clients at 6 tx/s, 2 readers at 10 tx/s; lock sampler every ~0.2 s.
set -u
DB=$1; OUT=$2; NMSG=$3; NOPEN=$4; shift 4
C=omnira-miglocks-bench
mkdir -p "$OUT"; rm -f "$OUT"/*
docker exec $C mkdir -p /out && docker exec $C sh -c 'rm -f /out/*'
D=${DUR:-600}
PGB="pgbench -U omnira -n -T $D -D nopen=$NOPEN -D nmsg=$NMSG"
W1=; W2=; W3=
if [ -z "${NOWRITERS:-}" ]; then
docker exec $C sh -c "PGAPPNAME=ingest $PGB -c 4 -j 2 -R 4 -f /bench/ingest.sql -l --log-prefix=/out/ingest $DB > /out/ingest.txt 2>&1" &
W1=$!
docker exec $C sh -c "PGAPPNAME=send $PGB -c 2 -j 1 -R 2 -f /bench/send.sql -l --log-prefix=/out/send $DB > /out/send.txt 2>&1" &
W2=$!
docker exec $C sh -c "PGAPPNAME=reader $PGB -c 2 -j 1 -R 4 -f /bench/read.sql -l --log-prefix=/out/read $DB > /out/read.txt 2>&1" &
W3=$!
fi
docker exec $C sh -c "rm -f /out/stop; while [ ! -f /out/stop ]; do psql -U omnira -d $DB -X -tA -F, -f /bench/sample.sql; sleep 0.2; done > /out/locks.csv 2>&1" &
S=$!
sleep ${WARM:-10}
date +%T.%N | cut -c1-12 > "$OUT/mig_start"
FAILED=0
for f in "$@"; do
  for attempt in $(seq 0 ${RETRY:-0}); do
    echo "== $f start $(date +%T.%N | cut -c1-12) attempt=$attempt" >> "$OUT/mig.log"
    docker exec -e PGAPPNAME=migrate $C psql -U omnira -d $DB -X -q -v ON_ERROR_STOP=1 -1 -c '\timing on' ${MIGOPTS:-} -f $f >> "$OUT/mig.log" 2>&1
    rc=$?
    echo "== $f exit=$rc end $(date +%T.%N | cut -c1-12)" >> "$OUT/mig.log"
    [ $rc = 0 ] && break
  done
  [ $rc = 0 ] || { FAILED=1; break; }
done
date +%T.%N | cut -c1-12 > "$OUT/mig_end"
sleep ${COOL:-10}
docker exec $C sh -c "touch /out/stop; pkill -INT -x pgbench"
wait $W1 $W2 $W3 $S 2>/dev/null
docker cp $C:/out/. "$OUT/" >/dev/null
echo done
