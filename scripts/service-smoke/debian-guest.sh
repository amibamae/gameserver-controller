#!/usr/bin/env bash
set -euo pipefail
umask 077
root=/opt/gsc-service-smoke
export GSC_DISPOSABLE_SERVICE_ROOT="$root"
export GSC_DISPOSABLE_SERVICE_DB=/var/lib/gameserver-controller/gsc-service-smoke.db
unit=gameserver-controller.service
test "$(id -u)" -eq 0
. /etc/os-release
test "$ID" = debian
test "${VERSION_ID%%.*}" = 13
test "$(cat /proc/1/comm)" = systemd
grep -qx 'gsc-service-smoke-ephemeral' /etc/gsc-disposable-service-guest
fixture() {
  GSC_DISPOSABLE_SERVICE_PHASE="$1" "$root/service-fixture" -test.run '^TestServiceSmokeFixture$' -test.v
}
stop_and_inspect() {
  local iid
  iid="$(cat "$root/operation-path")"
  systemctl stop "$unit"
  test "$(systemctl show -p ActiveState --value "$unit")" = inactive
  test "$(systemctl show -p Result --value "$unit")" = success
  test "$(systemctl show -p ExecMainCode --value "$unit")" = 1
  test "$(systemctl show -p ExecMainStatus --value "$unit")" = 0
  /usr/local/bin/controller operation-status --store "$GSC_DISPOSABLE_SERVICE_DB" "${iid##*/}" |
    python3 -c 'import json,sys; op=json.load(sys.stdin); assert (op["operation_id"],op["server_id"],op["environment_id"],op["status"]) == (sys.argv[1],"server-1","staging","succeeded"); print("PASS: clean service stop and original operation read back offline")' "${iid##*/}"
}
case "$1" in
  before)
    input="$2"
    test ! -e "$root"
    test ! -e /usr/local/bin/controller
    install -d -m 0750 "$root"
    install -m 0600 "$input/controller.example.yaml" "$root/"
    install -m 0700 "$input/service-fixture" "$root/"
    fixture prepare
    install -d -m 0700 /etc/credstore.encrypted
    systemd-creds encrypt --with-key=host --name=controller-idempotency-key-v1 \
      "$root/controller-idempotency-key-v1" /etc/credstore.encrypted/controller-idempotency-key-v1
    chmod 0600 /etc/credstore.encrypted/controller-idempotency-key-v1
    chmod 0755 "$input/controller"
    "$input/controller-setup" apply --config "$root/controller.yaml" \
      --binary "$input/controller" --confirm INSTALL-GAMESERVER-CONTROLLER
    test "$(systemctl show -p ActiveState --value "$unit")" = inactive
    if systemctl is-enabled --quiet "$unit"; then echo 'installer unexpectedly enabled unit'; exit 1; fi
    chgrp gameserver-controller "$root" "$root/tls.crt" "$root/tls.key"
    chmod 0640 "$root/tls.crt" "$root/tls.key"
    fixture seed
    chown gameserver-controller:gameserver-controller "$GSC_DISPOSABLE_SERVICE_DB"
    systemctl enable --now "$unit"
    fixture define
    stop_and_inspect
    # Enabled but stopped: only the next boot should start the service.
    systemctl is-enabled --quiet "$unit"
    cat /proc/sys/kernel/random/boot_id > "$root/boot-before"
    ;;
  after)
    before="$(cat "$root/boot-before")"
    after="$(cat /proc/sys/kernel/random/boot_id)"
    test "$before" != "$after"
    fixture verify
    systemctl is-active --quiet "$unit"
    systemctl is-enabled --quiet "$unit"
    printf 'PASS: Debian %s automatically started GSC on new boot %s\n' "$(uname -m)" "$after"
    stop_and_inspect
    ;;
  *) exit 2 ;;
esac
