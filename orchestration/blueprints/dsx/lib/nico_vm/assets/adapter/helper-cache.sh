#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

# Source this file from the DANTE-owned source tree. Each entry contains one
# reusable executable; deployment identities, credentials, and disks stay out.
dante_vm_build_helper() {
  local architecture=$1 output=$2 package=$3
  shift 3
  local source_root=${DANTE_DPF_SOURCE:?} state=${VM_STATE_DIR:?}
  local cgo=${DANTE_VM_HELPER_CGO:-0} compiler=${CC:-gcc}
  local go_binary key directory stage status actual recorded tool_directory inventory names input
  local build_directory=$package build_package=. go_environment
  local -a inputs=() compiler_inputs=()
  if [[ -f $package ]]; then build_directory=$(dirname "$package"); build_package=$(basename "$package"); fi
  if [[ ${DANTE_VM_ARTIFACT_REGISTRY+x} && -z $DANTE_VM_ARTIFACT_REGISTRY ]]; then
    mkdir -p "$(dirname "$output")" || return 1
    (cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" CC="$compiler" \
      go build -trimpath -buildvcs=false "$@" -o "$output" "$build_package")
    return $?
  fi
  # The cache needs vm's artifacts command, which a vmctl built from public
  # source does not have. Say so before inspecting the package.
  mkdir -p "$state" || return 1
  if ! "$VM_BIN" --state-dir "$state" artifacts key --input "$source_root/dante/helper-cache.sh" >/dev/null; then
    echo "artifact_cache is enabled, but '$VM_BIN artifacts key' failed. A vmctl built from public source has no artifacts command: set artifact_cache: false for build-nico-vm-images and build-nico-vm-runtime, or use a vm that provides it." >&2
    return 1
  fi
  go_binary=$(cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" go env GOROOT) || return 1
  go_binary=$go_binary/bin/go
  tool_directory=$(cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" go env GOTOOLDIR) || return 1
  go_environment=$(cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" go env -json GOVERSION GOAMD64 GOARM64 GOEXPERIMENT GOFLAGS CGO_CFLAGS CGO_CPPFLAGS CGO_CXXFLAGS CGO_LDFLAGS) || return 1
  inventory=$(mktemp "$state/.helper-packages.XXXXXXXX") || return 1
  names=$(mktemp "$state/.helper-inputs.XXXXXXXX") || { rm -f -- "$inventory"; return 1; }
  # Inspect the same package/target/flags that build will use, including local
  # SDK imports, embedded assets, module files and standard-library sources.
  # Unrelated helpers and deployment-specific proxy paths are not inputs.
  if ! (cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" CC="$compiler" \
    go list -deps -json -trimpath -buildvcs=false "$@" "$build_package") >"$inventory"; then
    rm -f -- "$inventory" "$names"; return 1
  fi
  if ! python3 - "$inventory" >"$names" <<'PY'
import json
from pathlib import Path
import sys
text = Path(sys.argv[1]).read_text()
decoder = json.JSONDecoder()
files = {}
while text.strip():
    package, end = decoder.raw_decode(text.lstrip())
    text = text.lstrip()[end:]
    if package.get("Error") or package.get("DepsErrors") or package.get("Incomplete"):
        raise ValueError("helper dependency inventory is incomplete")
    directory = Path(package["Dir"])
    for field in ("GoFiles", "CgoFiles", "CFiles", "CXXFiles", "MFiles", "HFiles", "FFiles", "SFiles", "SwigFiles", "SwigCXXFiles", "SysoFiles", "EmbedFiles"):
        for name in package.get(field, []):
            files[package["ImportPath"] + "/" + name] = directory / name
    module = package.get("Module", {})
    if module.get("GoMod"):
        mod = Path(module["GoMod"])
        files["module:" + module["Path"] + "/go.mod"] = mod
        if mod.with_name("go.sum").is_file():
            files["module:" + module["Path"] + "/go.sum"] = mod.with_name("go.sum")
if not files:
    raise ValueError("helper source inventory is empty")
for index, (label, path) in enumerate(sorted(files.items())):
    if not path.is_file():
        raise ValueError("helper dependency is not a file: " + str(path))
    for value in ("--input", str(path), "--arg", "source-%06d=%s" % (index, label)):
        sys.stdout.buffer.write(value.encode() + b"\0")
PY
  then
    rm -f -- "$inventory" "$names"; return 1
  fi
  while IFS= read -r -d '' input; do inputs+=("$input"); done <"$names"
  rm -f -- "$inventory" "$names"
  if [[ $cgo == 1 ]]; then
    local cc_path cc_libc
    cc_path=$(command -v "$compiler") || return 1
    cc_libc=$("$compiler" -print-file-name=libc.so.6) || return 1
    [[ -f $cc_libc ]] || { echo 'C compiler must resolve its target libc.so.6' >&2; return 1; }
    compiler_inputs=(--input "$cc_path" --input "$cc_libc" --arg "cc-version=$("$compiler" --version)")
  fi
  key=$("$VM_BIN" --state-dir "$state" artifacts key \
    --input "$source_root/dante/helper-cache.sh" \
    --input "$go_binary" --input "$tool_directory/compile" --input "$tool_directory/link" \
    --arg "helper-schema=vm.helper/build/v2" --arg "package=${package#"$source_root"/}" \
    --arg "architecture=$architecture" --arg "cgo=$cgo" \
    --arg "go-env=$go_environment" \
    --arg "flags=-trimpath -buildvcs=false $*" "${inputs[@]}" "${compiler_inputs[@]}") || return 1
  directory=$state/dante-helper-cache/$key
  if [[ -f $directory/binary && -f $directory/content.sha256 && ! -L $directory/binary && ! -L $directory/content.sha256 ]]; then
    actual=$(sha256sum "$directory/binary" | awk '{ print $1 }') || return 1
    recorded=$(cat "$directory/content.sha256") || return 1
    [[ $actual == "$recorded" && -x $directory/binary ]] || { echo 'cached helper content failed verification' >&2; return 1; }
  else
    [[ ! -e $directory ]] || { echo 'incomplete helper cache entry exists' >&2; return 1; }
    mkdir -p "$state/dante-helper-cache" || return 1
    stage=$(mktemp -d "$state/dante-helper-cache/.build.XXXXXXXX") || return 1
    if "$VM_BIN" --state-dir "$state" artifacts restore --kind helpers --key "$key" --directory "$stage"; then
      :
    else
      status=$?
      if [[ $status != 3 ]]; then rm -rf -- "$stage"; return "$status"; fi
      if ! (cd "$build_directory" && GOWORK=off GOOS=linux GOARCH="$architecture" CGO_ENABLED="$cgo" CC="$compiler" \
        go build -trimpath -buildvcs=false "$@" -o "$stage/binary" "$build_package"); then
        rm -rf -- "$stage"; return 1
      fi
      sha256sum "$stage/binary" | awk '{ print $1 }' >"$stage/content.sha256"
    fi
    [[ -f $stage/binary && ! -L $stage/binary && -x $stage/binary && -f $stage/content.sha256 && ! -L $stage/content.sha256 ]] || {
      echo 'restored helper package is incomplete' >&2; rm -rf -- "$stage"; return 1;
    }
    actual=$(sha256sum "$stage/binary" | awk '{ print $1 }')
    [[ $actual == "$(cat "$stage/content.sha256")" ]] || {
      echo 'restored helper content failed verification' >&2; rm -rf -- "$stage"; return 1;
    }
    mv "$stage" "$directory" || return 1
  fi
  # A previously local-only build can be published when the workflow enables
  # publication later. The CLI skips this operation in read-only cache mode.
  "$VM_BIN" --state-dir "$state" artifacts push --kind helpers --key "$key" --directory "$directory" || return 1
  install -d -m 0755 "$(dirname "$output")" || return 1
  install -m 0755 "$directory/binary" "$output"
}
