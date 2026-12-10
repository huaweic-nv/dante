# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Build a BF-26.04-8 flash pair for the vmctl BlueField-3 board."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
from urllib.request import urlopen
import zlib

import yaml

HERE = Path(__file__).resolve().parent
FRU_LIBRARY_REVISION = "26b623dda122ff8298502df5f36c9d456ddc2333"
FRU_LIBRARY_ARCHIVE_SHA256 = "affa178482ff262396a99bc34ebdb23de5a94550cc0504cd6a6403419dcbb269"
FRU_LIBRARY_REPOSITORY = "https://github.com/dsx-ai-factory/vmctl-library.git"
FLASH_SHA = "1bb372d9f5b58ec260abaabd5f5d4cb4630392e30fb955429b24402b1be5c01e"
PACKAGE_SHA = "b6f4c7009afd049614ab8ac041ea9bdc8fa046117b2ab507b77b655dd6149bee"
MIB = 1024 * 1024
ROOTFS = 10 * MIB
VENDOR_DOWNLOAD_SHA = "5f7f0e4e3f252658fdbd44501f9000200797e1e6a6b8a92fd60a36f6a6f66719"
VENDOR_CURL = b'curl "${curl_options[@]}" -o "$outputPath" "$url" >>"$LOG_FILE" 2>&1 < /dev/null &'
BATCHED_CURL = rb'''if [[ "$outputPath" =~ ^/dev/rshim[0-9]+/boot$ && -c "$outputPath" ]]; then
    (
        set -o pipefail
        batch_dir=$(mktemp -d /tmp/bfb-batch.XXXXXX) || exit 1
        trap 'rm -rf -- "$batch_dir"' EXIT
        {
            curl_rc=0
            curl "${curl_options[@]}" -w '%{stderr}%{json}\n' -o - "$url" 2>>"$LOG_FILE" < /dev/null || curl_rc=$?
            printf '%s\n' "$curl_rc" > "$batch_dir/status"
            exit "$curl_rc"
        } | /usr/local/libexec/bf3-bfb-writer "$outputPath" "$batch_dir/status" 2>>"$LOG_FILE"
    ) &
else
    ''' + VENDOR_CURL + b'''
fi'''


def payload(path):
    data = Path(path).read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    if digest == FLASH_SHA:
        return data
    if digest == PACKAGE_SHA:
        # The signed release has a 1,209-byte prefix and omits the last
        # erased 4 KiB of the emulated 64 MiB boot flash.
        flash = data[1209:].ljust(64 * MIB, b"\xff")
        if hashlib.sha256(flash).hexdigest() == FLASH_SHA:
            return flash
    raise ValueError("expected the BF-26.04-8 .fwpkg or its verified 64 MiB flash image")


def boot_environment(mac):
    # BF-26.04-8 compiled-in defaults plus the modeled management MAC.
    variables = ["baudrate=115200", "bootargs=console=ttyS4,115200n8 mem.devmem=y root=/dev/ram rw loglevel=4",
                 "bootcmd=bootm 20100000#conf-aspeed-bmc-nvidia-moonraker.dtb", "bootdelay=2",
                 "stderr=serial@1e784000", "stdin=serial@1e784000", "stdout=serial@1e784000",
                 "verify=yes", "eth2addr=" + mac]
    data = ("\0".join(variables) + "\0\0").encode("ascii").ljust(0x40000 - 4, b"\0")
    return struct.pack("<I", zlib.crc32(data)) + data


def patch_http_download(vendor):
    if hashlib.sha256(vendor).hexdigest() != VENDOR_DOWNLOAD_SHA or vendor.count(VENDOR_CURL) != 1:
        raise ValueError("unexpected BF-26.04-8 http-download script")
    return vendor.replace(VENDOR_CURL, BATCHED_CURL)


