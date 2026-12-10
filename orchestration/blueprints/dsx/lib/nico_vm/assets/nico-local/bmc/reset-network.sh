#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
#
# Restart the BMC's DHCP-addressed interfaces after a BMC factory reset.
#
# A BMC restarts when it is reset to factory defaults: its interfaces go away and
# its DHCP clients start again without a lease. bmc-mock's libvirt backend
# restores only the BMC's own state, so this guest would keep its leases and send
# nothing until an ordinary renewal. With BMC_FACTORY_RESET_NETWORK=true this
# service watches the factory reset count that bmc-mock saves with its accounts.
# When the count rises, every interface that holds a DHCPv4 lease is taken down,
# loses its leased addresses, comes back up and gets a new DHCP client, so its
# next DHCP message is a new request and never a renewal. Static addresses, and
# interfaces without a lease, are left alone. Each reset is appended to
# events.log. An interface that is down for a reset is listed in the pending
# file until it is back up with a new DHCP client; a stop during that time, the
# next start and every later read try again.
#
# The count to start from is recorded by "baseline", which vm-bmc-mock.service
# runs before it starts the simulator, so no reset can be accepted first.
#
# usage: vm-bmc-reset-network [PASSES]   (PASSES bounds the reads; for checks)
#        vm-bmc-reset-network baseline
set -eu

. /etc/vm/bmc-defaults
. /etc/vm/environment

case ${BMC_FACTORY_RESET_NETWORK:-false} in
  true) ;;
  false) exit 0 ;;
  *) echo "invalid BMC_FACTORY_RESET_NETWORK" >&2; exit 2 ;;
esac
# Seconds the interfaces stay up after a reset is seen, so its own HTTP exchange
# can finish, and seconds they stay down, standing in for the BMC's restart.
grace=${BMC_FACTORY_RESET_NETWORK_GRACE:-3}
outage=${BMC_FACTORY_RESET_NETWORK_OUTAGE:-5}
passes=${1:-0}
[ "$passes" != baseline ] || passes=0
for numeric in "$grace" "$outage" "$passes"; do
  case "$numeric" in *[!0-9]*|'') echo "invalid numeric BMC reset network configuration" >&2; exit 2 ;; esac
done

state=/var/lib/vm-bmc-mock/accounts.json
record=/var/lib/vm-bmc-reset-network
install -d -m 0700 "$record"

now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

# The saved factory reset count: empty while there is no readable state, 0 for a
# state saved before any reset. Nothing else is read from the file, which also
# holds the BMC's accounts.
generation() {
  [ -r "$state" ] || return 0
  count=$(tr -d '\n' <"$state" |
    sed -n 's/.*"factory_reset_generation"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  printf '%s\n' "${count:-0}"
}

# Interfaces that hold a DHCPv4 lease, and one interface's leased addresses.
leased() { ip -4 -o address show scope global dynamic | awk '{print $2}' | sort -u; }
leases() { ip -4 -o address show dev "$1" scope global dynamic | awk '{print $4}' | tr '\n' ',' | sed 's/,$//'; }

event() { printf '%s\n' "$*" >>"$record/events.log"; }

# Bring an interface up with a new DHCP client, with no lease to renew or to ask
# for again. Prints what failed, if anything.
bring_up() {
  failed=
  ip link set dev "$1" up >&2 || failed=link-up
  networkctl reconfigure "$1" >&2 || failed=${failed:+$failed,}dhcp-client
  printf '%s' "$failed"
}

# The pending file names the interfaces a restart has taken down and not yet
# brought back up with a new DHCP client.
pend() { grep -qx "$1" "$record/pending" 2>/dev/null || printf '%s\n' "$1" >>"$record/pending"; }
unpend() {
  grep -vx "$1" "$record/pending" >"$record/pending.next" || true
  mv -f "$record/pending.next" "$record/pending"
}

# Finish the restart of every pending interface. One that still fails stays
# pending for the next read; its failure is recorded once per run.
reported=
restore() {
  [ -s "$record/pending" ] || return 0
  unfinished=$(cat "$record/pending")
  for interface in $unfinished; do
    failed=$(bring_up "$interface")
    if [ -z "$failed" ]; then
      unpend "$interface"
      echo "$interface was left down by an unfinished restart; brought up with a new DHCP client"
      event "seen=$(now) interface=$interface action=restore"
      continue
    fi
    case " $reported " in *" $interface "*) continue ;; esac
    reported="$reported $interface"
    echo "$interface was left down by an unfinished restart and cannot be brought up yet: $failed" >&2
    event "seen=$(now) interface=$interface action=failed-restore reason=$failed"
  done
}

restart() {
  reset=$1
  seen=$(now)
  interfaces=$(leased)
  if [ -z "$interfaces" ]; then
    echo "factory reset $reset: no interface holds a DHCP lease; network left as is"
    event "generation=$reset seen=$seen action=none reason=no-dhcp-lease"
    return 0
  fi
  sleep "$grace"
  for interface in $interfaces; do
    before=$(leases "$interface")
    pend "$interface"
    if ! ip link set dev "$interface" down; then
      unpend "$interface"
      echo "factory reset $reset: could not take $interface down; left as is" >&2
      event "generation=$reset seen=$seen interface=$interface action=failed reason=link-down before=${before:-none}"
      continue
    fi
    down=$(now)
    # Only the leased addresses: a static address on the same interface stays.
    ip -4 address flush dev "$interface" scope global dynamic || true
    sleep "$outage"
    failed=$(bring_up "$interface")
    if [ -n "$failed" ]; then
      # It stays pending: later reads try again.
      echo "factory reset $reset: $interface went down $down and was not restarted cleanly: $failed" >&2
      event "generation=$reset seen=$seen interface=$interface action=failed reason=$failed before=${before:-none} down=$down"
      continue
    fi
    unpend "$interface"
    up=$(now)
    after=$(leases "$interface")
    echo "factory reset $reset: $interface down $down, up $up, DHCP restarted without a lease"
    event "generation=$reset seen=$seen interface=$interface action=dhcp-restart before=${before:-none} down=$down up=$up after-restart=${after:-none}"
  done
}

# The count to start from, recorded once. Resets counted before this service
# was first enabled are not replayed. A BMC with no saved state yet has never
# been reset, so its count starts at 0. On later starts the recorded count is
# the last reset whose restart completed, so one that was saved while this
# service was not running, or whose restart was interrupted, is handled then.
baseline() {
  [ ! -s "$record/generation" ] || return 0
  current=$(generation)
  printf '%s\n' "${current:-0}" >"$record/generation"
  echo "watching the saved factory reset count from ${current:-0}"
}

if [ "${1:-}" = baseline ]; then
  baseline
  exit 0
fi

trap 'restore; exit 0' TERM INT
# Normally a no-op: the simulator's unit recorded the baseline before it started.
baseline
read_count=0
while :; do
  restore
  current=$(generation)
  if [ -n "$current" ]; then
    known=$(cat "$record/generation")
    case "$known" in *[!0-9]*|'') known=$current ;; esac
    if [ "$current" -ne "$known" ]; then
      # A lower count means the BMC's state was replaced; follow it. A reset is
      # recorded only after its restart has gone through every interface, so one
      # that was interrupted is run again: a second restart of an interface is
      # harmless, a missed one is not.
      [ "$current" -lt "$known" ] || restart "$current"
      printf '%s\n' "$current" >"$record/generation"
    fi
  fi
  read_count=$((read_count + 1))
  [ "$passes" -eq 0 ] || [ "$read_count" -lt "$passes" ] || break
  sleep 2
done
