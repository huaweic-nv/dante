#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

set -eu

. /etc/vm/nico-local-defaults
. /etc/vm/environment
: "${BMC_MAC:?BMC_MAC is required}"
: "${BMC_MACHINE_ROLE:?BMC_MACHINE_ROLE is required}"
: "${BMC_INSTANCE_INDEX:?BMC_INSTANCE_INDEX is required}"
: "${NICO_BMC_IMAGE:?NICO_BMC_IMAGE is required}"
: "${BMC_HARDWARE_PROFILE:?BMC_HARDWARE_PROFILE is required}"
: "${BMC_DPU_BMC_FIRMWARE:?BMC_DPU_BMC_FIRMWARE is required}"
: "${BMC_DPU_UEFI_FIRMWARE:?BMC_DPU_UEFI_FIRMWARE is required}"
: "${BMC_DPU_CEC_FIRMWARE:?BMC_DPU_CEC_FIRMWARE is required}"
: "${BMC_DPU_NIC_FIRMWARE:?BMC_DPU_NIC_FIRMWARE is required}"

BMC_PORT=${BMC_PORT:-8443}
BMC_DPU_COUNT=${BMC_DPU_COUNT:-1}
BMC_DPU_INDEX=${BMC_DPU_INDEX:-0}
# Like a real BMC, every BMC requires Redfish authentication, starting from its
# factory account, and serves a persistent self-signed certificate for this name.
BMC_TLS_SERVER_NAME=${BMC_TLS_SERVER_NAME:-nico-local-$BMC_MACHINE_ROLE-bmc-$BMC_INSTANCE_INDEX}

case "$NICO_BMC_IMAGE" in *[!A-Za-z0-9._:/@-]*|'') echo "invalid NICO_BMC_IMAGE" >&2; exit 2 ;; esac
case "$BMC_HARDWARE_PROFILE" in *[!A-Za-z0-9_-]*|'') echo "invalid BMC_HARDWARE_PROFILE" >&2; exit 2 ;; esac
case "$BMC_MACHINE_ROLE" in host|dpu) ;; *) echo "invalid BMC_MACHINE_ROLE" >&2; exit 2 ;; esac
case "$BMC_TLS_SERVER_NAME" in
  *[!A-Za-z0-9.-]*|''|.*|-*) echo "invalid BMC_TLS_SERVER_NAME" >&2; exit 2 ;;
esac
for numeric in "$BMC_INSTANCE_INDEX" "$BMC_DPU_COUNT" "$BMC_DPU_INDEX" "$BMC_PORT"; do
  case "$numeric" in *[!0-9]*|'') echo "invalid numeric BMC configuration" >&2; exit 2 ;; esac
done
for firmware in \
  "$BMC_DPU_BMC_FIRMWARE" \
  "$BMC_DPU_UEFI_FIRMWARE" \
  "$BMC_DPU_CEC_FIRMWARE" \
  "$BMC_DPU_NIC_FIRMWARE"; do
  case "$firmware" in
    *[!A-Za-z0-9_./,:=@-]*|'') echo "invalid DPU firmware configuration" >&2; exit 2 ;;
  esac
done
# NICo sends GracefulRestart to HPE BMCs when it wants a hard restart, which
# only iLO 5 firmware before v2.90 serves as one. vm-bmc-mock keeps that
# behavior on request, and applies it only where the BMC reports Vendor HPE.
# The default lab emulates Dell BMCs, so a lab that selects the HPE profile
# turns it on with BMC_HPE_ILO5_LEGACY_GRACEFUL_RESTART=true.
hpe_legacy_restart=${BMC_HPE_ILO5_LEGACY_GRACEFUL_RESTART:-false}
# The adapter would ignore the setting for another vendor, so a request for
# it on a non-HPE profile is a configuration error.
case "$hpe_legacy_restart:$BMC_HARDWARE_PROFILE" in
  true:hpe_*|false:*) ;;
  true:*) echo "BMC_HPE_ILO5_LEGACY_GRACEFUL_RESTART=true requires an hpe_* BMC_HARDWARE_PROFILE" >&2; exit 2 ;;
  *) echo "invalid BMC_HPE_ILO5_LEGACY_GRACEFUL_RESTART" >&2; exit 2 ;;