def prepare(directory, firmware, large_writes, mac, overlay=None):
    directory.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=directory) as staging:
        tmp = Path(staging)
        cow = tmp / "rwfs/cow"
        wants = cow / "etc/systemd/system/multi-user.target.wants"
        wants.mkdir(parents=True)
        (wants / "rshim.service").symlink_to("/usr/lib/systemd/system/rshim.service")
        if large_writes:
            daemon = cow / "usr/sbin/rshim"
            daemon.parent.mkdir(parents=True)
            with (tmp / "vendor").open("wb") as out:
                subprocess.run(["unsquashfs", "-o", str(ROOTFS), "-cat", firmware, "usr/sbin/rshim"],
                               stdout=out, check=True)
            subprocess.run([sys.executable, HERE / "patch-bf3-usb.py", tmp / "vendor", daemon], check=True)
            downloader = cow / "usr/bin/http-download"
            downloader.parent.mkdir(parents=True)
            vendor = subprocess.check_output(
                ["unsquashfs", "-o", str(ROOTFS), "-cat", firmware, "usr/bin/http-download"])
            downloader.write_bytes(patch_http_download(vendor))
            downloader.chmod(0o755)
            writer = cow / "usr/local/libexec/bf3-bfb-writer"
            writer.parent.mkdir(parents=True)
            subprocess.run(["go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
                            "-o", writer, HERE / "bf3-bfb-writer.go"],
                           env=dict(os.environ, GOOS="linux", GOARCH="arm", GOARM="7", CGO_ENABLED="0"),
                           check=True)
            writer.chmod(0o755)
        # Build-host umask must not restrict guest access to /etc or /usr.
        if overlay is not None:
            shutil.copytree(overlay, cow, dirs_exist_ok=True)
        for directory_path, _, _ in os.walk(tmp / "rwfs"):
            Path(directory_path).chmod(0o755)
        subprocess.run(["mkfs.jffs2", "--little-endian", "--faketime", "--squash-uids",
                        "--eraseblock=65536", "--root", tmp / "rwfs", "--output", tmp / "rw.jffs2"], check=True)
        rwfs = (tmp / "rw.jffs2").read_bytes()
        if len(rwfs) > 16 * MIB:
            raise ValueError("writable overlay exceeds the BF3 rwfs partition")
        raw = tmp / "rw.raw"
        with raw.open("wb") as out:
            for _ in range(128):
                out.write(b"\xff" * MIB)
            out.seek(0)
            out.write(boot_environment(mac))
            out.write(rwfs)
        subprocess.run(["qemu-img", "convert", "-f", "raw", "-O", "qcow2", "-c",
                        raw, tmp / "flash.qcow2"], check=True)
        (directory / "inputs").mkdir(exist_ok=True)
        (tmp / "flash.qcow2").replace(directory / "inputs/flash.qcow2")
        shutil.copyfile(HERE / "stock-dpu-bmc.pkr.hcl", directory / "Image.pkr.hcl")



def fru_revision(config):
    revision = config.get("vmctl_library_revision", "")
    if revision == "":
        return FRU_LIBRARY_REVISION
    if not isinstance(revision, str) or not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("dpu_bmc.vmctl_library_revision must be a full 40-character lowercase commit SHA")
    return revision


def fru_checkout(runtime, revision=FRU_LIBRARY_REVISION):
    return runtime / "stock-dpu-bmc" / f"bluefield-fru-{revision}"


def fetch_fru_archive(archive, revision, prefix):
    if revision == FRU_LIBRARY_REVISION:
        url = f"https://codeload.github.com/dsx-ai-factory/vmctl-library/tar.gz/{revision}"
        with urlopen(url, timeout=60) as response, archive.open("wb") as output:
            shutil.copyfileobj(response, output)
        if hashlib.sha256(archive.read_bytes()).hexdigest() != FRU_LIBRARY_ARCHIVE_SHA256:
            raise ValueError(f"vmctl-library archive checksum does not match {revision}")
        return
    checkout = archive.parent / "library"
    subprocess.run(["git", "init", "--quiet", checkout], check=True)
    git = ["git", "-C", checkout]
    subprocess.run(git + ["fetch", "--quiet", "--depth=1", "--no-tags", FRU_LIBRARY_REPOSITORY, revision],
                   env=dict(os.environ, GIT_TERMINAL_PROMPT="0"), check=True, timeout=120)
    resolved = subprocess.check_output(git + ["rev-parse", "FETCH_HEAD^{commit}"], text=True).strip()
    if resolved != revision:
        raise ValueError(f"vmctl-library fetch did not resolve to {revision}")
    subprocess.run(git + ["archive", "--format=tar.gz", f"--prefix={prefix}", f"--output={archive}",
                          resolved, "devices/bluefield-fru"], check=True)


def prepare_fru(runtime, revision=FRU_LIBRARY_REVISION):
    destination = fru_checkout(runtime, revision)
    if destination.is_dir() and not destination.is_symlink():
        return destination
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=destination.parent) as staging:
        tmp = Path(staging)
        archive = tmp / "library.tar.gz"
        root = f"vmctl-library-{revision}/"
        fetch_fru_archive(archive, revision, root)
        prefix = root + "devices/bluefield-fru/"
        device = tmp / "bluefield-fru"
        device.mkdir()
        with tarfile.open(archive, "r:gz") as bundle:
            for member in bundle:
                if member.name.startswith(prefix) and not member.isdir():
                    relative = Path(member.name.removeprefix(prefix))
                    if not member.isfile() or relative.is_absolute() or ".." in relative.parts:
                        raise ValueError(f"invalid vmctl-library FRU archive entry: {member.name}")
                    target = device / relative
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with bundle.extractfile(member) as source, target.open("xb") as output:
                        shutil.copyfileobj(source, output)
        if not (device / "go.mod").is_file() or not (device / "LICENSE").is_file():
            raise ValueError(f"vmctl-library {revision} does not contain the BlueField FRU device")
        device.rename(destination)
    return destination


