# Quasar Guard: Алиса ходит в Bridge без правки адреса

Инструкция для Станции Макс с root и установленным Bridge из этого форка (`v0.8.2-maxfork.5` или новее).

## Зачем это

Обычная установка Bridge переписывает адрес голосового сервера Алисы (`uniProxyUrl`) на `ws://127.0.0.1:8443/uni.ws`. Колонка регулярно синхронизируется с Яндексом, получает штатный адрес обратно и уходит мимо Bridge. Приходится переписывать адрес снова или подменять ответ синхронизации на своём сервере.

Quasar Guard решает это по-другому: адрес остаётся штатным (`wss://uniproxy.alice.yandex.net`), а соединение Алисы само попадает в Bridge.

- **Перенаправление.** Правило iptables заворачивает TCP/443 приложения Алисы (только её UID и только адреса UniProxy) на `127.0.0.1:8443`.
- **TLS.** Bridge отвечает по TLS сертификатом на имя `uniproxy.alice.yandex.net`, выпущенным вашим собственным CA.
- **Доверие к CA.** Guard дописывает публичную часть вашего CA в хранилище сертификатов, которое приложение Алисы распаковывает из своего APK. Приложение восстанавливает этот файл при каждом старте, поэтому Guard следит за ним и дописывает CA снова сразу после чтения `quasar.cfg`.
- **Безопасный отказ.** Если Bridge не отвечает дольше 15 секунд или CA не удалось добавить, Guard снимает перенаправление, и Алиса работает напрямую с Яндексом.

Исходник: [quasar-guard](../quasar-guard). Основа — Quasar Guard v0.2.0, публикуется с разрешения автора. В этой версии UID приложения, DNS и процесс Bridge определяются на колонке, а не вписаны в код.

## Что нужно

| Что | Зачем |
|---|---|
| Root SSH на колонке (порт 2222 в примерах) | Всё ставится по SSH |
| Bridge `v0.8.2-maxfork.5` или новее | Нужен `media_listen`: при TLS основной порт отдаёт только https, а плеер колонки и сторож берут музыку и `/healthz` по простому http |
| Сторож [watchdog.sh](../watchdog.sh) из этого форка | Поднимает Bridge, `led-painter` и Guard |
| Компьютер с Go 1.26+ и OpenSSL | Сборка Guard и выпуск сертификатов |
| DNS на колонке отдаёт **настоящие** адреса `uniproxy.alice.yandex.net` | Guard перенаправляет именно эти адреса |

Проверено на YNDX-0008 с прошивкой 5000000921 (приложение `com.yandex.io.sdk` 3.367.25). На других прошивках Guard сам откажется трогать хранилище сертификатов, если его хэш не совпадёт со стоковым (см. «Если хэш другой»).

Ниже `<IP>` — адрес колонки в вашей сети.

```bash
SSH="ssh -p 2222 root@<IP>"
```

## 1. Проверка колонки

Ничего не меняет, только показывает.

```bash
$SSH 'CA=/data/data/com.yandex.io.sdk/files/system/ca-certificates.crt
ls -ln $CA; sha256sum $CA; grep -c "BEGIN CERTIFICATE" $CA
dumpsys package com.yandex.io.sdk | grep -E "userId=|versionName="
ls -l /system/bin/iptables; getenforce
getprop net.dns1
iptables -t nat -S'
```

Что должно быть:

- Владелец файла CA и `userId` совпадают (например, `10039`). Это UID Алисы, Guard найдёт его сам.
- SHA256 хранилища `9557fd7197c28132845d4db12e81e0775be8700e5804caf3df14bfc5db444bab`, 141 сертификат.
- `iptables` есть, SELinux `Permissive`.
- В `iptables -t nat -S` нет чужих правил с `QB_UNIPROXY`.

**Если хэш другой**, значит другая прошивка или версия приложения. Не меняйте ожидаемый хэш в исходнике ради прохождения проверки: сначала убедитесь, что файл не испорчен, например сравнив с `assets/quark/ca-certificates.crt` из APK вашей прошивки.

**DNS.** Guard узнаёт адреса UniProxy через тот же резолвер, что и колонка (`net.dns1`). Если ваш DNS подменяет `uniproxy.alice.yandex.net` на свой адрес, Guard такие адреса не перенаправит. Подменять можно другие домены (например, `quasar.yandex.net` для своего стенда), но не UniProxy.

## 2. Сертификаты

На компьютере, в отдельной папке. `ca.key` на колонку не попадает никогда.