esac
# A host BMC's shim reaches only its own host, so vm-bmc-mock rejects an AC
# power cycle of the tray (HPE AuxCycle), which must also power off the DPUs.
# BMC_TRAY_POWER_SETTLE_SECONDS makes it serve the cycle by keeping the host
# off for that many seconds, then powering it on again and answering. Set it
# only where something else powers the tray's DPUs off while their host is
# off: the BMC cannot check that it did. vm-bmc-mock accepts 1 to 40: its
# backend gives the settle time and the power-on after it 45 seconds together.
# Unset or empty passes nothing, and the BMC rejects the cycle.
tray_settle=${BMC_TRAY_POWER_SETTLE_SECONDS:-}
case "$tray_settle" in
  *[!0-9]*) echo "invalid BMC_TRAY_POWER_SETTLE_SECONDS" >&2; exit 2 ;;
esac
case "$tray_settle:$BMC_MACHINE_ROLE" in
  :*|*:host) ;;
  *) echo "BMC_TRAY_POWER_SETTLE_SECONDS requires BMC_MACHINE_ROLE=host" >&2; exit 2 ;;
esac
# A vm-bmc-virsh shim that supports it escalates its own GracefulRestart to
# ForceRestart when the host has not restarted after this delay, for a host
# that ignores ACPI shutdown (for example, one sitting in firmware). The shim
# validates the value: empty or 0 is off, otherwise a duration such as 5m, at
# most 1h. Unset or empty passes nothing, which leaves graceful restarts as they
# are. Set it in /etc/vm/environment for the BMCs that should escalate.
restart_force_after=${VM_BMC_GRACEFUL_RESTART_FORCE_AFTER:-}
case "$restart_force_after" in
  *[!0-9a-z.]*) echo "invalid VM_BMC_GRACEFUL_RESTART_FORCE_AFTER" >&2; exit 2 ;;
esac
# The serial a host BMC reports for its host (Redfish system and chassis
# SerialNumber), for example the serial in the VM's SMBIOS. The adapter accepts
# it only for a host BMC with the hpe_proliant_dl380a_gen11 or supermicro_server
# profile. Unset or
# empty passes nothing, which keeps bmc-mock's serial derived from the BMC's
# MAC address; a site's expected machines may name that serial. Set it in
# /etc/vm/environment for the BMCs that should report another one.
chassis_serial=${BMC_CHASSIS_SERIAL:-}
case "$chassis_serial" in
  *[!A-Za-z0-9._-]*|-*) echo "invalid BMC_CHASSIS_SERIAL" >&2; exit 2 ;;
esac
# How long one virtual media insert may take, in seconds: the vm daemon's virtual media import budget and some margin.
# Unset or empty keeps bmc-mock's 30 seconds.
media_timeout=${BMC_VIRTUAL_MEDIA_TIMEOUT_SECONDS:-}
case "$media_timeout" in
  ''|[1-9]|[1-9][0-9]|[1-9][0-9][0-9]|[1-9][0-9][0-9][0-9]) ;;
  *) echo "invalid BMC_VIRTUAL_MEDIA_TIMEOUT_SECONDS" >&2; exit 2 ;;
esac
# true: answer InsertMedia and EjectMedia once the change is queued, as a BMC that attaches a remote image at once.
media_queued=${BMC_VIRTUAL_MEDIA_RETURNS_WHEN_QUEUED:-false}
case "$media_queued" in
  true|false) ;;
  *) echo "invalid BMC_VIRTUAL_MEDIA_RETURNS_WHEN_QUEUED" >&2; exit 2 ;;
esac
# true: fetch inserted HTTP(S) media from their URLs again whenever a power command starts the host, as a BMC that
# streams remote media while its host boots.
media_reinsert=${BMC_VIRTUAL_MEDIA_REINSERT_ON_START:-false}
case "$media_reinsert" in
  true|false) ;;
  *) echo "invalid BMC_VIRTUAL_MEDIA_REINSERT_ON_START" >&2; exit 2 ;;
esac

container_name=nico-bmc
ready_file=/run/vm-nico-bmc-ready
logs_pid=
tls_directory=/var/lib/nico-bmc/tls
tls_temporary=

