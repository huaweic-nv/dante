#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Build vm-source.tar.gz, the VM source of the dsx-site catalog (dsx-site.sh build_vm_source): vmctl at the vmctl
# commit, with the emulated devices the site runs (mlx5, power_reset_controller, rshim) taken from vmctl-library at
# the vmctl-library commit, where the device models now live. dsx-site.sh owns both pins and passes them here.
# Nothing is patched; only the devices' go.mod replace directives point at this tree.
#
#   build-vm-source.sh <vmctl clone> <vmctl commit> <vmctl-library clone> <vmctl-library commit> <output.tar.gz>
#
# The archive is deterministic: sorted entries, root ownership, normalized modes and the vmctl commit time, so the
# same revisions always give the same SHA-256.
set -Eeuo pipefail

# Core directories bring-up neither builds nor reads.
readonly EXCLUDED=(.codex .github docs examples integration)
readonly LIBRARY_DEVICES=(mlx5 power_reset_controller rshim)
# Taken when the vmctl-library commit has it: the BlueField FRU and IPMB device of a stock BlueField-3 DPU BMC
# (stock_dpu_bmc.units). A commit without it gives the same archive as before.
readonly OPTIONAL_LIBRARY_DEVICES=(bluefield-fru)

fail() { echo "build-vm-source: $*" >&2; exit 1; }

(($# == 5)) ||
  fail "usage: build-vm-source.sh <vmctl clone> <vmctl commit> <vmctl-library clone> <vmctl-library commit> <output.tar.gz>"
vmctl=$1 VMCTL_REVISION=$2 library=$3 LIBRARY_REVISION=$4 output=$5
[[ $VMCTL_REVISION =~ ^[0-9a-f]{40}$ && $LIBRARY_REVISION =~ ^[0-9a-f]{40}$ ]] || fail "the commits must be full 40-character SHA-1s"
[[ $(git -C "$vmctl" cat-file -t "$VMCTL_REVISION" 2>/dev/null) == commit ]] || fail "vmctl clone lacks commit $VMCTL_REVISION"
[[ $(git -C "$library" cat-file -t "$LIBRARY_REVISION" 2>/dev/null) == commit ]] ||
  fail "vmctl-library clone lacks commit $LIBRARY_REVISION"
[[ $(git -C "$vmctl" show "$VMCTL_REVISION:go.mod" | head -1) == 'module github.com/NVIDIA/vmctl' ]] ||
  fail "$VMCTL_REVISION is not vmctl"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
tree="$work/tree"
mkdir "$tree"
git -C "$vmctl" archive "$VMCTL_REVISION" | tar -x -C "$tree"
for excluded in "${EXCLUDED[@]}"; do
  rm -rf -- "${tree:?}/$excluded"
done
devices=("${LIBRARY_DEVICES[@]}")
for device in "${OPTIONAL_LIBRARY_DEVICES[@]}"; do
  if git -C "$library" cat-file -e "$LIBRARY_REVISION:devices/$device/go.mod" 2>/dev/null; then
    devices+=("$device")
  fi
done
for device in "${devices[@]}"; do
  rm -rf -- "${tree:?}/devices/$device"
  git -C "$library" archive "$LIBRARY_REVISION" "devices/$device" | tar -x -C "$tree"
  # vmctl-library builds its devices against the core in its deps/vmctl submodule; here the core is this tree.
  python3 - "$tree/devices/$device/go.mod" <<'EOF'
import sys
path = sys.argv[1]
text = open(path).read()
new = """// Checkout builds and tests use this repository; vm builds use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../..
"""
for old in ("""// Use the Core revision pinned by the deps/vmctl submodule for checkout builds.
// Switch to a tagged vmctl dependency after the first Core release.
// Device package builds through vm use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../../deps/vmctl
""", """// Use the Core revision pinned by the deps/vmctl submodule for checkout builds.
// Device package builds through vm use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../../deps/vmctl
""", """// Checkout builds use the Core revision pinned by deps/vmctl.
// Device builds through vm use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../../deps/vmctl
"""):
    if text.count(old) == 1:
        open(path, "w").write(text.replace(old, new))
        break
else:
    sys.exit(f"{path}: unexpected vmctl replace directive")
EOF
done

commit_time=$(git -C "$vmctl" log -1 --format=%ct "$VMCTL_REVISION")
# Where each commit comes from, for VM-SOURCE.md: main (the dsx-site pins) unless the caller names another source.
cat >"$tree/VM-SOURCE.md" <<EOF
# DSX site VM source

- vmctl \`$VMCTL_REVISION\` (${VM_SOURCE_VMCTL_FROM:-main}), without ${EXCLUDED[*]}
- \`devices/\`: ${devices[*]} from vmctl-library \`$LIBRARY_REVISION\` (${VM_SOURCE_LIBRARY_FROM:-main}), with
  their \`replace\` pointing at this tree instead of vmctl-library's \`deps/vmctl\` submodule

Built by DANTE's dsx-site \`build-vm-source.sh\`. Bring-up applies the DSX site patches.
\`source-manifest.sha256\` lists every other file.
EOF
(cd "$tree" && find . -type f ! -name source-manifest.sha256 ! -name VM-SOURCE.md -print0 | LC_ALL=C sort -z |
  xargs -0 shasum -a 256 | sed 's#  \./#  #' >source-manifest.sha256)

python3 - "$tree" "$output" "$commit_time" <<'EOF'
import gzip, io, os, stat, sys, tarfile
root, output, mtime = sys.argv[1], sys.argv[2], int(sys.argv[3])
entries = []
for directory, dirs, files in os.walk(root):
    dirs.sort()
    for name in sorted(dirs + files):
        path = os.path.join(directory, name)
        entries.append((os.path.relpath(path, root), path))
entries.sort()
buffer = io.BytesIO()
with tarfile.open(fileobj=buffer, mode="w", format=tarfile.PAX_FORMAT) as tar:
    for name, path in entries:
        info = tar.gettarinfo(path, arcname=name)
        info.uid = info.gid = 0
        info.uname = info.gname = ""
        info.mtime = mtime
        if info.isdir():
            info.mode = 0o755
        elif info.isfile():
            info.mode = 0o755 if os.stat(path).st_mode & stat.S_IXUSR else 0o644
        if info.isfile():
            with open(path, "rb") as handle:
                tar.addfile(info, handle)
        else:
            tar.addfile(info)
with open(output, "wb") as handle:
    with gzip.GzipFile(filename="", mode="wb", fileobj=handle, mtime=0, compresslevel=9) as compressed:
        compressed.write(buffer.getvalue())
EOF
echo "$(shasum -a 256 "$output" | awk '{print $1}')  $output"