```bash
umask 077; mkdir -p quasar-certs && cd quasar-certs

openssl req -new -x509 -newkey rsa:3072 -sha256 -days 3650 -nodes \
  -keyout ca.key -out ca.crt -subj '/CN=Quasar Local CA' \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign'

openssl req -new -newkey rsa:2048 -nodes -keyout server.key -out server.csr \
  -subj '/CN=uniproxy.alice.yandex.net'

printf '%s\n' 'basicConstraints=critical,CA:FALSE' \
  'keyUsage=critical,digitalSignature,keyEncipherment' \
  'extendedKeyUsage=serverAuth' \
  'subjectAltName=DNS:uniproxy.alice.yandex.net,IP:127.0.0.1' > server.ext

openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
  -out server.pem -days 825 -sha256 -extfile server.ext

openssl verify -CAfile ca.crt -verify_hostname uniproxy.alice.yandex.net server.pem
```

Должно быть `server.pem: OK`. Серверный сертификат действует 825 дней, CA — 10 лет. Когда серверный истечёт, выпустите новый тем же CA и замените `server.pem`/`server.key`: Guard и колонку трогать не нужно.

Залить на колонку:

```bash
$SSH 'umask 077; mkdir -p /data/quasar-bridge/certs; chmod 700 /data/quasar-bridge/certs'
for F in ca.crt server.pem server.key; do
  $SSH "umask 077; cat > /data/quasar-bridge/certs/$F" < "$F"
done
```

## 3. Сборка Guard

В корне этого репозитория:

```bash
cd station-max/quasar-guard
go test ./...          # тесты Linux-only: запускайте на Linux или в контейнере golang
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o quasar-guard .
```

На macOS тесты запускаются так:

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.27 go test ./...
```

Залить. Права `600` пока не дают сторожу его запустить:

```bash
$SSH 'mkdir -p /data/quasar-bridge/bin; cat > /data/quasar-bridge/bin/quasar-guard && chmod 600 /data/quasar-bridge/bin/quasar-guard' < quasar-guard
```

Проверка без изменений. Guard покажет, что он нашёл на колонке:

```bash
$SSH 'cp /data/quasar-bridge/bin/quasar-guard /data/local/tmp/qg && chmod 700 /data/local/tmp/qg && /data/local/tmp/qg -check; rm -f /data/local/tmp/qg'
```

```text
SDK UID:        10039
DNS 192.168.x.1:53: uniproxy.alice.yandex.net -> [213.180.204.80 213.180.193.76]
Bridge process: true
Bridge 127.0.0.1:8443 LISTEN: false
SDK CA bundle:  stock (hash matches), local CA not added yet
```

До переключения Bridge на TLS строка `LISTEN` будет `false`: сейчас Bridge слушает `0.0.0.0`. Остальное должно быть как в примере.

| Параметр Guard | По умолчанию | Когда задавать |
|---|---|---|
| `-uid` | владелец `/data/data/com.yandex.io.sdk/files` | почти никогда |
| `-dns ip:port` | `net.dns1` колонки | если резолвер колонки подменяет UniProxy |
| `-bridge-exe путь` | любой процесс `quasar-bridge` | если рядом бывают другие копии Bridge |
| `-port` | `8443` | если Bridge на другом порту |
| `-bootstrap` | выкл. | сторож запускает с ним: один перезапуск Алисы за загрузку |
| `-check` | — | только показать состояние |

## 4. Конфиг Bridge

Три поля меняются, одно добавляется, остальное не трогать. Сделайте копию и правьте её:

```json
"listen": "127.0.0.1:8443",
"tls_cert": "/data/quasar-bridge/certs/server.pem",
"tls_key": "/data/quasar-bridge/certs/server.key",
"media_listen": "127.0.0.1:8444"
```

```bash
$SSH 'cd /data/quasar-bridge && cp -p config.json config.json.bak-guard'
# ... положите исправленный конфиг как /data/quasar-bridge/config.json.guard ...
$SSH 'cd /data/quasar-bridge && /odm/bin/quasar-bridge -config config.json.guard -check-config'
```

Начиная с maxfork.5, `-check-config` открывает сертификат и ключ: ошибка в пути видна сразу, а не после перезапуска.

## 5. Включение

Делайте всё одним заходом. Как только у Bridge появится `tls_cert`, порт 8443 перестанет принимать простой `ws://`.

1. **Уберите подмену адреса.** Если `uniProxyUrl` переписывает ваш стенд в ответе синхронизации, скрипт после перезагрузки или демон, выключите это. Иначе колонка снова получит `ws://127.0.0.1:8443` и не подключится.
2. **Новый сторож.** Положите [watchdog.sh](../watchdog.sh) этого форка через `mv`, а не поверх работающего файла, и перезапустите сторож. Он проверяет Bridge через `http://127.0.0.1:8444/healthz`: busybox `wget` не умеет https.

   ```bash
   $SSH 'cat > /data/quasar-bridge/watchdog.sh.new && chmod 700 /data/quasar-bridge/watchdog.sh.new && mv /data/quasar-bridge/watchdog.sh.new /data/quasar-bridge/watchdog.sh' < watchdog.sh
   $SSH 'kill $(cat /data/quasar-bridge/watchdog.pid); sleep 12; /vendor/xbin/busybox setsid sh /data/quasar-bridge/watchdog.sh </dev/null >/dev/null 2>&1 &'
   ```

