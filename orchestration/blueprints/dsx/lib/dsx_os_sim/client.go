// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package dsx_os_sim stages the embedded dsx-site assets on a host over SSH and runs their stages as root.
package dsx_os_sim

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/nvidia/dante/src/dante/pkg/dsx/dsx_os_sim/types"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	dante_exec "github.com/nvidia/dante/src/dante/pkg/exec"
	"github.com/nvidia/dante/src/dante/pkg/log"
	dante_ssh "github.com/nvidia/dante/src/dante/pkg/ssh"
)

//go:embed all:assets
var assets embed.FS

// archiveEntry is one regular file of the staged assets archive.
type archiveEntry struct {
	name    string
	content []byte
}

// Archive returns the staged assets as a deterministic tar.gz and its SHA-256: the embedded dsx-site assets and
// DANTE's in-tree nico-local tree (dante/nico-local: the BMC runtime and the vm-bmc-mock adapter).
func Archive() ([]byte, string, error) {
	entries, err := archiveEntries()
	if err != nil {
		return nil, "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	for index, entry := range entries {
		if index > 0 && entries[index-1].name == entry.name {
			return nil, "", fmt.Errorf("duplicate dsx-site asset %s", entry.name)
		}
		mode := int64(0o644)
		if executable(entry.name, entry.content) {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: entry.name, Mode: mode, Size: int64(len(entry.content)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return nil, "", err
		}
		if _, err := tw.Write(entry.content); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gz.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buffer.Bytes())
	return buffer.Bytes(), hex.EncodeToString(sum[:]), nil
}

func archiveEntries() ([]archiveEntry, error) {
	var entries []archiveEntry
	own, err := fs.Sub(assets, "assets")
	if err != nil {
		return nil, fmt.Errorf("open the embedded dsx-site assets: %w", err)
	}
	if entries, err = appendTree(entries, own, ".", ""); err != nil {
		return nil, fmt.Errorf("add the dsx-site assets: %w", err)
	}
	// Go sources in the dsx-site assets are stored as *.go.txt and go.mod.txt, so the DANTE module does not build
	// them; they regain their names on the host.
	for index := range entries {
		entries[index].name = goSourceName(entries[index].name)
	}
	nicoLocal, err := nico_vm.NICoLocalAssets()
	if err != nil {
		return nil, fmt.Errorf("open DANTE's nico-local assets: %w", err)
	}
	if entries, err = appendTree(entries, nicoLocal, ".", "dante/nico-local"); err != nil {
		return nil, fmt.Errorf("add DANTE's nico-local assets: %w", err)
	}
	// The stock DPU BMC adapter of DANTE's nico-local-dpf stack; build-stock-dpu-bmc-flash.py and
	// stock-dpu-bmc-roles.py run it for the units stock_dpu_bmc.units names. The FRU device is vmctl-library's.
	stockBMC, err := nico_vm.StockDPUBMCAssets()
	if err != nil {
		return nil, fmt.Errorf("open DANTE's stock DPU BMC assets: %w", err)
	}
	for name, content := range stockBMC {
		entries = append(entries, archiveEntry{name: path.Join("dante/stock-dpu-bmc", name), content: content})
	}
	return entries, nil
}

// executable reports whether a staged file gets mode 0755: shell and Python scripts, and extension-less files that
// start with a shebang or are ELF executables. Git's modes for the dsx-site assets follow the same rule.
func executable(name string, content []byte) bool {
	base := path.Base(name)
	if strings.HasSuffix(base, ".sh") || strings.HasSuffix(base, ".py") {
		return true
	}
	return !strings.Contains(base, ".") && (bytes.HasPrefix(content, []byte("#!")) || bytes.HasPrefix(content, []byte("\x7fELF")))
}

func goSourceName(name string) string {
	base := path.Base(name)
	if strings.HasSuffix(base, ".go.txt") || base == "go.mod.txt" || base == "go.sum.txt" {
		return strings.TrimSuffix(name, ".txt")
	}
	return name
}

// appendTree adds every regular file under dir of tree, renamed from dir to prefix, keeping file names as on disk.
func appendTree(entries []archiveEntry, tree fs.FS, dir, prefix string) ([]archiveEntry, error) {
	err := fs.WalkDir(tree, dir, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("dsx-site asset is not a regular file: %s", name)
		}
		content, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		rel := name
		if dir != "." {
			rel = strings.TrimPrefix(name, dir+"/")
		}
		entries = append(entries, archiveEntry{name: path.Join(prefix, rel), content: content})
		return nil
	})
	return entries, err
}

