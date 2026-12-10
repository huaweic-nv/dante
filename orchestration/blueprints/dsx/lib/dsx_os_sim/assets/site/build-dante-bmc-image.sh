#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Build the NICo BMC container the BMC guests run: DANTE's vm-bmc-mock adapter (nico-local/bmc-mock: the adapter crate,
# its Cargo.lock update and the Containerfile) in DANTE's pinned, unpatched bmc-mock source (source.env), as DANTE's
# build-bmc-mock.sh builds it. DANTE's run-bmc.sh starts it with the adapter's entrypoint.
set -Eeuo pipefail

[[ $# -eq 2 ]] || {
  echo "usage: $0 DANTE_NICO_LOCAL_DIR OUTPUT_REFERENCE_FILE" >&2
  exit 2
}
readonly nico_local_dir=$(cd -- "$1" && pwd)
readonly output_reference=$2
readonly adapter_inputs="$nico_local_dir/bmc-mock"
# DANTE's pinned bmc-mock source (nico-local/bmc-mock/source.env) and the digest of GitHub's archive of it.
readonly source_commit=018bb3322d3c9cb58622e1cf01f0515e149f506e
readonly source_sha256=2d8f67d810ff5b0b424e12d6771cc770c2de67c1ff92f291884661f4509954ed
readonly source_url="${DSX_SITE_INFRA_CONTROLLER_ARCHIVE_URL:-https://github.com/dsx-ai-factory/infra-controller/archive}/$source_commit.tar.gz"
readonly debian_mirror=${DSX_SITE_DEBIAN_URL:-http://deb.debian.org/debian}
readonly image_tag=localhost/nico/bmc-mock:dsx-site
readonly image_archive="$output_reference.oci.tar"
# A publisher build may supply the pinned archive; the pin still applies.
readonly source_archive_input=${DSX_BMC_SOURCE_ARCHIVE:-}
readonly host_arch=${DSX_SITE_HOST_ARCH:-amd64}
[[ $host_arch == amd64 || $host_arch == arm64 ]] || {
  echo "unsupported BMC image architecture: $host_arch" >&2
  exit 1
}

if [[ -n $source_archive_input ]]; then
  [[ -f $source_archive_input && ! -L $source_archive_input ]] || {
    echo "BMC source archive is not a regular file: $source_archive_input" >&2
    exit 1
  }
fi

for command_name in curl find patch podman sha256sum tar; do
  command -v "$command_name" >/dev/null 2>&1 || {
    echo "required BMC build command is unavailable: $command_name" >&2
    exit 1
  }
done

temporary=$(mktemp -d)
trap 'rm -rf -- "$temporary"' EXIT
archive="$temporary/infra-controller.tar.gz"
if [[ -n $source_archive_input ]]; then
  cp -- "$source_archive_input" "$archive"
else
  curl --fail --location --silent --show-error --retry 3 --output "$archive" "$source_url"
fi
printf '%s  %s\n' "$source_sha256" "$archive" | sha256sum --check --status || {
  echo "BMC source archive digest mismatch: $source_url" >&2
  exit 1
}
tar -xzf "$archive" -C "$temporary"
source_dir="$temporary/infra-controller-$source_commit"

grep -qx "BMC_SOURCE_REVISION=$source_commit" "$adapter_inputs/source.env" || {
  echo "DANTE's bmc-mock source pin does not match $source_commit" >&2
  exit 1
}
for input in adapter/Cargo.toml adapter/Cargo.lock.patch Containerfile; do
  [[ -f "$adapter_inputs/$input" && ! -L "$adapter_inputs/$input" ]] || {
    echo "BMC adapter input is missing: $input" >&2
    exit 1
  }
done
# The adapter's identity covers every embedded build input, as DANTE's build-bmc-mock.sh labels it.
adapter_digest=$(cd "$adapter_inputs" && find . -type f ! -name source.env | LC_ALL=C sort |
  while IFS= read -r input; do sha256sum "${input#./}"; done | sha256sum | awk '{print $1}')
[[ $adapter_digest =~ ^[0-9a-f]{64}$ ]] || { echo "invalid BMC adapter input digest" >&2; exit 1; }
# Upstream bmc-mock is used unpatched; the adapter joins the workspace with its lock update. Exact application only.
for required in crates/bmc-mock/Cargo.toml Cargo.lock; do
  [[ -f "$source_dir/$required" ]] || { echo "BMC source is missing $required" >&2; exit 1; }
done
[[ ! -e "$source_dir/crates/vm-bmc-mock" ]] || { echo "BMC source already contains crates/vm-bmc-mock" >&2; exit 1; }
patch --forward --batch --fuzz=0 --directory "$source_dir" -p1 --dry-run \
  <"$adapter_inputs/adapter/Cargo.lock.patch" >/dev/null || {
  echo "bmc-mock source is incompatible with adapter/Cargo.lock.patch" >&2
  exit 1
}
install -d -m 0755 "$source_dir/crates/vm-bmc-mock"
(cd "$adapter_inputs/adapter" && tar --exclude=.git -cf - Cargo.toml src testdata) |
  tar -xf - -C "$source_dir/crates/vm-bmc-mock"
patch --forward --batch --fuzz=0 --directory "$source_dir" -p1 <"$adapter_inputs/adapter/Cargo.lock.patch"

# The Containerfile pins its base images by digest under Docker Hub short names, which the host's Podman does not
# resolve (no unqualified-search registries): qualify them. DEBIAN_MIRROR replaces their Debian sources.
base_image() {
  local value
  value=$(sed -n "s/^ARG $1=//p" "$adapter_inputs/Containerfile")
  [[ $value =~ ^[a-z0-9][a-z0-9._-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$ ]] || {
    echo "DANTE's Containerfile has no pinned Docker Hub $1" >&2
    exit 1
  }
  printf '%s/library/%s\n' "${DSX_SITE_DOCKER_HUB:-docker.io}" "$value"
}
rust_image=$(base_image RUST_IMAGE)
runtime_image=$(base_image RUNTIME_IMAGE)
podman build --platform "linux/$host_arch" \
  --build-arg RUST_IMAGE="$rust_image" --build-arg RUNTIME_IMAGE="$runtime_image" \
  --build-arg DEBIAN_MIRROR="$debian_mirror" \
  --build-arg VERSION="dsx-site-$source_commit" \
  --build-arg CI_COMMIT_SHORT_SHA="$source_commit" \
  --label "org.opencontainers.image.revision=$source_commit" \
  --label "io.dante.bmc.runtime-patch.sha256=$adapter_digest" \
  --file "$adapter_inputs/Containerfile" \
  --tag "$image_tag" \
  "$source_dir"
pending="$image_archive.pending"
rm -f -- "$pending"
podman save --format oci-archive --output "$pending" "$image_tag"
chmod 0600 "$pending"
mv -f -- "$pending" "$image_archive"
sha256sum "$image_archive" >"$image_archive.sha256"
printf '%s\n' "$image_tag" >"$output_reference"
