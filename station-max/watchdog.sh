#!/system/bin/sh
# Bridge watchdog. Restarts Quasar Bridge if it dies; if Bridge stays down for ~60 s
# while Alice points at it, returns Alice to stock Yandex so the speaker keeps working.
# Also keeps led-painter running (unless led-painter.disabled exists) and the LED ring owned by Alice.
D=/data/quasar-bridge
UC=/data/data/com.yandex.io.sdk/files/data/data/user_config.dat
BB=/vendor/xbin/busybox
LOG=$D/watchdog.log
log() { echo "$(date '+%F %T') $*" >> $LOG; }
# Живым считаем только настоящий сторож: после перезагрузки pid из файла может достаться чужому процессу.
OLDPID="$(cat $D/watchdog.pid 2>/dev/null)"
if [ -n "$OLDPID" ] && [ "$OLDPID" != "$$" ] && tr '\0' ' ' < "/proc/$OLDPID/cmdline" 2>/dev/null | grep -q watchdog.sh; then exit 0; fi
echo $$ > $D/watchdog.pid
# С Guard порт 8443 только TLS, а busybox wget https не умеет. maxfork.5 отдаёт /healthz
# ещё и по простому http на media_listen (127.0.0.1:8444); без TLS отвечает и сам 8443.
healthy() {
    $BB wget -q -O /dev/null -T 3 http://127.0.0.1:8444/healthz 2>/dev/null && return 0
    $BB wget -q -O /dev/null -T 3 http://127.0.0.1:8443/healthz 2>/dev/null
}
# Quasar Guard: CA Алисы + iptables-перенаправление на Bridge. Свой flock, второй экземпляр выйдет.
# Выключатель: touch $D/guard.disabled (сам Guard при этом не гасится — см. GUARD-DEPLOY.md, откат).
GUARD=$D/bin/quasar-guard
guard_wanted() { [ -x $GUARD ] && [ ! -f $D/guard.disabled ]; }
start_guard() {
    pidof quasar-guard >/dev/null && return
    mkdir -p $D/logs
    log "guard not running, starting"
    ( cd $D && $BB setsid $GUARD -bootstrap </dev/null >> $D/logs/guard.log 2>&1 & )
}
on_bridge() { grep -q '127.0.0.1:8443/uni.ws' "$UC" 2>/dev/null; }
start_bridge() {
    [ -f $D/enabled ] && [ -x /odm/bin/quasar-bridge ] || return
    pidof quasar-bridge >/dev/null && return
    log "bridge not running, starting"
    ( set -a; [ -f $D/runtime.env ] && . $D/runtime.env; set +a
      cd $D && /odm/bin/quasar-bridge -config $D/config.json </dev/null >> $D/bridge.log 2>&1 & )
}
painter_wanted() { [ -x $D/led-painter ] && [ ! -f $D/led-painter.disabled ]; }
start_painter() {
    pidof led-painter >/dev/null && return
    log "led-painter not running, starting"
    ( cd $D && $BB setsid ./led-painter </dev/null >/dev/null 2>&1 & )
}
# touch led-painter.disabled = выключатель: painter по SIGTERM сам возвращает кольцо Алисе.
stop_painter() {
    pidof led-painter >/dev/null || return
    log "led-painter disabled, stopping"
    kill $(pidof led-painter) 2>/dev/null
}
# Кольцо должно быть у Алисы, когда led-painter выключен: у всех 72 узлов триггер led_ring_fb.
# Запись «0» в brightness снимает триггер с узла, и Алиса перестаёт им рисовать — возвращаем
# и просим модуль вывести её текущий кадр. Когда painter включён, он следит за этим сам
# (при старте и раз в минуту в простое); вдвоём лезть в кольцо нельзя — была гонка.
ring_bad=0
ring_guard() {
    if pidof led-painter >/dev/null; then ring_bad=0; return; fi
    bad=""
    for t in /sys/class/leds/station2:*:ring*/trigger; do
        case "$(cat "$t" 2>/dev/null)" in *"[led_ring_fb]"*) ;; *) bad="$bad $t" ;; esac
    done
    if [ -z "$bad" ]; then ring_bad=0; return; fi
    # Чиним только со второго цикла подряд: за один цикл это может быть ручной led-painter -test.
    ring_bad=$((ring_bad + 1))
    [ $ring_bad -ge 2 ] || return
    pidof led-painter >/dev/null && return
    fixed=0
    for t in $bad; do echo led_ring_fb > "$t" 2>/dev/null && fixed=$((fixed + 1)); done
    : < /dev/graphics/fb5
    ring_bad=0
    log "ring: returned $fixed LED nodes to Alice"
}
[ $(wc -c < $LOG 2>/dev/null || echo 0) -gt 262144 ] && mv $LOG $LOG.1
log "watchdog started (pid $$)"
fails=0
while :; do
    if healthy; then
        fails=0
    else
        fails=$((fails + 1))
        start_bridge
        if [ $fails -ge 6 ] && on_bridge; then
            log "bridge down ~60 s, returning Alice to Yandex"
            sh $D/backup-yandex/rollback.sh >> $LOG 2>&1
        fi
    fi
    if painter_wanted; then start_painter; else stop_painter; ring_guard; fi
    guard_wanted && start_guard
    sleep 10
done
