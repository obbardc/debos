#!/bin/sh
# Boot the arm64 disk image of the image-debian-sd-boot example in QEMU with
# UEFI firmware, and check that it gets to a login prompt with the ESP
# mounted. Changes to the image are discarded.
#
# Usage: boot-qemu.sh IMAGE

set -eu

image="$1"
firmware="${FIRMWARE:-/usr/share/AAVMF/AAVMF_CODE.fd}"
firmware_vars="${FIRMWARE_VARS:-/usr/share/AAVMF/AAVMF_VARS.fd}"
timeout="${TIMEOUT:-900}"

qemu=
tmpdir="$(mktemp -d)"
# Stop QEMU however the script ends; the shell doesn't run the EXIT trap
# when it is killed by a signal, so exit on those instead.
trap 'kill "$qemu" 2>/dev/null || true; rm -rf "$tmpdir"' EXIT
trap 'exit 1' HUP INT TERM
log="$tmpdir/console.log"
cp "$firmware_vars" "$tmpdir/vars.fd"

qemu-system-aarch64 \
  -machine virt -cpu cortex-a72 -smp 2 -m 1G \
  -nographic -no-reboot \
  -drive if=pflash,format=raw,readonly=on,file="$firmware" \
  -drive if=pflash,format=raw,file="$tmpdir/vars.fd" \
  -drive if=virtio,format=raw,file="$image",snapshot=on \
  < /dev/null > "$log" 2>&1 &
qemu=$!

result=timeout
elapsed=0
while [ "$elapsed" -lt "$timeout" ]; do
  if grep -aq 'login:' "$log"; then
    result=booted
    break
  fi
  if ! kill -0 "$qemu" 2>/dev/null; then
    result=exited
    break
  fi
  sleep 5
  elapsed=$((elapsed + 5))
done

cat "$log"

if [ "$result" != booted ]; then
  echo "boot-qemu: no login prompt ($result)" >&2
  exit 1
fi

# The ESP is mounted from /etc/fstab; if that failed, systemd would have
# gone into emergency mode rather than give a login prompt.
grep -aq 'Mounted.*boot-efi\.mount' "$log"

echo "boot-qemu: booted to a login prompt"