// Client runs dsx-site work on one host. In dry-run mode every host action records a named action event and returns
// without SSH; the events name the asset digest, scripts, stages and flags, never secrets or input contents.
type Client struct {
	DryRun bool
	ssh    dante_ssh.Client
	site   types.Site
}

// NewClient returns a client for the SSH target host. DryRun follows the global exec mode.
func NewClient(client dante_ssh.Client, site types.Site) Client {
	return Client{DryRun: dante_exec.DefaultExecMode == "dry-run", ssh: client, site: site}
}

func (c Client) dryRun() bool {
	return c.DryRun || dante_exec.DefaultExecMode == "dry-run"
}

// inputNames lists the inputs that Stage writes, from the configuration only: it reads no files.
func (c Client) inputNames() []string {
	var names []string
	if strings.TrimSpace(c.site.RedfishPassword) != "" {
		names = append(names, "redfish-password")
	}
	if c.site.TPMCAKeyFile != "" {
		names = append(names, "tpm-ca-key")
	}
	if c.site.TPMCACertFile != "" {
		names = append(names, "tpm-ca-cert")
	}
	if bmc := c.site.StockDPUBMC; bmc.Enabled() && bmc.FirmwareFile != "" {
		names = append(names, stockDPUBMCFirmwareInput)
	}
	if strings.TrimSpace(c.site.GitToken) != "" {
		names = append(names, "git-token")
	}
	if strings.TrimSpace(c.site.StratumGitToken) != "" {
		names = append(names, "stratum-git-token")
	}
	if c.site.Registry != "" && c.site.RegistryUser != "" && c.site.RegistryToken != "" {
		names = append(names, "registry-auth.json")
	}
	sort.Strings(names)
	return names
}

func (c Client) assetsDir(digest string) string {
	return path.Join(c.site.WorkDir, "assets", digest)
}

func (c Client) inputsDir() string { return path.Join(c.site.WorkDir, "inputs") }

// stockDPUBMCFirmwareInput is the staged name of stock_dpu_bmc.firmware_file in the inputs directory.
const stockDPUBMCFirmwareInput = "stock-dpu-bmc-firmware.fwpkg"

// Stage copies the embedded assets and the inputs to the host. It returns the asset digest.
func (c Client) Stage() (string, error) {
	if err := c.site.Validate(); err != nil {
		return "", fmt.Errorf("dsx-site settings: %w", err)
	}
	archive, digest, err := Archive()
	if err != nil {
		return "", fmt.Errorf("archive dsx-site assets: %w", err)
	}
	target := c.assetsDir(digest)
	log.Info("staging dsx-site assets", "assets_sha256", digest, "bytes", len(archive), "assets_dir", target)
	if c.dryRun() {
		return digest, dante_exec.RecordActionEvent("stage dsx-site assets", map[string]any{
			"assets_sha256": digest, "assets_bytes": len(archive), "assets_dir": target, "inputs_dir": c.inputsDir(),
			"inputs": c.inputNames(),
		})
	}
	script := fmt.Sprintf(`set -euo pipefail
target=%s
if [ -f "$target/.complete" ]; then cat >/dev/null; exit 0; fi
tmp="$target.tmp.$$"
trap 'rm -rf -- "$tmp"' EXIT
install -d -m 0755 "$(dirname "$target")"
rm -rf -- "$tmp"; install -d -m 0755 "$tmp"
tar -xzf - -C "$tmp" --no-same-owner
touch "$tmp/.complete"
rm -rf -- "$target"; mv "$tmp" "$target"
`, quote(target))
	if _, err := dante_ssh.RunCommandStreamingInput(c.ssh, "sudo -n bash -c "+quote(script), archive); err != nil {
		return "", fmt.Errorf("stage dsx-site assets on the host: %w", err)
	}
	inputs, err := c.inputFiles()
	if err != nil {
		return "", fmt.Errorf("collect dsx-site inputs: %w", err)
	}
	// Recreate the inputs directory every run, so a removed input does not linger.
	reset := fmt.Sprintf("set -euo pipefail\numask 077\nrm -rf -- %[1]s\ninstall -d -m 0700 %[1]s\n", quote(c.inputsDir()))
	if _, err := dante_ssh.RunCommandStreamingInput(c.ssh, "sudo -n bash -c "+quote(reset), nil); err != nil {
		return "", fmt.Errorf("prepare the dsx-site inputs directory: %w", err)
	}
	names := make([]string, 0, len(inputs))
	for name := range inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		write := fmt.Sprintf("set -euo pipefail\numask 077\ncat >%s\nchmod 0400 %s\n",
			quote(path.Join(c.inputsDir(), name)), quote(path.Join(c.inputsDir(), name)))
		if _, err := dante_ssh.RunCommandStreamingInput(c.ssh, "sudo -n bash -c "+quote(write), inputs[name]); err != nil {
			return "", fmt.Errorf("stage dsx-site input %s: %w", name, err)
		}
	}
	log.Info("staged dsx-site assets", "assets_sha256", digest, "inputs", names)
	return digest, nil
}

