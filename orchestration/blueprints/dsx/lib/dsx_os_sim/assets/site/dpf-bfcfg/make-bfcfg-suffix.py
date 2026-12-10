#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Write the virtual-board suffix the DPU BMC proxy appends to DPF's bf.cfg before bfb-install, and uses alone as the
bf.cfg of NICo's native install. On a site with a stock DPU BMC the same text is part of DPF's bf.cfg instead, as
bfcfgParameters of NICo's flavor (site-config-bfcfg.py), where it precedes DPF's own lines: it is written to work in
either position. Its first line is the marker the proxy looks for (install.go, suffixMarker). It follows DANTE's
stock-rshim flavor (prepare-flavor.py, authorize-flavor.py):

- the install target is the virtio disk, and no firmware is updated;
- an install hook writes the platform files the prebuilt DPF DPU image used to carry (port names by MAC, the board
  UART, the DOCA OVS bounds, kernel modules, GRO, HBN AppArmor, kubelet's node IP) and DANTE's RShim pieces (the
  emulated PFs' switchdev and DMFS steering, bfrshlog over the UART, DPF's cloud-config normalized for the BFB's
  cloud-init);
- the vm account with the vmctl managed key and the vsock SSH bridge, so vm shell reaches the installed OS;
- a fresh SSH host key per install, printed on the DPU's console with the proxy's install nonce
  (DSX_SITE_INSTALL_NONCE), so the proxy can add it to vm's managed known_hosts and strict checking stays on;
- the HBN nl2doca heal timer (dsx-dpu-nl2doca-heal, as bring-up installs it on a DPU that already has an OS);
- DANTE's initramfs root-mount recovery unit (install-sysroot-requeue.sh, from NVIDIA/dante#159 until it merges):
  after NICo's hard restart, systemd can cancel the root mount after an fsck journal replay and leave the OS waiting
  in its initramfs. Installing it is best effort: a failure is logged (DANTE_SYSROOT_REQUEUE_INSTALL_FAILED) and the
  install continues with the original initramfs.

No password is set. The ports are named by the MACs of every blank DPF DPU in the stack, so one suffix serves all.

The suffix is valid without DPF's bf.cfg: it chains a prior bfb_custom_action1 only when one is defined. For a native
install the proxy sets DSX_SITE_NATIVE_INSTALL before the suffix, and the hook then skips its one step that needs DPF's
bf.cfg, the normalization of DPF's cloud-init seed. The other DPF pieces (kubelet's node IP, HBN AppArmor, the nl2doca
heal timer, the OVS bounds) are installed either way: they are inert until DPF provisions the DPU again.

