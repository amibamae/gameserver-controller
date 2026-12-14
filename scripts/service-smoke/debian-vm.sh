#!/usr/bin/env bash
set -euo pipefail
umask 077
arch="$1"
work="$(mktemp -d)"
trap 'if [[ -r "$work/qemu.pid" ]]; then kill "$(cat "$work/qemu.pid")" 2>/dev/null || true; fi' EXIT
dist=20261209-2687
image="debian-13-genericcloud-$arch-$dist.qcow2"
case "$arch:$(uname -m)" in
  amd64:x86_64)
    checksum=5edd7292735159fc16780bd3a4316e35a3efd1cfd0bf4f8696ebb59142c764d793a4b274bbae704c7cf63b8de8dc8bff03ac8ec2c4f6e1d5e7bd0d13607afb9b
    qemu=qemu-system-x86_64
    machine=( -machine q35 )
    ;;
  arm64:aarch64)
    checksum=ecb250c842fa90a6053f0c7c6967e114337b49cd293d5cca2bf2ae2944de706b18d7f2f32f7b8ed54fb73357c14609c8dea4314f5a0c79b5cf6835bcf72a4911
    qemu=qemu-system-aarch64
    machine=( -machine virt -bios /usr/share/AAVMF/AAVMF_CODE.fd )
    ;;
  *) echo "Unmatched runner and guest architectures"; exit 2 ;;
esac
curl --fail --silent --show-error --location --retry 3 --max-time 180 \
  "https://cloud.debian.org/images/cloud/trixie/$dist/$image" -o "$work/image.qcow2"
printf '%s  %s\n' "$checksum" "$work/image.qcow2" | sha512sum --check --strict
qemu-img create -f qcow2 -F qcow2 -b "$work/image.qcow2" "$work/guest.qcow2" 8G
ssh-keygen -q -t ed25519 -N '' -f "$work/user"
ssh-keygen -q -t ed25519 -N '' -f "$work/guest-host"
cat > "$work/user-data" <<EOF
#cloud-config
users:
  - name: debian
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    lock_passwd: true
    ssh_authorized_keys:
      - $(cat "$work/user.pub")
ssh_deletekeys: true
ssh_genkeytypes: []
ssh_pwauth: false
ssh_emit_keys_to_console: false
ssh_keys:
  ed25519_private: |
$(sed 's/^/    /' "$work/guest-host")
  ed25519_public: $(cat "$work/guest-host.pub")
write_files:
  - path: /etc/gsc-disposable-service-guest
    owner: root:root
    permissions: '0444'
    content: gsc-service-smoke-ephemeral
EOF
printf 'instance-id: gsc-service-smoke\nlocal-hostname: gsc-service-smoke\n' > "$work/meta-data"
cloud-localds "$work/seed.img" "$work/user-data" "$work/meta-data"
if [[ -r /dev/kvm && -w /dev/kvm ]]; then accel=( -accel kvm -cpu host ); else accel=( -accel tcg -cpu max ); fi
"$qemu" "${machine[@]}" "${accel[@]}" -m 2048 -smp 2 -display none \
  -pidfile "$work/qemu.pid" -daemonize -serial "file:$work/guest-console" \
  -drive "if=virtio,format=qcow2,file=$work/guest.qcow2" -drive "if=virtio,format=raw,file=$work/seed.img" \
  -netdev user,id=ci-net,restrict=on,hostfwd=tcp:127.0.0.1:2222-:22 \
  -device virtio-net-pci,netdev=ci-net,romfile=
printf '[127.0.0.1]:2222 %s\n' "$(cat "$work/guest-host.pub")" > "$work/known_hosts"
opts=( -i "$work/user" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=3 -o StrictHostKeyChecking=yes -o "UserKnownHostsFile=$work/known_hosts" )
target=debian@127.0.0.1
remote() { ssh -p 2222 "${opts[@]}" "$target" "$@"; }
wait_new_boot() {
  local previous="$1" id attempt
  for attempt in {1..120}; do
    if id="$(remote cat /proc/sys/kernel/random/boot_id 2>/dev/null)" && [[ -n "$id" && "$id" != "$previous" ]]; then
      printf '%s\n' "$id"
      return 0
    fi
    sleep 3
  done
  echo "Debian guest failed to reach SSH with a new boot ID" >&2
  tail -n 60 "$work/guest-console" >&2
  return 1
}
first="$(wait_new_boot '')"
remote 'rc=0; cloud-init status --wait || rc=$?; if [ "$rc" -eq 2 ]; then cloud-init status --long || true; elif [ "$rc" -ne 0 ]; then exit "$rc"; fi; grep -qx gsc-service-smoke-ephemeral /etc/gsc-disposable-service-guest && mkdir /home/debian/gsc-input'
scp -P 2222 "${opts[@]}" "$2/controller" "$2/controller-setup" "$2/service-fixture" \
  configs/controller.example.yaml scripts/service-smoke/debian-guest.sh "$target:/home/debian/gsc-input/"
remote 'sudo bash /home/debian/gsc-input/debian-guest.sh before /home/debian/gsc-input'
if remote 'sudo systemctl reboot'; then :; else test "$?" -eq 255; fi
second="$(wait_new_boot "$first")"
printf 'Verified Debian guest reboot: %s -> %s\n' "$first" "$second"
remote 'sudo bash /home/debian/gsc-input/debian-guest.sh after'
