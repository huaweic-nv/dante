#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# The DPF DPU BMC proxy (dpu-bmc-proxy/, run as the operator's system service). Routed traffic to each DPF-managed DPU
# BMC's port 443 (DPF and NICo, from the CSC or data hall cluster) is DNATed to its listener on the gateway of the BMC's
# OOB network (site-oob or dh-oob); the outer host's own Redfish calls (health checks, ~/dsx-redfish-curl.sh) still
# reach the BMC directly. The media port also serves the pinned stock BFB to DPF at /bfb/SHA256/NAME on both OOB
# gateways, the URL a site config's NICo [dpf.deployments.bf3] bfb_url names. The proxy checks that DPF's install names that BFB, each BMC installs it over RShim
# with DPF's bf.cfg and the virtual-board suffix (dpf-bfcfg/make-bfcfg-suffix.py), and the installed OS's new SSH host
# key goes from the DPU's console to vm's managed known_hosts.
# NICo's native install (the vanilla preingestion.bfb it installs to decommission a DPU, with no bf.cfg) is accepted
# next to DPF's: the proxy resolves the server NICo names with the DNS of the BMC's own OOB gateway (the area's relay
# DNS, handoff-dsx-dhcp.sh), fetches the BFB from the site's networks only, and installs the pinned BFB with the suffix
# alone when the fetched one is a well-formed BlueField-3 BFB, whose digest it records: which build NICo publishes is
# NICo's choice (dpu-bmc-proxy/native.go).
#
# A unit in stock_dpu_bmc.units (DSX_SITE_STOCK_DPU_BMC_UNITS) has a real BMC: it gets no listener, no DNAT, no
# address follower and no power follower, so DPF and NICo reach the BMC itself at its own address and nothing here is
# in its TLS path. Its BMC installs the BFB that DPF's registry serves, with DPF's bf.cfg as is, so the virtual-board
# suffix has to be in that bf.cfg already: this script writes it as NICo's [dpf] extra_bfcfg_parameters
# (state/dpf-bfcfg-extra-parameters.toml, dpf-bfcfg/site-config-bfcfg.py) for the site config NICo starts with, and
# the proxy leaves a bf.cfg that already carries the suffix alone. The media port still serves the pinned BFB to DPF.
set -Eeuo pipefail

readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
readonly assets=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly binary="$root/bin/dsx-dpu-bmc-proxy"
readonly config="$root/state/dpu-bmc-proxy.json"
readonly state="$root/state/dpu-bmc-proxy"
readonly gateway=10.45.1.1 site_gateway=10.44.1.1
readonly media_port=18600
readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
# The stock BFB DANTE qualified (nico_vm reference stock/examples/rshim/stock-bfb.json), pinned by digest.
readonly stock_bfb_name=bf-bundle-3.4.0-92_26.04_ubuntu-24.04_64k_prod.bfb
readonly stock_bfb_sha256=691173d8fa6926f79549683ce885347fdf0eee686b3eb54bd176af7b078bf8d1
readonly stock_bfb_url=${DSX_SITE_STOCK_BFB_URL:-https://content.mellanox.com/BlueField/BFBs/Ubuntu24.04/$stock_bfb_name}
readonly stock_bfb="$root/state/stock-bfb/$stock_bfb_name"
readonly suffix="$root/state/dpu-bmc-proxy-bfcfg-suffix.sh"
readonly site_config_fragment="$root/state/dpf-bfcfg-extra-parameters.toml"
readonly known_hosts="$root/state/ssh/identity.known_hosts"
# DPF's BFB download comes from the CSC and data hall clusters' networks.
readonly bfb_clients='["10.0.0.0/8"]'
# NICo's native install names its boot artifact server, which is in the same networks.
readonly native_networks=$bfb_clients
# The DPF-managed BMCs, one per DPF unit: name, bootstrap address, the proxy's listener and MAC (the follower checks
# addresses against it). The DHS DPU's BMC is on site-oob.
readonly units=(
  "dh-dpu-bmc 10.45.1.31 $gateway:18443 02:00:00:03:00:01"
  "dh2-dpu-bmc 10.45.1.41 $gateway:18444 02:00:00:04:00:01"
  "dhs-dpu-bmc 10.44.1.21 $site_gateway:18445 02:00:00:02:00:01"
  "dh3-dpu-bmc 10.45.1.51 $gateway:18446 02:00:00:05:00:01"
)

fail() { echo "configure-dsx-dpu-bmc-proxy: $*" >&2; exit 1; }

# shellcheck source=stock-dpu-bmc-units.sh
. "$assets/stock-dpu-bmc-units.sh"
stock_dpu_bmc_units >/dev/null || fail "invalid stock_dpu_bmc.units"
# bmcs: the units the proxy fronts. stock: the units whose BMC is the real firmware.
bmcs=() stock=()
for entry in "${units[@]}"; do
  if stock_dpu_bmc_unit "${entry%%-dpu-bmc *}"; then
    stock+=("$entry")
  else
    bmcs+=("$entry")
  fi
done
readonly bmcs stock

install -d -m 0700 "${stock_bfb%/*}"
if ! printf '%s  %s\n' "$stock_bfb_sha256" "$stock_bfb" | sha256sum --check --status 2>/dev/null; then
  rm -f -- "$stock_bfb" "$stock_bfb.pending"
  curl --fail --silent --show-error --location --retry 3 \
    --output "$stock_bfb.pending" "$stock_bfb_url" || fail "could not download the stock BFB"
  printf '%s  %s\n' "$stock_bfb_sha256" "$stock_bfb.pending" | sha256sum --check --status ||
    fail "stock BFB SHA-256 mismatch"
  mv -f -- "$stock_bfb.pending" "$stock_bfb"
fi
# Each vmctl stack has its own guest SSH key (vmctl #329). The installed DPU OS authorizes the key of every stack with
# a DPF DPU, so vm shell and the proxy reach each DPU with its own stack's key.
stack_keys="$root/state/dpu-stack-keys.pub"
# Every DPF DPU, on a stock BMC or not: one suffix serves them all.
dpus=()
for entry in "${units[@]}"; do
  dpus+=("${entry%%-bmc *}")
done
bash "$assets/dpu-stack-keys.sh" "$vm" "${dpus[@]}" >"$stack_keys.pending" || fail "could not read the DPU stacks' SSH keys"
mv -f -- "$stack_keys.pending" "$stack_keys"
[[ -s $stack_keys ]] || fail "could not read the DPU stacks' SSH public keys"
python3 "$assets/dpf-bfcfg/make-bfcfg-suffix.py" "$root/source/dante-nico-vm/nico-local/dsx-site.yaml" \
  "$stack_keys" "$suffix"
# With a stock BMC in the site, DPF's bf.cfg must carry the suffix itself (nothing appends it for that BMC).
if (( ${#stock[@]} )); then
  python3 "$assets/dpf-bfcfg/site-config-bfcfg.py" fragment "$suffix" "$site_config_fragment" ||
    fail "could not write NICo's extra_bfcfg_parameters for the stock DPU BMCs"
else
  rm -f -- "$site_config_fragment"
fi

(cd "$assets/dpu-bmc-proxy" && CGO_ENABLED=0 go build -trimpath -o "$binary.pending" .)
mv -f -- "$binary.pending" "$binary"
install -d -m 0700 "$state"

entries=()
for entry in ${bmcs[@]+"${bmcs[@]}"}; do
  read -r name address listen mac <<<"$entry"
  [[ -s $root/certificates/$name.pem ]] || fail "no captured certificate for $name"
  entries+=("$name" "$address" "$listen" "$root/certificates/$name.pem" "$mac")
done
python3 - "$config" "$state" "$gateway:$media_port" "$site_gateway:$media_port" "$stock_bfb" "$stock_bfb_sha256" \
  "$stock_bfb_name" "$bfb_clients" "$native_networks" "$suffix" "$vm" "$known_hosts" "${entries[@]}" <<'PY'
import json, os, sys

(path, state, media, site_media, bfb, bfb_sha256, bfb_name, bfb_clients, native_networks, suffix, vm, known_hosts,
 *fields) = sys.argv[1:]
# Each BMC powers and installs the DPU of the same unit (dh-dpu-bmc: dh-dpu), whose host (dh-host) powers it: the proxy
# stops and starts the DPU with its host, as the host's slot power does on hardware (dpu-bmc-proxy/power.go). A BMC
# resolves names with its OOB gateway's DNS, where its listener is: the proxy asks it for the server of NICo's native
# install.
bmcs = [{"name": name, "dpu": name.removesuffix("-bmc"), "host": name.removesuffix("-dpu-bmc") + "-host",
         "address": address, "listen": listen, "upstreamCA": ca, "upstreamServerName": "library-bmc", "mac": mac,
         "resolvers": [listen.rsplit(":", 1)[0] + ":53"]}
        for name, address, listen, ca, mac in zip(*[iter(fields)] * 5)]
document = {"stateDir": state, "mediaListen": media, "mediaClients": ["10.45.1.0/24", "10.44.1.0/24"],
            "mediaExtraListen": [site_media], "bfbClients": json.loads(bfb_clients), "bfbName": bfb_name,
            "stockInstall": {"bfb": bfb, "bfbSha256": bfb_sha256, "bfcfgSuffix": suffix, "vm": vm,
                             "knownHosts": known_hosts},
            "nativeInstall": {"networks": json.loads(native_networks)}, "bmcs": bmcs}
pending = path + ".pending"
with open(pending, "w", encoding="utf-8") as handle:
    json.dump(document, handle, indent=2)
os.chmod(pending, 0o600)
os.replace(pending, path)
PY

sudo tee /etc/systemd/system/dsx-dpu-bmc-proxy.service >/dev/null <<EOF
[Unit]
Description=DSX site DPF DPU BMC proxy (DPF's Redfish install, certificates and mTLS)
After=network-online.target

[Service]
User=$(id -un)
# vm shell reaches each BMC guest for the stock BFB install.
Environment=XDG_RUNTIME_DIR=/run/user/$(id -u)
ExecStart=$binary $config
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
# A BMC leases a new address from its area's NICo at ingest; the follower moves the proxy and its DNAT with it.
sudo tee /etc/systemd/system/dsx-dpu-bmc-proxy-follow.service >/dev/null <<EOF
[Unit]
Description=Keep the DSX site DPU BMC proxy on each BMC's current address

[Service]
Type=oneshot
User=$(id -un)
Environment=XDG_RUNTIME_DIR=/run/user/$(id -u)
ExecStart=/usr/bin/env bash $assets/dpu-bmc-proxy-follow.sh $config
EOF
sudo tee /etc/systemd/system/dsx-dpu-bmc-proxy-follow.timer >/dev/null <<'EOF'
[Unit]
Description=Keep the DSX site DPU BMC proxy on each BMC's current address

[Timer]
OnActiveSec=30s
OnUnitInactiveSec=20s

[Install]
WantedBy=timers.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable dsx-dpu-bmc-proxy.service >/dev/null
sudo systemctl restart dsx-dpu-bmc-proxy.service
sudo systemctl enable --now dsx-dpu-bmc-proxy-follow.timer >/dev/null

# A stock BMC answers for itself: drop any DNAT an earlier configuration of this host left for its listener.
for entry in ${stock[@]+"${stock[@]}"}; do
  read -r name address listen mac <<<"$entry"
  while read -r _ chain spec; do
    [[ -n $chain ]] || continue
    read -ra spec <<<"$spec"
    sudo iptables -t nat -D "$chain" "${spec[@]}"
  done < <(sudo iptables -t nat -S PREROUTING | grep -F -- "--to-destination $listen" || true)
  echo "$name: stock BlueField-3 BMC firmware; DPF and NICo reach it directly at its own address"
done
for entry in ${bmcs[@]+"${bmcs[@]}"}; do
  read -r name address listen mac <<<"$entry"
  rule=(-d "$address/32" -p tcp --dport 443 -j DNAT --to-destination "$listen")
  sudo iptables -t nat -C PREROUTING "${rule[@]}" 2>/dev/null || sudo iptables -t nat -A PREROUTING "${rule[@]}"
  # The service root is unauthenticated; it answers once the proxy reaches the BMC.
  curl --silent --fail --insecure --output /dev/null --retry 30 --retry-delay 2 --retry-all-errors "https://$listen/redfish/v1" ||
    fail "the proxy for $name does not answer on $listen"
done
# The URLs a site config's [dpf.deployments.bf3] bfb_url can name: the CSC's DHS DPU on site-oob, the data hall's DPUs on
# dh-oob.
for media_gateway in "$site_gateway" "$gateway"; do
  bfb_path="http://$media_gateway:$media_port/bfb/$stock_bfb_sha256/$stock_bfb_name"
  curl --silent --fail --head --output /dev/null --retry 10 --retry-delay 1 --retry-all-errors "$bfb_path" ||
    fail "the pinned BFB is not served at $bfb_path"
done
echo PASS