usage: make-bfcfg-suffix.py STACK_YAML VM_PUBLIC_KEY OUTPUT
"""
import base64
import gzip
from pathlib import Path, PurePosixPath
import shlex
import sys

import yaml

HERE = Path(__file__).resolve().parent
DPU_IMAGE = "nico-local/blank-dpu"
# DPF's bf.cfg limit; the suffix stays well inside it next to DPF's own cloud-init.
MAX_SUFFIX_BYTES = 48 << 10


def asset(name):
    return (HERE / name).read_text()


def site_asset(name):
    """A dsx-site asset beside dpf-bfcfg/ in the bundle (assets/ in the source tree)."""
    for directory in (HERE.parent, HERE.parent.parent / "assets"):
        if (directory / name).is_file():
            return (directory / name).read_text()
    raise ValueError(f"missing dsx-site asset {name}")


SYSROOT_REQUEUE_FAILURE = ("DANTE_SYSROOT_REQUEUE_INSTALL_FAILED: continuing the BFB install "
                           "without the initramfs root-mount recovery unit")


def installed_os_command(script):
    """Run one script in the installed OS (as DANTE's stock_bfb.py does); log a failure and continue."""
    payload = base64.b64encode(gzip.compress(script.encode(), mtime=0)).decode()
    return ("  printf '%s' " + payload + " | base64 -d | "
            "chroot /mnt /bin/bash -o pipefail -c '/usr/bin/gzip -d | /bin/bash -e' || echo "
            + shlex.quote(SYSROOT_REQUEUE_FAILURE) + " >&2\n")


def netplan(stack):
    """oob_net0, the wires behind the emulated p0/p1 (p0virt, p1virt), host0 and tmfifo_net0, by MAC."""
    ethernets = {}
    dpus = sorted(name for name, vm in stack["vms"].items() if vm.get("image") == DPU_IMAGE)
    if not dpus:
        raise ValueError(f"the stack has no {DPU_IMAGE} DPUs")
    for name in dpus:
        nics = stack["vms"][name]["nics"]
        if len(nics) != 5 or not nics[4]["network"].endswith("-tmfifo"):
            raise ValueError(f"{name}: expected oob, two wires, the host link and tmfifo NICs")
        ident = name.replace("-", "_")
        ethernets[f"{ident}_oob"] = {
            "match": {"macaddress": nics[0]["mac"]}, "set-name": "oob_net0",
            "dhcp4": True, "dhcp6": False, "dhcp-identifier": "mac", "optional": True,
        }
        ethernets[f"{ident}_tmfifo"] = {
            "match": {"macaddress": nics[4]["mac"]}, "set-name": "tmfifo_net0",
            "dhcp4": False, "addresses": ["fe80::2/64"], "optional": True,
        }
        for nic, port, mtu in zip(nics[1:4], ("p0virt", "p1virt", "host0"), (9216, 9216, 9000)):
            ethernets[f"{ident}_{port}"] = {
                "match": {"macaddress": nic["mac"]}, "set-name": port, "mtu": mtu,
                "dhcp4": False, "dhcp6": False, "link-local": [], "accept-ra": False, "optional": True,
            }
    return yaml.safe_dump({"network": {"version": 2, "renderer": "networkd", "ethernets": ethernets}})


def authorized_keys(public_keys):
    """One line per vmctl stack key (vm stack identity --public of every stack with DPUs), type and key only."""
    lines = []
    for line in public_keys.splitlines():
        fields = line.split()
        if not fields:
            continue
        if len(fields) < 2 or fields[0] != "ssh-ed25519":
            raise ValueError("expected the vmctl managed Ed25519 public keys")
        base64.b64decode(fields[1], validate=True)
        if " ".join(fields[:2]) not in lines:
            lines.append(" ".join(fields[:2]))
    if not lines:
        raise ValueError("expected the vmctl managed Ed25519 public keys")
    return "\n".join(lines) + "\n"


def platform_files(stack, public_keys):
    keys = authorized_keys(public_keys)
    unit = "[Unit]\n"
    return [
        ("/etc/netplan/40-dsx-dpu-platform.yaml", netplan(stack), "0600"),
        ("/etc/default/grub.d/99-vm-dpu-uart.cfg", asset("99-vm-dpu-uart.cfg"), "0644"),
        ("/etc/systemd/system/ovs-vswitchd.service.d/20-nico-doca.conf", asset("20-nico-doca.conf"), "0644"),
        ("/etc/systemd/system/ovs-vswitchd.service.d/30-dsx-emulated-mlx5.conf",
         asset("30-dsx-emulated-mlx5.conf"), "0644"),
        ("/etc/modules-load.d/nico-local-dpf.conf", asset("nico-local-dpf.modules.conf"), "0644"),
        ("/etc/tmpfiles.d/nico-local-dpf.conf", asset("nico-local-dpf.tmpfiles.conf"), "0644"),
        ("/etc/systemd/network/00-vm-nico-pf.network", asset("00-vm-nico-pf.network"), "0644"),
        ("/etc/systemd/network/00-vm-nico-host.network", asset("00-vm-nico-host.network"), "0644"),
        ("/etc/cni/net.d/99-loopback.conf", asset("99-loopback.conf"), "0644"),
        ("/usr/local/libexec/nico-local-disable-gro", asset("disable-gro.py"), "0755"),
        ("/etc/systemd/system/nico-local-disable-gro.service", asset("nico-local-disable-gro.service"), "0644"),
        ("/etc/systemd/system/nico-local-disable-gro.timer", asset("nico-local-disable-gro.timer"), "0644"),
        ("/usr/local/libexec/nico-local-configure-kubelet-node-ip", asset("configure-kubelet-node-ip.sh"), "0755"),
        ("/etc/systemd/system/kubelet.service.d/20-dsx-site.conf", """[Service]
ExecStartPre=/usr/bin/rdma system set netns exclusive
ExecStartPre=/usr/local/libexec/nico-local-configure-kubelet-node-ip
EnvironmentFile=-/etc/default/kubelet
""", "0644"),
        ("/usr/local/libexec/nico-local-configure-hbn-apparmor", asset("configure-hbn-apparmor.sh"), "0755"),
        ("/usr/local/libexec/rshim-platform-network", asset("rshim-platform-network.sh"), "0755"),
        ("/etc/systemd/system/rshim-platform-network.service", unit + """Description=Configure virtual DPU uplinks before DPF and NICo
DefaultDependencies=no
Wants=systemd-udev-settle.service
After=local-fs.target systemd-modules-load.service systemd-udev-settle.service openibd.service
Before=cloud-init-local.service network-pre.target dpu-agent.service
[Service]
Type=oneshot
ExecStart=/usr/local/libexec/rshim-platform-network
RemainAfterExit=yes
[Install]
WantedBy=sysinit.target
""", "0644"),
        ("/etc/systemd/system/dpu-agent.service.d/10-rshim-network.conf", unit + """Requires=rshim-platform-network.service
After=rshim-platform-network.service
""", "0644"),
        ("/usr/local/libexec/rshim-bfrshlog", asset("rshim-bfrshlog.py"), "0755"),
        ("/etc/systemd/system/bfup.service.d/10-rshim-log.conf", """[Service]
BindReadOnlyPaths=/usr/local/libexec/rshim-bfrshlog:/usr/bin/bfrshlog
StandardOutput=tty
TTYPath=/dev/ttyAMA0
""", "0644"),
        ("/usr/local/libexec/rshim-cloud-config", asset("rshim-cloud-config.py"), "0644"),
        ("/etc/modprobe.d/mlnx-bf.conf", "install ib_umad /sbin/modprobe --ignore-install ib_umad $CMDLINE_OPTS\n",
         "0644"),
        ("/home/vm/.ssh/authorized_keys", keys, "0600"),
        ("/etc/sudoers.d/vm", "vm ALL=(ALL) NOPASSWD: ALL\n", "0440"),
        ("/usr/local/libexec/vm-vsock-ssh", asset("vm-vsock-ssh.py"), "0755"),
        ("/usr/local/sbin/dsx-dpu-nl2doca-heal", site_asset("dsx-dpu-nl2doca-heal.sh"), "0755"),
        ("/etc/systemd/system/dsx-dpu-nl2doca-heal.service", site_asset("dsx-dpu-nl2doca-heal.service"), "0644"),
        ("/etc/systemd/system/dsx-dpu-nl2doca-heal.timer", site_asset("dsx-dpu-nl2doca-heal.timer"), "0644"),
        ("/etc/systemd/system/vm-vsock-ssh.service", unit + """Description=VM management SSH over virtio-vsock
After=ssh.service
Wants=ssh.service
[Service]
ExecStartPre=/sbin/modprobe vmw_vsock_virtio_transport
ExecStart=/usr/bin/python3 /usr/local/libexec/vm-vsock-ssh
Restart=on-failure
[Install]
WantedBy=multi-user.target
""", "0644"),
    ]


def install_script(files):
    lines = ["set -eu", 'root=$1']
    for path, content, mode in files:
        target = PurePosixPath(path)
        if not target.is_absolute() or ".." in target.parts or len(mode) != 4:
            raise ValueError(f"invalid platform file {path} {mode}")
        encoded = base64.b64encode(content.encode()).decode()
        lines += [
            f'mkdir -p "$root"{shlex.quote(str(target.parent))}',
            f'printf %s {shlex.quote(encoded)} | base64 -d >"$root"{shlex.quote(path)}',
            f'chmod {mode} "$root"{shlex.quote(path)}',
        ]
    return "\n".join(lines) + "\n"


def suffix(stack, public_keys):
    requeue = installed_os_command(asset("install-sysroot-requeue.sh"))
    payload = base64.b64encode(gzip.compress(install_script(platform_files(stack, public_keys)).encode(),
                                             mtime=0)).decode()
    text = f"""
# dsx-site: the virtual board (appended by the DPU BMC proxy, or part of DPF's bf.cfg through NICo's flavor).
device=/dev/vda
FSTAB_USE_DEV_NAME=no
ADDON_KERNEL_MODULES="virtio_pci virtio_blk virtio_net"
ubuntu_PASSWORD='!'
UPDATE_ATF_UEFI=no
WITH_NIC_FW_UPDATE=no
UPGRADE_EMMC_FIRMWARE=no
UPDATE_BMC_FW=no
UPDATE_CEC_FW=no
UPDATE_DPU_GOLDEN_IMAGE=no
UPDATE_NIC_FW_GOLDEN_IMAGE=no
UPDATE_CERTIFICATES=no
for partition in 1 2 3 4 5; do
  ln -sfn "vda${{partition}}" "/dev/vdap${{partition}}"
done
# The installer initramfs has no gzip: decompress with the extracted OS's, writing under the target root.
dsx_site_platform() (
  set -o pipefail
  printf '%s' '{payload}' | base64 -d | chroot "${{1:-/mnt}}" /usr/bin/gzip -d | bash -s -- "${{1:-/mnt}}"
)
if declare -F bfb_custom_action1 >/dev/null; then
  eval "$(declare -f bfb_custom_action1 | sed '1s/bfb_custom_action1/dsx_site_prior_action1/')"
fi
# Runs after DPF's bfb_modify_os, which wrote its cloud-init seed; a native install (DSX_SITE_NATIVE_INSTALL) has none.
bfb_custom_action1() {{
  if declare -F dsx_site_prior_action1 >/dev/null; then dsx_site_prior_action1 || return; fi
  chroot /mnt id vm >/dev/null 2>&1 || chroot /mnt useradd -m -s /bin/bash vm || return
  dsx_site_platform /mnt || return
  chroot /mnt chown -R vm:vm /home/vm/.ssh || return
  if [ -z "${{DSX_SITE_NATIVE_INSTALL:-}}" ]; then
    chroot /mnt python3 /usr/local/libexec/rshim-cloud-config || return
  fi
  chroot /mnt /usr/local/libexec/nico-local-configure-hbn-apparmor || return
  # A fresh host key per install: the BFB's image keys are shared by every DPU. Its public half goes to the DPU's
  # console, which belongs to this machine alone, with a nonce: the DPU BMC proxy's install nonce, which the proxy
  # then looks for, or, for an install the proxy does not front (a stock DPU BMC), one made here, for the site's
  # host-key follower, which takes the last key on the console. Either reads it into vm's managed known_hosts.
  rm -f /mnt/etc/ssh/ssh_host_* || return
  chroot /mnt ssh-keygen -A || return
  # cloud-init replaces the host keys on an instance's first boot unless it is told to keep them (as the site's own
  # images are, build-vmctl-images.sh): the key printed
  # below must be the one the DPU runs with.
  mkdir -p /mnt/etc/cloud/cloud.cfg.d || return
  printf 'ssh_deletekeys: false\\n' >/mnt/etc/cloud/cloud.cfg.d/99-preserve-ssh-host-keys.cfg || return
  dsx_site_nonce=${{DSX_SITE_INSTALL_NONCE:-$(od -An -N16 -tx1 /dev/urandom 2>/dev/null | tr -d ' \\n')}}
  if [ "${{#dsx_site_nonce}}" -eq 32 ]; then
    read -r dsx_site_key_type dsx_site_key_data _ </mnt/etc/ssh/ssh_host_ed25519_key.pub || return
    for dsx_site_console in /dev/ttyAMA0 /dev/console; do
      printf 'DSX-HOSTKEY %s %s %s\\n' "$dsx_site_nonce" "$dsx_site_key_type" "$dsx_site_key_data" \\
        >"$dsx_site_console" 2>/dev/null || true
    done
  fi
  chroot /mnt systemctl enable rshim-platform-network.service nico-local-disable-gro.timer ssh.service \\
    vm-vsock-ssh.service dsx-dpu-nl2doca-heal.timer || return
  sed -i 's/earlycon=pl011,0x01000000/earlycon=pl011,0x9000000/g; s/earlycon=pl011,0x13010000/earlycon=pl011,0x9000000/g' \\
    /mnt/etc/default/grub || return
  # The initramfs root-mount recovery unit (DANTE install-sysroot-requeue.sh); best effort.
{requeue}  chroot /mnt update-grub
}}
"""
    if len(text.encode()) > MAX_SUFFIX_BYTES:
        raise ValueError(f"the bf.cfg suffix is {len(text.encode())} bytes, over {MAX_SUFFIX_BYTES}")
    return text


def main():
    if len(sys.argv) != 4:
        sys.exit(__doc__.strip().splitlines()[-1])
    stack_path, key_path, output = map(Path, sys.argv[1:])
    try:
        text = suffix(yaml.safe_load(stack_path.read_text()), key_path.read_text())
    except (OSError, ValueError, KeyError, yaml.YAMLError) as error:
        sys.exit(f"make-bfcfg-suffix: {error}")
    pending = output.with_name(output.name + ".pending")
    pending.write_text(text)
    pending.chmod(0o644)
    pending.replace(output)


if __name__ == "__main__":
    main()
