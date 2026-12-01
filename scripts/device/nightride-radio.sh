#!/bin/sh

if [ "$#" -gt 1 ]; then
    printf '%s\n' 'Usage: nightride-radio.sh [station]' >&2
    exit 2
fi
station=${1:-chillsynth}
case "$station" in
    nightride|chillsynth|datawave|spacesynth|darksynth|horrorsynth|ebsm) ;;
    *) printf 'Unknown Nightride station: %s\n' "$station" >&2; exit 2 ;;
esac

cd /system/vendor/quasar || exit 1

pcm_status=/proc/asound/card0/pcm0p/sub0/status
if [ "${NIGHTRIDE_WAIT_AUDIO:-0}" = 1 ]; then
    for attempt in 1 2 3; do
        if grep -qx closed "$pcm_status"; then break; fi
        sleep 1
    done
fi
if ! grep -qx closed "$pcm_status"; then
    printf '%s\n' 'The speaker is busy. Stop the current playback and try again.' >&2
    exit 1
fi

alsa_config=$(mktemp /tmp/nightride-alsa.XXXXXX) || exit 1
trap 'rm -f "$alsa_config"' EXIT

# Keep the station's Master volume while bypassing its dmix PCM.
cat >"$alsa_config" <<'ALSA' || exit 1
</usr/share/alsa/alsa.conf>
pcm.nightride {
    type softvol
    min_dB -60.0
    slave.pcm "plughw:0,0"
    control {
        name "Master Playback Volume"
        card 0
    }
}
ALSA

player=
stop() {
    trap '' HUP INT TERM
    if [ -n "$player" ]; then
        kill -TERM "$player" 2>/dev/null
        wait "$player" 2>/dev/null
    fi
    exit "$1"
}

trap 'stop 129' HUP
trap 'stop 130' INT
trap 'stop 143' TERM

pipeline="souphttpsrc location=https://stream.nightride.fm/$station.mp3 iradio-mode=false ssl-strict=false timeout=15 ! decodebin ! audioconvert ! audioresample ! audio/x-raw,format=S16LE,rate=48000,channels=2"
if [ "${NIGHTRIDE_EQUALIZER_FD:-}" = 3 ]; then
    pipeline="$pipeline ! tee name=audio audio. ! queue max-size-time=100000000 ! alsasink device=nightride audio. ! queue leaky=downstream max-size-time=100000000 max-size-buffers=0 max-size-bytes=0 ! fdsink fd=3 sync=false async=false"
else
    pipeline="$pipeline ! alsasink device=nightride"
fi

ALSA_CONFIG_PATH="$alsa_config" GST_DEBUG="${GST_DEBUG:-*:2}" \
    LD_LIBRARY_PATH=/system/vendor/quasar:libs \
    ./maind --gst-launch "$pipeline" &
player=$!
wait "$player"