cleanup() {
  rm -f "$ready_file"
  if [ -n "$tls_temporary" ]; then
    rm -rf "$tls_temporary"
  fi
  if [ -n "$logs_pid" ]; then
    kill "$logs_pid" 2>/dev/null || true
    wait "$logs_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT

# The certificate is generated once and kept across BMC restarts, like a real
# BMC's; it is replaced only when the configured server name changes.
command -v openssl >/dev/null || { echo "openssl is required for the BMC certificate" >&2; exit 1; }
install -d -m 0700 "$tls_directory"
if [ ! -s "$tls_directory/tls.crt" ] || [ ! -s "$tls_directory/tls.key" ] ||
  [ "$(cat "$tls_directory/server-name" 2>/dev/null)" != "$BMC_TLS_SERVER_NAME" ]; then
  tls_temporary=$(mktemp -d "$tls_directory/.new.XXXXXX")
  if ! openssl req -x509 -newkey rsa:2048 -sha256 -nodes -days 3650 \
    -subj "/CN=$BMC_TLS_SERVER_NAME" -addext "subjectAltName=DNS:$BMC_TLS_SERVER_NAME" \
    -keyout "$tls_temporary/tls.key" -out "$tls_temporary/tls.crt" >"$tls_temporary/openssl.log" 2>&1; then
    echo "failed to generate the self-signed BMC certificate for $BMC_TLS_SERVER_NAME:" >&2
    cat "$tls_temporary/openssl.log" >&2
    exit 1
  fi
  install -m 0644 "$tls_temporary/tls.crt" "$tls_directory/tls.crt"
  install -m 0600 "$tls_temporary/tls.key" "$tls_directory/tls.key"
  printf '%s\n' "$BMC_TLS_SERVER_NAME" >"$tls_directory/server-name"
  rm -rf "$tls_temporary"
  tls_temporary=
fi

interface_for_mac() {
  wanted=$(printf '%s' "$1" | tr 'A-F' 'a-f')
  for address_file in /sys/class/net/*/address; do
    [ "$(cat "$address_file")" = "$wanted" ] || continue
    basename "$(dirname "$address_file")"
    return 0
  done
  return 1
}

interface=$(interface_for_mac "$BMC_MAC") || {
  echo "BMC interface with MAC $BMC_MAC was not found" >&2
  exit 1
}
for attempt in $(seq 1 300); do
  if ip -4 -o address show dev "$interface" scope global | grep -q .; then
    break
  fi
  [ "$attempt" -ne 300 ] || { echo "timed out waiting for NICo DHCP lease on $interface" >&2; exit 1; }
  sleep 2
done

registry=${NICO_BMC_IMAGE%%/*}
case "$registry" in
  *.*|*:*|localhost)
    printf '%s\n' '[[registry]]' "location = \"$registry\"" 'insecure = true' \
      >/etc/containers/registries.conf.d/nico-local.conf
    ;;
esac
if ! podman image exists "$NICO_BMC_IMAGE"; then
  podman pull "$NICO_BMC_IMAGE"
fi
# Account state survives container replacement and guest reboots. The virsh
# adapter's virtual media record lives in the named Podman volume
# vm-bmc-virsh-media, because inserted media outlive the container.
install -d -m 0700 /var/lib/vm-bmc-mock
set -- \
  --state-file /var/lib/vm-bmc-mock/accounts.json \
  --port "$BMC_PORT" \
  --machine-role "$BMC_MACHINE_ROLE" \
  --state-backend libvirt \
  --hardware-profile "$BMC_HARDWARE_PROFILE" \
  --dpu-count "$BMC_DPU_COUNT" \
  --instance-index "$BMC_INSTANCE_INDEX" \
  --libvirt-domain power-target \
  --libvirt-uri vm:///system \
  --virsh-path /usr/local/libexec/vm-bmc-virsh
# bmc-mock rejects DPU firmware options for a machine without DPUs.
if [ "$BMC_DPU_COUNT" -gt 0 ]; then
  set -- "$@" \
    --dpu-bmc-firmware "$BMC_DPU_BMC_FIRMWARE" \
    --dpu-uefi-firmware "$BMC_DPU_UEFI_FIRMWARE" \
    --dpu-cec-firmware "$BMC_DPU_CEC_FIRMWARE" \
    --dpu-nic-firmware "$BMC_DPU_NIC_FIRMWARE"
  if [ -n "${BMC_DPU_BSP_FIRMWARE:-}" ]; then
    case "$BMC_DPU_BSP_FIRMWARE" in
      *[!A-Za-z0-9_./,:=@-]*) echo "invalid DPU BSP firmware" >&2; exit 2 ;;
    esac
    set -- "$@" --dpu-bsp-firmware "$BMC_DPU_BSP_FIRMWARE"
  fi
fi
if [ "$BMC_MACHINE_ROLE" = dpu ]; then
  set -- "$@" --dpu-index "$BMC_DPU_INDEX"
fi
if [ -n "$chassis_serial" ]; then
  set -- "$@" --chassis-serial "$chassis_serial"
fi
if [ -n "$media_timeout" ]; then
  set -- "$@" --virtual-media-timeout-seconds "$media_timeout"
fi
if [ "$media_queued" = true ]; then
  set -- "$@" --virtual-media-returns-when-queued
fi
if [ "$media_reinsert" = true ]; then
  set -- "$@" --reinsert-virtual-media-on-start
fi
if [ "$hpe_legacy_restart" = true ]; then
  set -- "$@" --hpe-ilo5-legacy-graceful-restart
fi
if [ -n "$tray_settle" ]; then
  set -- "$@" --tray-power-settle-seconds "$tray_settle"
fi
set -- "$@" --redfish-auth --cert-path /run/nico-bmc-tls

# virtual_media runs the virsh adapter as bmc-mock does, with its media record.
virtual_media() {
  podman run --rm --network host \
    --security-opt seccomp=unconfined \
    --volume vm-bmc-virsh-media:/var/lib/vm-bmc-virsh:rw \
    --volume /usr/local/libexec/vm-bmc-virsh:/usr/local/libexec/vm-bmc-virsh:ro \
    --entrypoint /usr/local/libexec/vm-bmc-virsh \
    "$NICO_BMC_IMAGE" --connect vm:///system "$@"
}

# bmc-mock starts with no virtual media inserted, but inserted media outlive
# the container. Eject what a previous BMC run left on the host, as a real BMC
# reset does, so the host and Redfish agree. Failures leave the media in place.
if media=$(virtual_media domblklist --details power-target); then
  for target in $(printf '%s\n' "$media" | awk 'NR > 1 && ($3 == "sdb" || $3 == "sdc") { print $3 }' | sort -u); do
    virtual_media detach-disk power-target "$target" --persistent >/dev/null ||
      echo "could not eject virtual media $target left by the previous BMC run" >&2
  done
else
  echo "could not list virtual media left by the previous BMC run" >&2
fi

# Name the adapter's entrypoint, so an image without vm-bmc-mock fails to start
# instead of serving Redfish without the VM extensions.
podman run --detach --replace --name "$container_name" --network host \
  --security-opt seccomp=unconfined \
  --entrypoint /usr/local/bin/vm-bmc-mock \
  --volume /var/lib/vm-bmc-mock:/var/lib/vm-bmc-mock:rw \
  --volume vm-bmc-virsh-media:/var/lib/vm-bmc-virsh:rw \
  --volume /usr/local/libexec/vm-bmc-virsh:/usr/local/libexec/vm-bmc-virsh:ro \
  --volume "$tls_directory:/run/nico-bmc-tls:ro" \
  ${restart_force_after:+--env "VM_BMC_GRACEFUL_RESTART_FORCE_AFTER=$restart_force_after"} \
  "$NICO_BMC_IMAGE" "$@" >/dev/null
podman logs --follow "$container_name" &
logs_pid=$!

for attempt in $(seq 1 60); do
  running=$(podman inspect --format '{{.State.Running}}' "$container_name" 2>/dev/null || true)
  if [ "$running" != true ]; then
    echo "NICo BMC container exited before its Redfish listener became ready" >&2
    exit 1
  fi
  if timeout 2 bash -c '</dev/tcp/127.0.0.1/"$1"' -- "$BMC_PORT" 2>/dev/null; then
    touch "$ready_file"
    break
  fi
  [ "$attempt" -ne 60 ] || {
    echo "timed out waiting for NICo BMC Redfish listener on port $BMC_PORT" >&2
    podman stop -t 5 "$container_name" >/dev/null 2>&1 || true
    exit 1
  }
  sleep 1
done

container_status=$(podman wait "$container_name")
case "$container_status" in
  ''|*[!0-9]*)
    echo "NICo BMC container returned invalid exit status: $container_status" >&2
    exit 1
    ;;
  *) exit "$container_status" ;;
esac
