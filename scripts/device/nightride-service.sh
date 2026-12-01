#!/bin/sh
set -eu

directory=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
binary=$directory/nightride-voice
pid_file=$directory/service.pid
log_file=$directory/service.log
umask 077

if ! [ -x "$binary" ]; then
    printf '%s\n' 'nightride-voice binary is missing.' >&2
    exit 1
fi

running() {
    [ -r "$pid_file" ] || return 1
    IFS= read -r pid <"$pid_file" || return 1
    case "$pid" in
        ''|0|*[!0-9]*) return 1 ;;
    esac
    [ "$binary" -ef "/proc/$pid/exe" ]
}

restore_clock() {
    if [ -f "$directory/clock-restore.pending" ]; then
        "$binary" -restore-clock 8>&-
    fi
}

wait_for_recovery() { (
    flock -x 8
    restore_clock
) 8>"$directory/service.recovery.lock"; }

case ${1:-status} in
    start)
        exec 9>"$directory/service.lock"
        flock -x 9
        if running; then
            printf 'Nightride voice service already running (PID %s).\n' "$pid"
            exit 0
        fi
        wait_for_recovery
        nohup sh "$directory/nightride-service.sh" supervise </dev/null >>"$log_file" 2>&1 9>&- &
        sleep 1
        if ! running; then
            printf 'Startup failed. See %s\n' "$log_file" >&2
            exit 1
        fi
        printf 'Nightride voice service started (PID %s).\n' "$pid"
        ;;
    supervise)
        exec 8>"$directory/service.recovery.lock"
        flock -x 8
        "$binary" 8>&- &
        pid=$!
        printf '%s\n' "$pid" >"$pid_file"
        result=0
        wait "$pid" || result=$?
        if [ -f "$directory/clock-restore.pending" ]; then
            sleep 1
            restore_clock
        fi
        exit "$result"
        ;;
    stop)
        exec 9>"$directory/service.lock"
        flock -x 9
        if ! running; then
            wait_for_recovery
            printf '%s\n' 'Nightride voice service is stopped.'
            exit 0
        fi
        kill -TERM "$pid"
        for attempt in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
            if ! running; then
                wait_for_recovery
                printf '%s\n' 'Nightride voice service stopped.'
                exit 0
            fi
            sleep 1
        done
        printf '%s\n' 'Nightride voice service did not stop in time.' >&2
        exit 1
        ;;
    status)
        if running; then
            printf 'Nightride voice service is running (PID %s).\n' "$pid"
        else
            printf '%s\n' 'Nightride voice service is stopped.'
            exit 1
        fi
        ;;
    *) printf '%s\n' 'Usage: nightride-service.sh {start|stop|status}' >&2; exit 2 ;;
esac