3. **Штатный адрес Алисы.** Перезапустите приложение Алисы. При старте оно синхронизируется и само запишет `wss://uniproxy.alice.yandex.net` в действующий слот `user_config.dat`.

   ```bash
   $SSH 'kill $(pidof com.yandex.io.sdk); sleep 20; grep -ao "\"uniProxyUrl\":\"[^\"]*\"" /data/data/com.yandex.io.sdk/files/data/data/user_config.dat'
   ```

   Последняя строка должна быть штатным адресом. Первый слот может остаться старым: колонка берёт второй.
4. **Bridge на TLS.**

   ```bash
   $SSH 'cd /data/quasar-bridge && mv config.json.guard config.json && kill $(pidof quasar-bridge); sleep 15; /vendor/xbin/busybox wget -q -O - http://127.0.0.1:8444/healthz'
   ```

   Ответ `{"status":"ok",...}` означает, что сторож поднял Bridge на TLS.
5. **Guard.** Права `700`, и сторож запустит его в течение 10 секунд:

   ```bash
   $SSH 'chmod 700 /data/quasar-bridge/bin/quasar-guard; sleep 30; tail -n 6 /data/quasar-bridge/logs/guard.log'
   ```

   ```text
   Settings: uid=10039 dns=...:53 bridge=any quasar-bridge port=8443
   CA watcher armed
   Redirect active=true
   Boot SDK restart: 12345
   Local CA added
   ```

## 6. Проверка

```bash
$SSH 'grep -c "BEGIN CERTIFICATE" /data/data/com.yandex.io.sdk/files/system/ca-certificates.crt
iptables -t nat -L QB_UNIPROXY -n -v
/vendor/xbin/busybox wget -q -O - http://127.0.0.1:8444/healthz | tr "," "\n" | grep -E "client_frames|server_frames"
grep "TLS handshake error" /data/quasar-bridge/bridge.log | tail -3'
```

- Сертификатов 142: стоковые плюс ваш CA.
- Счётчики `pkts` в `QB_UNIPROXY` растут.
- `client_frames` и `server_frames` больше нуля: Алиса говорит с Bridge.
- Одна ошибка `EOF` при первом соединении — норма. Повторяющиеся `unknown certificate authority` значат, что CA не принят: смотрите `guard.log`.

Потом голосом: правило маршрутизации, например «Алиса, подскажи…», идёт в модель, обычный вопрос — в Яндекс, музыка играет.

## После перезагрузки

Guard запускает сторож. На прошивке 921 root после перезагрузки сам не поднимается, поэтому сначала поднимите root и сторож своим способом. Дальше всё произойдёт само: сторож поднимет Bridge и Guard, Guard один раз за загрузку перезапустит Алису (метка `run/guard.bootid`), и она перечитает хранилище с вашим CA.

**Не запускайте после перезагрузки скрипты, которые переписывают `uniProxyUrl` на `ws://…`** (например, `station-stream bridge`): с TLS это ломает голос.

## Выключить или откатить

Быстро, Алиса сразу уходит напрямую в Яндекс:

```bash
$SSH 'touch /data/quasar-bridge/guard.disabled; kill -TERM $(pidof quasar-guard)'
```

При выходе Guard сам снимает своё правило iptables. Пока лежит `guard.disabled`, сторож его не запускает. Вернуть: `rm /data/quasar-bridge/guard.disabled`.

Полностью вернуть старую схему:

1. Выключите Guard, как выше.
2. Верните `config.json.bak-guard` и перезапустите Bridge.
3. Верните подмену `uniProxyUrl`.

Хранилище сертификатов Алиса восстановит из APK при следующем старте приложения (хэш снова `9557fd71…`, 141 сертификат).

## Подводные камни

- **Музыка из Bridge при TLS.** Треки FkCensor, SoundCloud и очередь музыки отдаются плееру колонки по `http://`. Без `media_listen` они не играют, поэтому нужен maxfork.5 или новее.
- **Сторож старой версии** проверяет `http://127.0.0.1:8443/healthz` и после включения TLS считает Bridge мёртвым. Нужен сторож из этого форка.
- **IPv6 и QUIC** не перенаправляются. На проверенной прошивке Алиса ходит по IPv4 TCP. Если ваша сеть отдаёт колонке IPv6 до UniProxy, проверьте это отдельно.
- **Адреса UniProxy** Guard перечитывает раз в 3 часа и держит каждый 12 часов. Эти адреса могут обслуживать и другие сервисы Яндекса, но правило касается только UID Алисы и порта 443.
- **Не ставьте второй Guard поверх работающего:** он сам выйдет по блокировке `run/guard.pid`.
- **`ca.key`** храните вне колонки. С ним можно выпустить сертификат, которому Алиса поверит.
