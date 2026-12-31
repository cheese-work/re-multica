/bin/bash -lc 'cat > readiness-replay.sh <<'"'"'EOF'"'"'
#!/usr/bin/env bash
set -euo pipefail
phase=$1
db_id=$(podman run --pull=never --rm -d -p 127.0.0.1::5432 docker.io/library/postgres:17)
trap '"'"'podman stop --time 3 "$db_id" >/dev/null'"'"' EXIT
db_port=$(podman port "$db_id" 5432/tcp)
for attempt in {1..25}; do
    if podman exec "$db_id" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then
        break
    fi
    sleep 1
done
podman exec "$db_id" pg_isready -h 127.0.0.1 -U postgres
export PGPORT="${db_port##*:}"
go test -race -count=1 -v ./example -run '"'"'Test(Read|Write)$'"'"' > "replay-$phase.log" 2>&1
grep -Ec '"'"'^--- PASS:'"'"' "replay-$phase.log"
EOF
bash readiness-replay.sh before'