func (c Client) inputFiles() (map[string][]byte, error) {
	files := map[string][]byte{}
	if p := strings.TrimSpace(c.site.RedfishPassword); p != "" {
		files["redfish-password"] = []byte(p + "\n")
	}
	for name, file := range map[string]string{"tpm-ca-key": c.site.TPMCAKeyFile, "tpm-ca-cert": c.site.TPMCACertFile} {
		if file == "" {
			continue
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read the TPM CA input %s: %w", name, err)
		}
		files[name] = content
	}
	if bmc := c.site.StockDPUBMC; bmc.Enabled() && bmc.FirmwareFile != "" {
		content, err := os.ReadFile(bmc.FirmwareFile)
		if err != nil {
			return nil, fmt.Errorf("read the stock DPU BMC firmware: %w", err)
		}
		files[stockDPUBMCFirmwareInput] = content
	}
	if t := strings.TrimSpace(c.site.GitToken); t != "" {
		files["git-token"] = []byte(t)
	}
	if t := strings.TrimSpace(c.site.StratumGitToken); t != "" {
		files["stratum-git-token"] = []byte(t)
	}
	if c.site.Registry != "" && c.site.RegistryUser != "" && c.site.RegistryToken != "" {
		host := strings.SplitN(c.site.Registry, "/", 2)[0]
		auth := base64.StdEncoding.EncodeToString([]byte(c.site.RegistryUser + ":" + c.site.RegistryToken))
		doc, err := json.Marshal(map[string]any{"auths": map[string]any{host: map[string]string{"auth": auth}}})
		if err != nil {
			return nil, fmt.Errorf("encode the registry auth file: %w", err)
		}
		files["registry-auth.json"] = doc
	}
	return files, nil
}

