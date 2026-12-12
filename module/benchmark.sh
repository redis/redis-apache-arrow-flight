#!/bin/sh
set -eu

export REDIS_URI=redis://127.0.0.1:6379/0
export FLIGHT_LISTEN=127.0.0.1:8815
export FLIGHT_BENCH_ADDR="$FLIGHT_LISTEN"
reps=${1:-3}
duration=${2:-20x}
scratch=$(mktemp -d)
redis_pid=
flight_pid=

stop_servers() {
    if [ -n "$flight_pid" ]; then
        kill "$flight_pid" 2>/dev/null || true
        wait "$flight_pid" || true
        flight_pid=
    fi
    if [ -n "$redis_pid" ]; then
        kill "$redis_pid" 2>/dev/null || true
        wait "$redis_pid" || true
        redis_pid=
    fi
}

trap 'stop_servers; rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM

wait_for() {
    for _ in $(seq 1 100); do
        if "$@" >/dev/null 2>&1; then
            return
        fi
        sleep 0.1
    done
    cat "$scratch"/*.log >&2
    return 1
}

run_case() {
    mode=$1
    trial=$2
    set -- --bind 127.0.0.1 --save "" --appendonly no --dir "$scratch"
    if [ "$mode" = module ]; then
        set -- "$@" --loadmodule /bench/redis-flight-module.so 8815
    fi
    redis-server "$@" >"$scratch/redis.log" 2>&1 &
    redis_pid=$!
    wait_for redis-cli ping
    if [ "$mode" = standalone ]; then
        /bench/redis-flight-server >"$scratch/flight.log" 2>&1 &
        flight_pid=$!
    fi
    wait_for /bench/redis-flight-server -healthcheck
    printf '\nmode=%s trial=%s\n' "$mode" "$trial"
    if [ "$trial" -eq 1 ]; then
        FLIGHT_EXPECT_MODULE="$mode" /bench/dataset-bench -test.run '^TestExternalFlightDatasets$'
    fi
    /bench/dataset-bench -test.run '^$' -test.bench '^BenchmarkDataset' -test.benchtime "$duration"
    stop_servers
}

redis-server --version
for trial in $(seq 1 "$reps"); do
    if [ "$((trial % 2))" -eq 1 ]; then
        run_case standalone "$trial"
        run_case module "$trial"
    else
        run_case module "$trial"
        run_case standalone "$trial"
    fi
done