def attach(stack, runtime, config, number, network, versions):
    attach_unit(stack, runtime, config, f"nico-local-dpf-dpu-bmc-{number}", f"nico-local-dpf-dpu-{number}",
                f"mlx5nic-{number}", f"rshim-{number}", f"bluefield-fru-{number}", str(number), network,
                versions, fru_checkout(runtime, fru_revision(config)))
    # NICo learns the DPU's OOB interface from the BMC and accepts the DPU agent only from that interface.
    management = stack["vms"][f"nico-local-dpf-dpu-bmc-{number}"]["nics"][0]["network"]
    oob = [nic["mac"] for nic in stack["vms"][f"nico-local-dpf-dpu-{number}"]["nics"] if nic["network"] == management]
    if len(oob) != 1:
        raise ValueError(f"DPU {number} must have one NIC on the DPU BMC network")
    stack["devices"][f"bluefield-fru-{number}"]["parameters"]["oob_mac"] = oob[0]


def attach_unit(stack, runtime, config, key, dpu, nic, name, fru, unit, network, versions, fru_source=None):
    reference = config.get("rshim_image", "")
    if not re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", reference):
        raise ValueError("dpu_bmc.rshim_image must be a digest-pinned USB-capable RShim package")
    large = config.get("large_writes", False)
    if type(large) is not bool:
        raise ValueError("dpu_bmc.large_writes must be a boolean")
    old = stack["vms"][key]
    mac = old["nics"][0]["mac"]
    directory = runtime / "stock-dpu-bmc" / unit
    if not config.get("firmware"):
        raise ValueError("dpu_bmc.firmware must name the vendor firmware on the build host")
    if fru_source is None:
        fru_source = prepare_fru(runtime, fru_revision(config))
    params = {"usb_only": "true"}
    if large:
        params["usb_boot_fifo_kib"] = "128"
    stack["devices"][name] = {"image": reference, "parameters": params}
    stack["devices"][fru] = {"build": str(fru_source), "parameters": {"management_mac": mac, "pf0_mac": stack["devices"][nic]["parameters"]["mac"], "serial_number": stack["vms"][dpu]["smbios"]["serial"]}}
    inventory = stack["devices"][fru]["parameters"]
    # The mlx5 model reserves offsets 255 and 254 for dpu and dpu-b.
    base = int.from_bytes(bytes.fromhex(inventory["pf0_mac"].replace(":", "")), "big")
    for port, offset in enumerate((255, 254)):
        inventory[f"port{port}_mac"] = (base + offset).to_bytes(6, "big").hex(":")
    # NICo pairs the DPU with its host by the PF0 MAC, which it reads back from this GUID: a BlueField-3 puts 0300
    # after the first six hexadecimal digits of the MAC.
    digits = inventory["pf0_mac"].replace(":", "").lower()
    inventory["system_image_guid"] = f"{digits[:4]}:{digits[4:6]}03:00{digits[6:8]}:{digits[8:]}"
    inventory.update({key + "_version": versions[key] for key in ("uefi", "bsp")})
    for component in ("atf", "os", "ofed", "nic"):
        if component in versions:
            inventory[component + "_version"] = versions[component]
    mac_tag = mac.replace(":", "-")
    tag = f"nico-local/bf3-rw-flash:{mac_tag}-{128 if large else 8}"
    stack["vms"][key] = {
        "board": {"type": "bluefield3-bmc", "options": {"fmc-model": "mx66u51235f"}},
        "firmware": str(directory.parent / "firmware.mtd"),
        "image": {"tag": tag, "build": {"path": str(directory)}},
        "devices": {"rshim": {"source": name, "port": "host", "network": network},
                    "fru": {"source": fru, "port": "fru"},
                    "ipmb": {"source": fru, "port": "ipmb"}},
        "nics": old["nics"], "allow_egress": False,
    }


def build(runtime):
    config = json.loads((runtime / "config.json").read_text()).get("dpu_bmc")
    if config is None:
        return
    prepare_fru(runtime, fru_revision(config))
    stack = yaml.safe_load((runtime / "source/examples/nico-local-dpf/vm.yaml").read_text())
    directory = runtime / "stock-dpu-bmc"
    directory.mkdir(exist_ok=True)
    firmware = directory / "firmware.mtd"
    flash = payload(config["firmware"])
    with tempfile.TemporaryDirectory(dir=directory) as staging:
        staged = Path(staging) / firmware.name
        staged.write_bytes(flash)
        staged.replace(firmware)
    for vm in stack["vms"].values():
        if vm.get("board", {}).get("type") == "bluefield3-bmc":
            prepare(Path(vm["image"]["build"]["path"]), firmware,
                    config.get("large_writes", False), vm["nics"][0]["mac"])


if __name__ == "__main__":
    build(Path(sys.argv[1]))