func (c Client) env(digest string) map[string]string {
	publish := "false"
	if c.site.ArtifactPublish != nil && *c.site.ArtifactPublish {
		publish = "true"
	}
	tlsVerify := "true"
	if c.site.RegistryTLSVerify != nil && !*c.site.RegistryTLSVerify {
		tlsVerify = "false"
	}
	hostKind := c.site.HostKind
	if c.site.ContainerEnabled() {
		hostKind = "container"
	}
	env := map[string]string{
		"DSX_SITE_REGISTRY_TLS_VERIFY":          tlsVerify,
		"DSX_SITE_ASSETS_DIR":                   c.assetsDir(digest),
		"DSX_SITE_ASSETS_SHA256":                digest,
		"DSX_SITE_INPUTS_DIR":                   c.inputsDir(),
		"DSX_SITE_WORK_DIR":                     c.site.WorkDir,
		"DSX_SITE_OPERATOR":                     c.site.Operator,
		"DSX_SITE_HOST_KIND":                    hostKind,
		"DSX_SITE_REGISTRY":                     strings.TrimSuffix(c.site.Registry, "/"),
		"DSX_SITE_ARTIFACT_PUBLISH":             publish,
		"DSX_SITE_UBUNTU_SNAPSHOT_URL":          strings.TrimSuffix(c.site.UbuntuSnapshotURL, "/"),
		"DSX_SITE_UBUNTU_ARCHIVE_URL":           strings.TrimSuffix(c.site.UbuntuArchiveURL, "/"),
		"DSX_SITE_UBUNTU_PORTS_URL":             strings.TrimSuffix(c.site.UbuntuPortsURL, "/"),
		"DSX_SITE_DEBIAN_URL":                   strings.TrimSuffix(c.site.DebianURL, "/"),
		"DSX_SITE_DEBIAN_SNAPSHOT_URL":          strings.TrimSuffix(c.site.DebianSnapshotURL, "/"),
		"DSX_SITE_INFRA_CONTROLLER_ARCHIVE_URL": strings.TrimSuffix(c.site.InfraControllerArchiveURL, "/"),
		"DSX_SITE_GOPROXY":                      strings.TrimSuffix(c.site.GoProxy, "/"),
		"DSX_SITE_CLOUD_IMAGE_URL":              c.site.CloudImageURL,
		"DSX_SITE_CLOUD_IMAGE_SHA256":           c.site.CloudImageSHA256,
		"DSX_SITE_VMCTL_REPOSITORY":             c.site.VmctlRepository,
		"DSX_SITE_VMCTL_LIBRARY_REPOSITORY":     c.site.LibraryRepository,
		"DSX_SITE_REGISTRY_AUTH":                path.Join(c.inputsDir(), "registry-auth.json"),
		"DSX_SITE_GIT_TOKEN_FILE":               path.Join(c.inputsDir(), "git-token"),
		"DSX_SITE_STRATUM_REPOSITORY":           c.site.StratumRepository,
		"DSX_SITE_STRATUM_GIT_TOKEN_FILE":       path.Join(c.inputsDir(), "stratum-git-token"),
	}
	bmc := c.site.StockDPUBMC
	// csc_host_os reaches the scripts only when it is nvke; without the variable, the scripts boot csc-host on the
	// site's node image (csc_host_os: ubuntu, the default).
	if c.site.CSCHostOSOrDefault() == types.CSCHostOSNVKE {
		env["DSX_SITE_CSC_HOST_OS"] = types.CSCHostOSNVKE
		if c.site.NVKERepository != "" {
			env["DSX_SITE_NVKE_REPOSITORY"] = c.site.NVKERepository
		}
	}
	// The source revisions reach the scripts only when set; without them, dsx-site.sh uses its pins.
	for name, value := range map[string]string{
		"DSX_SITE_VMCTL_REVISION":         c.site.VmctlRevision,
		"DSX_SITE_VMCTL_LIBRARY_REVISION": c.site.VmctlLibraryRevision,
		"DSX_SITE_INFRASIM_COMMIT":        c.site.InfraSimCommit,
	} {
		if value != "" {
			env[name] = value
		}
	}
	// host_ksm reaches the scripts only when it is on; without it, dsx-site.sh leaves the host's KSM and the stack alone.
	if c.site.KSMEnabled() {
		env["DSX_SITE_HOST_KSM"] = "true"
	}
	// The stock DPU BMC settings reach the scripts only with a unit named; without one the environment is the same
	// as before the setting existed.
	if bmc.Enabled() {
		env["DSX_SITE_STOCK_DPU_BMC_UNITS"] = strings.Join(bmc.Units, " ")
		env["DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES"] = strconv.FormatBool(bmc.LargeWritesEnabled())
		sha256 := bmc.FirmwareSHA256
		if sha256 == "" {
			sha256 = types.StockDPUBMCFirmwareSHA256
		}
		env["DSX_SITE_STOCK_DPU_BMC_FIRMWARE_SHA256"] = sha256
		switch {
		case bmc.FirmwareFile != "":
			env["DSX_SITE_STOCK_DPU_BMC_FIRMWARE_FILE"] = path.Join(c.inputsDir(), stockDPUBMCFirmwareInput)
		case bmc.FirmwareHostFile != "":
			env["DSX_SITE_STOCK_DPU_BMC_FIRMWARE_FILE"] = bmc.FirmwareHostFile
		default:
			env["DSX_SITE_STOCK_DPU_BMC_FIRMWARE_URL"] = bmc.FirmwareURL
		}
		for name, value := range map[string]string{
			"DSX_SITE_STOCK_DPU_BMC_RSHIM_IMAGE":  bmc.RShimImage,
			"DSX_SITE_STOCK_DPU_BMC_UEFI_VERSION": bmc.UEFIVersion,
			"DSX_SITE_STOCK_DPU_BMC_BSP_VERSION":  bmc.BSPVersion,
		} {
			if value != "" {
				env[name] = value
			}
		}
	}
	// site_ntp_server reaches the scripts only when it is on; without it, dsx-site.sh starts no NTP server. A site with
	// stock DPU BMC firmware turns it on by itself: that firmware has no clock of its own.
	if c.site.NTPServerEnabled() || bmc.Enabled() {
		env["DSX_SITE_NTP_SERVER"] = "true"
	}
	// site_teleport reaches the scripts only when it is on; without it, dsx-site.sh starts no Teleport.
	if c.site.TeleportEnabled() {
		env["DSX_SITE_TELEPORT"] = "true"
	}
	return env
}

