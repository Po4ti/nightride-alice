# Shared by the installer and uninstaller.
nightride_autostart() (
    set -eu
    mode=$1
    hook=/etc/init.d/S99znightride
    service=/data/nightride-voice/nightride-service.sh
    case "$mode" in
        enable)
            if [ ! -x "$service" ] || [ ! -x /data/nightride-voice/nightride-voice ]; then
                printf '%s\n' 'Nightride voice is not installed.' >&2
                exit 1
            fi
            ;;
        disable) if [ ! -e "$hook" ] && [ ! -L "$hook" ]; then exit 0; fi ;;
        *) exit 2 ;;
    esac

    expected=$(mktemp /tmp/nightride-init.XXXXXX)
    staged=
    restore_readonly=0
    cleanup() {
        result=$?
        trap - EXIT HUP INT TERM
        if [ -n "$staged" ]; then rm -f -- "$staged" || result=1; fi
        if [ "$restore_readonly" = 1 ] && ! mount -o remount,ro /; then
            printf '%s\n' 'Failed to return the root filesystem to read-only mode.' >&2
            result=1
        fi
        rm -f -- "$expected" || result=1
        exit "$result"
    }
    trap cleanup EXIT
    trap 'exit 1' HUP INT TERM

    cat >"$expected" <<'NIGHTRIDE_INIT'
#!/bin/sh
# Nightride voice mod boot hook.
service=/data/nightride-voice/nightride-service.sh
[ -x "$service" ] || exit 0
case "$1" in
    start)
        # A previous session may need to restore the native clock while
        # Quasar is still starting.
        for attempt in 1 2 3; do
            if sh "$service" start; then exit 0; fi
            [ -f /data/nightride-voice/clock-restore.pending ] || break
            if [ "$attempt" != 3 ]; then sleep 2; fi
        done
        exit 1
        ;;
    stop) exec sh "$service" stop ;;
esac
NIGHTRIDE_INIT
    if [ -e "$hook" ] || [ -L "$hook" ]; then
        if [ ! -f "$hook" ] || [ -L "$hook" ] || ! cmp -s "$expected" "$hook"; then
            printf 'Unexpected file at %s.\n' "$hook" >&2
            exit 1
        fi
        if [ "$mode" = enable ] && [ -x "$hook" ]; then
            printf 'Nightride autostart is already enabled at %s.\n' "$hook"
            exit 0
        fi
    fi

    mount_options=$(awk '$2 == "/" { print $4; exit }' /proc/mounts)
    case ",$mount_options," in
        *,ro,*) mount -o remount,rw /; restore_readonly=1 ;;
        *,rw,*) ;;
        *) printf '%s\n' 'Could not determine the root filesystem mount mode.' >&2; exit 1 ;;
    esac

    if [ "$mode" = enable ]; then
        if [ -f "$hook" ]; then
            chmod 755 "$hook"
        else
            staged=$(mktemp /etc/init.d/.nightride.XXXXXX)
            install -m 755 "$expected" "$staged"
            ln "$staged" "$hook"
        fi
        printf 'Enabled Nightride autostart at %s.\n' "$hook"
    else
        rm -- "$hook"
        printf 'Removed Nightride autostart from %s.\n' "$hook"
    fi
)
