#!/bin/sh
set -eu
umask 077

root=/var/db/gsc-service-smoke
unit=gsc_service_smoke
export GSC_DISPOSABLE_SERVICE_ROOT="$root"
export GSC_DISPOSABLE_SERVICE_DB="$root/state/gsc-service-smoke.db"
test "$(uname -s)" = FreeBSD
test "$(id -u)" -eq 0
test "$(cat /etc/gsc-freebsd-disposable-guest)" = gsc-freebsd-ci

fixture() {
    GSC_DISPOSABLE_SERVICE_PHASE="$1" "$root/service-fixture" -test.run '^TestServiceSmokeFixture$' -test.v
}

stop_and_inspect() {
    local instance tries
    service "$unit" stop
    tries=0
    while [ -e /var/run/gsc-service-smoke.pid ]; do
        tries=$((tries + 1))
        test "$tries" -lt 90
        sleep 1
    done
    if service "$unit" status; then
        echo 'FreeBSD smoke controller still running' >&2
        exit 1
    fi
    test "$(cat "$root/state/controller-exit")" = 0
    instance="$(cat "$root/operation-path")"
    instance="${instance##*/}"
    "$root/controller" operation-status --store "$GSC_DISPOSABLE_SERVICE_DB" "$instance" > "$root/offline.json"
    grep -Eq '"operation_id"[[:space:]]*:[[:space:]]*"'"$instance"'"' "$root/offline.json"
    grep -Eq '"status"[[:space:]]*:[[:space:]]*"succeeded"' "$root/offline.json"
    printf 'PASS: controller exited zero and operation %s read back offline\n' "$instance"
}

case "${1:-}" in
    before)
        input="$2"
        test ! -e "$root"
        test ! -e "/usr/local/etc/rc.d/$unit"
        if pw usershow gscsmoke >/dev/null 2>&1; then exit 1; fi
        pw groupadd gscsmoke
        pw useradd gscsmoke -g gscsmoke -d "$root/state" -s /usr/sbin/nologin -c 'Disposable GSC service test'
        install -d -o root -g gscsmoke -m 0750 "$root"
        install -d -o gscsmoke -g gscsmoke -m 0700 "$root/state"
        install -d -o gscsmoke -g gscsmoke -m 0700 "$root/credentials"
        install -m 0755 "$input/controller" "$root/controller"
        install -m 0700 "$input/service-fixture" "$root/service-fixture"
        install -m 0600 "$input/controller.example.yaml" "$root/controller.example.yaml"
        fixture prepare
        fixture seed
        install -m 0400 -o gscsmoke -g gscsmoke "$root/controller-idempotency-key-v1" "$root/credentials/controller-idempotency-key-v1"
        chgrp gscsmoke "$root/controller.yaml" "$root/tls.crt" "$root/tls.key"
        chmod 0640 "$root/controller.yaml" "$root/tls.crt" "$root/tls.key"
        chown gscsmoke:gscsmoke "$GSC_DISPOSABLE_SERVICE_DB"
        cat > "$root/run-controller" <<'WRAPPER'
#!/bin/sh
# Test-only wrapper records the controller's actual exit status.
set -u
umask 077
root=/var/db/gsc-service-smoke
export CREDENTIALS_DIRECTORY="$root/credentials"
"$root/controller" serve --config "$root/controller.yaml" &
child=$!
record_exit() {
    wait "$child"
    code=$?
    printf '%s\n' "$code" > "$root/state/controller-exit"
    exit "$code"
}
trap 'kill -TERM "$child" 2>/dev/null || :; record_exit' TERM
record_exit
WRAPPER
        chmod 0755 "$root/run-controller"
        install -d -m 0755 /usr/local/etc/rc.d
        cat > "/usr/local/etc/rc.d/$unit" <<'RC'
#!/bin/sh
# PROVIDE: gsc_service_smoke
# REQUIRE: LOGIN
# KEYWORD: shutdown
. /etc/rc.subr
name=gsc_service_smoke
rcvar=gsc_service_smoke_enable
command=/usr/sbin/daemon
procname=/usr/sbin/daemon
pidfile=/var/run/gsc-service-smoke.pid
command_args="-P $pidfile -u gscsmoke -o /var/db/gsc-service-smoke/state/controller.log /var/db/gsc-service-smoke/run-controller"
load_rc_config "$name"
: "${gsc_service_smoke_enable:=NO}"
run_rc_command "$1"
RC
        chmod 0555 "/usr/local/etc/rc.d/$unit"
        sysrc gsc_service_smoke_enable=YES
        service "$unit" start
        fixture define
        stop_and_inspect
        rm -f "$root/state/controller-exit"
        sysctl -n kern.boottime > "$root/boot-before"
        ;;
    after)
        test "$(cat "$root/boot-before")" != "$(sysctl -n kern.boottime)"
        test "$(sysrc -n gsc_service_smoke_enable)" = YES
        fixture verify
        service "$unit" status
        printf 'PASS: FreeBSD %s automatically started GSC after reboot\n' "$(uname -m)"
        stop_and_inspect
        ;;
    *) exit 2 ;;
esac