// Run executes an asset script as root with the dsx-site environment, streaming its output. With the host
// container enabled, the script runs inside that container; work_dir is the same path on both sides.
func (c Client) Run(digest, script string, extra map[string]string, args ...string) (string, error) {
	prefix := "sudo -n env"
	if c.site.ContainerEnabled() {
		prefix = "sudo -n docker exec " + quote(c.site.HostContainer.Name) + " env"
	}
	return c.run(prefix, digest, script, extra, args...)
}

// RunOnHost executes an asset script as root on the host itself, never in the host container.
func (c Client) RunOnHost(digest, script string, extra map[string]string, args ...string) (string, error) {
	return c.run("sudo -n env", digest, script, extra, args...)
}

func (c Client) run(prefix, digest, script string, extra map[string]string, args ...string) (string, error) {
	inContainer := strings.HasPrefix(prefix, "sudo -n docker exec")
	log.Info("running dsx-site script", "script", script, "args", args, "assets_sha256", digest, "host_container", inContainer)
	if c.dryRun() {
		payload := map[string]any{
			"assets_sha256": digest, "script": script, "args": args, "extra_env": extra,
			"host_container": inContainer,
		}
		// Recorded only when on, as the scripts' environment has it only then.
		if c.site.KSMEnabled() {
			payload["host_ksm"] = true
		}
		return "", dante_exec.RecordActionEvent("run dsx-site script", payload)
	}
	env := c.env(digest)
	for k, v := range extra {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("set -euo pipefail\n" + prefix)
	for _, k := range keys {
		b.WriteString(" " + k + "=" + quote(env[k]))
	}
	b.WriteString(" bash " + quote(path.Join(c.assetsDir(digest), script)))
	for _, a := range args {
		b.WriteString(" " + quote(a))
	}
	b.WriteString("\n")
	out, err := dante_ssh.RunScriptStreaming(c.ssh, b.String())
	if err != nil {
		return string(out), fmt.Errorf("dsx-site script %s %s: %w", script, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// EnsureHostContainer builds the host container image when it is missing and starts the container when it is not
// running. It is a no-op when the host container is disabled.
func (c Client) EnsureHostContainer(digest string) error {
	if !c.site.ContainerEnabled() {
		return nil
	}
	hc := c.site.HostContainer
	log.Info("starting the dsx-site host container", "name", hc.Name, "image", hc.Image, "base_image", hc.BaseImage)
	if c.dryRun() {
		return dante_exec.RecordActionEvent("start dsx-site host container", map[string]any{
			"assets_sha256": digest, "name": hc.Name, "image": hc.Image, "base_image": hc.BaseImage,
		})
	}
	_, err := c.RunOnHost(digest, "host-container/host-container.sh", map[string]string{
		"DSX_SITE_HOST_CONTAINER_NAME":       hc.Name,
		"DSX_SITE_HOST_CONTAINER_IMAGE":      hc.Image,
		"DSX_SITE_HOST_CONTAINER_BASE_IMAGE": hc.BaseImage,
	}, "start")
	if err != nil {
		return fmt.Errorf("start the dsx-site host container: %w", err)
	}
	return nil
}

// RemoveHostContainer stops and removes the host container. It is a no-op when the host container is disabled.
func (c Client) RemoveHostContainer(digest string) error {
	if !c.site.ContainerEnabled() {
		return nil
	}
	log.Info("removing the dsx-site host container", "name", c.site.HostContainer.Name)
	if c.dryRun() {
		return dante_exec.RecordActionEvent("remove dsx-site host container", map[string]any{
			"assets_sha256": digest, "name": c.site.HostContainer.Name,
		})
	}
	_, err := c.RunOnHost(digest, "host-container/host-container.sh", map[string]string{
		"DSX_SITE_HOST_CONTAINER_NAME": c.site.HostContainer.Name,
	}, "remove")
	if err != nil {
		return fmt.Errorf("remove the dsx-site host container %s: %w", c.site.HostContainer.Name, err)
	}
	return nil
}

func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
