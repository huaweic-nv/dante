#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
readonly destination="$root/certificates"
readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly bmcs=(
  csc-host-bmc:10.44.1.14 csc-dpu-bmc:10.44.1.11
  dhs-host-bmc:10.44.1.24 dhs-dpu-bmc:10.44.1.21
  dh-host-bmc:10.45.1.34 dh-dpu-bmc:10.45.1.31
  dh2-host-bmc:10.45.1.44 dh2-dpu-bmc:10.45.1.41
  dh3-host-bmc:10.45.1.54 dh3-dpu-bmc:10.45.1.51
)
# DSX_SITE_ROLES limits a rerun to some units (e.g. "dhs" after recreating it).
readonly roles=" ${DSX_SITE_ROLES:-csc dhs dh dh2 dh3} "
selected() { [[ $roles == *" ${1%%-*} "* ]]; }
# stock_dpu_bmc.units: these units' DPU BMCs run stock BlueField-3 BMC firmware, which no vm shell reaches.
readonly stock_units=" ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} "
stock_bmc() { [[ $1 == *-dpu-bmc && $stock_units == *" ${1%-dpu-bmc} "* ]]; }
# The site's certificate is a stock BMC's identity only until DPF provisions the DPU and replaces it (the same
# words as stock-dpu-bmc-units.sh, which this script does not source).
stock_dpu_bmc_certificate_replaced() {
  echo "$1: the BMC does not present the certificate the site gave it. DPF replaces a stock DPU BMC's certificate" \
    "when it provisions the DPU, and the site does not check the BMC after that: refused, not checked." >&2
}
readonly stock_address="$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/dsx-stock-dpu-bmc-address.sh"
declare -A fingerprints=()

sudo -n install -d -m 0755 -o root -g root "$destination"
for entry in "${bmcs[@]}"; do
  IFS=: read -r bmc address <<<"$entry"
  selected "$bmc" || continue
  authoritative=$(mktemp)
  presented=$(mktemp)
  trap 'rm -f -- "$authoritative" "$presented"' EXIT

  if stock_bmc "$bmc"; then
    # The firmware leases its address; it is the bootstrap one until NICo's DHCP takes over.
    address=$("$stock_address" "$bmc")
    # Stock firmware has no guest channel, but the site made this BMC's certificate and key itself and put them in
    # its flash before it first booted (build-stock-dpu-bmc-flash.py). That certificate is the authority; the BMC
    # must present exactly it, and the site's Redfish clients verify it from then on, under the name every BMC's
    # certificate carries.
    site_certificate="$root/state/stock-dpu-bmc/${bmc%-dpu-bmc}/certificate.pem"
    [[ -f $site_certificate && ! -L $site_certificate ]] || {
      echo "no site certificate for the stock DPU BMC: $bmc ($site_certificate)" >&2
      exit 1
    }
    openssl x509 -in "$site_certificate" -out "$authoritative"
    openssl x509 -in "$authoritative" -noout -ext subjectAltName | grep -q 'DNS:library-bmc' || {
      echo "the site certificate of the stock DPU BMC does not name library-bmc: $bmc" >&2
      exit 1
    }
    for attempt in {1..30}; do
      if timeout 5s openssl s_client -connect "$address:443" -showcerts </dev/null 2>/dev/null |
          openssl x509 -out "$presented" 2>/dev/null && [[ -s $presented ]]; then
        break
      fi
      sleep 2
    done
    [[ -s $presented ]] || {
      echo "BMC TLS endpoint did not become ready: $bmc ($address)" >&2
      exit 1
    }
    openssl x509 -in "$presented" -noout -checkend 3600 >/dev/null
    presented_digest=$(openssl x509 -in "$presented" -outform DER | sha256sum | awk '{print $1}')
    [[ $presented_digest == "$(openssl x509 -in "$authoritative" -outform DER | sha256sum | awk '{print $1}')" ]] || {
      echo "stock DPU BMC does not present the certificate the site gave it: $bmc ($address)" >&2
      stock_dpu_bmc_certificate_replaced "$bmc"
      exit 1
    }
    [[ -z ${fingerprints[$presented_digest]:-} ]] || {
      echo "duplicate BMC TLS identity: $bmc and ${fingerprints[$presented_digest]}" >&2
      exit 1
    }
    fingerprints[$presented_digest]=$bmc
    sudo -n install -m 0644 -o root -g root "$presented" "$destination/$bmc.pem"
    rm -f -- "$authoritative" "$presented"
    trap - EXIT
    printf 'PASS %s stock firmware presents the certificate the site gave it\n' "$bmc"
    continue
  fi

  # Establish identity through vmctl's host-key-verified guest channel before
  # accepting the certificate presented on the shared OOB network.
  "$vm" shell "$bmc" -- sudo cat /var/lib/nico-bmc/tls/tls.crt >"$authoritative"
  openssl x509 -in "$authoritative" -noout -checkend 3600 >/dev/null
  openssl x509 -in "$authoritative" -noout -ext subjectAltName |
    grep -q 'DNS:library-bmc'
  authoritative_digest=$(openssl x509 -in "$authoritative" -outform DER |
    sha256sum | awk '{print $1}')

  for attempt in {1..30}; do
    if timeout 5s openssl s_client -connect "$address:443" -servername library-bmc \
        -showcerts </dev/null 2>/dev/null |
        openssl x509 -out "$presented" 2>/dev/null && [[ -s $presented ]]; then
      break
    fi
    sleep 2
  done
  [[ -s $presented ]] || {
    echo "BMC TLS endpoint did not become ready: $bmc ($address)" >&2
    exit 1
  }
  presented_digest=$(openssl x509 -in "$presented" -outform DER |
    sha256sum | awk '{print $1}')
  [[ $presented_digest == "$authoritative_digest" ]] || {
    echo "BMC TLS identity does not match vmctl guest: $bmc ($address)" >&2
    exit 1
  }
  [[ -z ${fingerprints[$authoritative_digest]:-} ]] || {
    echo "duplicate BMC TLS identity: $bmc and ${fingerprints[$authoritative_digest]}" >&2
    exit 1
  }
  fingerprints[$authoritative_digest]=$bmc
  sudo -n install -m 0644 -o root -g root "$authoritative" "$destination/$bmc.pem"
  rm -f -- "$authoritative" "$presented"
  trap - EXIT
done
