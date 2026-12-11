#!/system/bin/sh
# Fork update from the panel. Bridge starts this script in its own session and
# answers the panel; the script outlives Bridge, which it restarts.
#   $1 stage dir with the new files   $2 Bridge executable   $3 data dir
#   $4 version now                    $5 version wanted      $6 install|rollback
# The running set is saved to rollback/ first. If the new Bridge does not come
# up within a minute, the saved set goes back. Settings are never touched.
S=$1; EXE=$2; D=$3; FROM=$4; TO=$5; KIND=$6
BB=/vendor/xbin/busybox
ST=$D/update/state.json
R=$D/rollback
SIDE="led-painter screen-painter watchdog.sh"

state() {
    printf '{"phase":"%s","kind":"%s","from":"%s","to":"%s","at":%s,"message":"%s"}\n' \
        "$1" "$KIND" "$FROM" "$TO" "$(date +%s)" "$2" > "$ST.tmp" && mv -f "$ST.tmp" "$ST"
    echo "$(date '+%F %T') $KIND $FROM -> $TO: $1 $2"
}

# Side files: write next to them and rename, so a running led-painter or the
# watchdog keeps its old file until it starts again.
put_side() {
    for f in $SIDE; do
        [ -f "$1/$f" ] || continue
        mode=755; [ "$f" = watchdog.sh ] && mode=700
        cp "$1/$f" "$D/.$f.new" && chmod $mode "$D/.$f.new" && mv -f "$D/.$f.new" "$D/$f" || return 1
    done
    # The watchdog starts led-painter again within ten seconds.
    [ -f "$1/led-painter" ] && kill $(pidof led-painter) 2>/dev/null
    return 0
}

# Bridge may sit on a read-only partition (/odm on the Station Max). It must
# be stopped before the partition can go back to read-only.
put_bridge() {
    ro=0
    case "$EXE" in
    /odm/*) grep -q ' /odm [^ ]* ro[, ]' /proc/mounts && ro=1 ;;
    esac
    [ $ro = 1 ] && { mount -o remount,rw /odm || return 1; }
    rm -f "$EXE"
    kill $(pidof quasar-bridge) 2>/dev/null
    sleep 1
    cp "$1" "$EXE" && chmod 755 "$EXE"; ok=$?
    sync
    [ $ro = 1 ] && mount -o remount,ro /odm
    return $ok
}

# Up means: the process runs, /healthz answers and its start line names the version.
healthy() {
    i=0
    while [ $i -lt 20 ]; do
        sleep 3; i=$((i + 1))
        pidof quasar-bridge >/dev/null || continue
        $BB wget -q -O /dev/null -T 3 http://127.0.0.1:8444/healthz 2>/dev/null ||
            $BB wget -q -O /dev/null -T 3 http://127.0.0.1:8443/healthz 2>/dev/null || continue
        grep '"quasar-bridge starting"' "$D/bridge.log" | tail -1 | grep -q "\"$1\"" && return 0
    done
    return 1
}

# Let the panel get its answer before Bridge goes away.
sleep 3
state saving
rm -rf "$R.new"; mkdir -p "$R.new"
if ! cp "$EXE" "$R.new/quasar-bridge"; then
    rm -rf "$R.new" "$S"
    state failed "не удалось сохранить текущую версию, ничего не меняли"
    exit 1
fi
for f in $SIDE; do [ -f "$D/$f" ] && cp -p "$D/$f" "$R.new/$f"; done
echo "$FROM" > "$R.new/VERSION"

state swapping
if put_side "$S" && put_bridge "$S/quasar-bridge" && healthy "$TO"; then
    rm -rf "$R"; mv "$R.new" "$R"
    state done
else
    state rolling_back "новая версия не запустилась"
    put_side "$R.new"
    put_bridge "$R.new/quasar-bridge"
    if healthy "$FROM"; then
        state rolled_back "новая версия не запустилась, вернули $FROM"
    else
        state failed "новая версия не запустилась, и прошлая тоже; сторож вернёт Алису Яндексу"
    fi
    rm -rf "$R.new"
fi
rm -rf "$S"
