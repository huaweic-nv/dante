// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package imagecatalog publishes the source-built containers used by DSX tasks.
package imagecatalog

import (
	"context"
	"errors"
	"fmt"
	"github.com/nvidia/dante/src/dante/pkg/dsx/imagebuild"
	buildtypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagebuild/types"
	"github.com/nvidia/dante/src/dante/pkg/dsx/imagecache"
	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
	"github.com/nvidia/dante/src/dante/pkg/dsx/imagecatalog/types"

	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_lab"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	"github.com/nvidia/dante/src/dante/pkg/dsx/rms_test"
	danteexec "github.com/nvidia/dante/src/dante/pkg/exec"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var groups = []string{"launch-layer", "exchange", "nico", "simulators", "rms-tests", "vm-support"}

func DefaultSources() map[string]types.Source {
	return map[string]types.Source{
		"launch-layer":  {Repository: "https://github.com/dsx-ai-factory/nvicp.git", Revision: "v1.1.0-rc.11"},
		"exchange":      {Repository: "https://github.com/NVIDIA/dsx-exchange.git", Revision: "v2.9.0"},
		"nico":          {Repository: "https://github.com/NVIDIA/infra-controller.git", Revision: "b2a72e643609a8c188d06fb31ee2781c638d6bf8"},
		"nico-vm-bmc":   {Repository: "https://github.com/dsx-ai-factory/infra-controller.git", Revision: "018bb3322d3c9cb58622e1cf01f0515e149f506e"},
		"stratum":       {Repository: "https://github.com/NVIDIA/infrasim.git", Revision: "7e3296a19ec584055b52c52e4f5ea60454ee4361"},
		"rms":           {Repository: "https://github.com/dsx-ai-factory/nv-rms.git", Revision: "5db9c6b3c3805a8549920111c097358d67b4c2c4"},
		"rms-tests":     {Repository: "https://github.com/dsx-ai-factory/nv-rms.git", Revision: "9a8549cfb32297bbcfe2ade7a5bed5d9396acbdb"},
		"stratum-tests": {Repository: "https://github.com/NVIDIA/infrasim.git", Revision: "e3828b16616eb15270125352fe16756a0d1f0ee9"},
	}
}

func enabled(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}
func short(revision string) string {
	if regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(revision) {
		return revision[:12]
	}
	return ""
}

func normalize(c types.Config) (types.Config, error) {
	if !c.ImageRegistry.Enabled() {
		return c, fmt.Errorf("image_registry.repository is required")
	}
	if c.Platform == "" {
		c.Platform = "linux/arm64"
	}
	if c.Platform != "linux/arm64" && c.Platform != "linux/amd64" {
		return c, fmt.Errorf("platform must be linux/arm64 or linux/amd64")
	}
	if c.WorkDir == "" {
		c.WorkDir = "/var/tmp/dante-dsx-images"
	}
	if !filepath.IsAbs(c.WorkDir) || filepath.Clean(c.WorkDir) == "/" {
		return c, fmt.Errorf("work_dir must be a dedicated absolute directory")
	}
	if len(c.Groups) == 0 {
		c.Groups = append([]string{}, groups...)
	}
	seen := map[string]bool{}
	for _, g := range c.Groups {
		known := false
		for _, valid := range groups {
			known = known || g == valid
		}
		if !known || seen[g] {
			return c, fmt.Errorf("unknown or duplicate image group %q", g)
		}
		seen[g] = true
	}
	sources := DefaultSources()
	for key, source := range c.Sources {
		old, ok := sources[key]
		if !ok {
			return c, fmt.Errorf("unknown source %q", key)
		}
		if source.Repository == "" {
			source.Repository = old.Repository
		}
		if source.Revision == "" {
			source.Revision = old.Revision
		}
		sources[key] = source
	}
	for key, source := range sources {
		if err := validateSource(source); err != nil {
			return c, fmt.Errorf("source %s: %w", key, err)
		}
	}
	c.Sources = sources
	if c.StagingRegistry == "" {
		c.StagingRegistry = "127.0.0.1:5000/dsx-build"
	}
	if c.NicoTarget == "" {
		c.NicoTarget = "images-all"
	}
	if c.NicoTarget != "images" && c.NicoTarget != "images-all" && c.NicoTarget != "images-arm64" {
		return c, fmt.Errorf("nico_target must be images, images-all, or images-arm64")
	}
	if c.NicoTag == "" {
		c.NicoTag = c.Sources["nico"].Revision
	}
	if c.BuilderName == "" {
		c.BuilderName = "dante-dsx-images"
	}
	if c.BazelPath == "" {
		c.BazelPath = "bazel"
	}
	if c.Jobs == 0 {
		c.Jobs = 16
	}
	if c.Jobs < 1 || c.Jobs > 64 {
		return c, fmt.Errorf("jobs must be between 1 and 64")
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 28800
	}
	if c.TimeoutSeconds < 1 {
		return c, fmt.Errorf("timeout_seconds must be positive")
	}
	if enabled(c.IncludeDPFPXE, false) && !enabled(c.IncludeDPF, true) {
		return c, fmt.Errorf("include_dpf_pxe requires include_dpf")
	}
	return c, nil
}

func nicoRequest(c types.Config) nico_lab.BuildImagesRequest {
	return nico_lab.BuildImagesRequest{SourceRevision: c.Sources["nico"].Revision, SourcePath: sourcePath(c, "nico"), Registry: c.StagingRegistry, Tag: c.NicoTag, Target: c.NicoTarget, Architecture: strings.TrimPrefix(c.Platform, "linux/"), SinglePlatform: enabled(c.SinglePlatform, false), BuilderName: c.BuilderName, PackagingBuilderName: c.PackagingBuilderName, BFBKernelVersion: c.BFBKernelVersion, ReuseBuilder: enabled(c.ReuseBuilder, false), RegistryInsecure: true, DPFEnabled: enabled(c.IncludeDPF, true), DPFChartVersion: "0.1.0", DPFBuildVersion: "v0.0.1", Timeout: c.TimeoutSeconds, ImageRegistry: c.ImageRegistry, ChartRegistry: c.ChartRegistry}
}

func dpfRequest(c types.Config) nico_vm.DPFBuildSupportImagesRequest {
	return nico_vm.DPFBuildSupportImagesRequest{SinglePlatform: enabled(c.SinglePlatform, false), Architecture: strings.TrimPrefix(c.Platform, "linux/"), WorkingDirectory: filepath.Join(c.WorkDir, "dpf-support"), Registry: c.StagingRegistry, ImageRegistry: c.ImageRegistry}
}
func dpfPXERequest(c types.Config) nico_vm.DPFBuildPXEImagesRequest {
	scout := c.DPFScoutBinaryPath
	if scout == "" {
		scout = filepath.Join(sourcePath(c, "nico"), "target-arm64-local", "aarch64-unknown-linux-gnu", "release", "forge-scout")
	}
	return nico_vm.DPFBuildPXEImagesRequest{
		WorkingDirectory: filepath.Join(c.WorkDir, "dpf-pxe"), SourcePath: sourcePath(c, "nico"), ScoutBinaryPath: scout,
		PXEArtifactBaseImage: c.DPFPXEBaseImage, HostPXEArtifactImage: c.DPFHostPXEImage,
		Registry: c.StagingRegistry, Tag: "0.0.1", Architecture: strings.TrimPrefix(c.Platform, "linux/"),
		BuilderOnly: !enabled(c.IncludeDPFPXE, false), ImageRegistry: c.ImageRegistry,
	}
}
func sourcePath(c types.Config, key string) string { return filepath.Join(c.WorkDir, "sources", key) }

// Inventory resolves exactly the references used by each selected build group.
func Inventory(config types.Config) ([]types.Image, error) {
	c, err := normalize(config)
	if err != nil {
		return nil, err
	}
	var images []types.Image
	appendImage := func(group, key, tag, platform, source string) error {
		imagePath := rms_test.ImagePath(key)
		switch key {
		case "stratumsim":
			imagePath = "stratumsim-" + strings.TrimPrefix(c.Platform, "linux/")
		case "rms":
			imagePath = "rms-api"
		}
		ref, err := c.ImageRegistry.Resolve(key, imagePath, tag)
		if err != nil {
			return err
		}
		images = append(images, types.Image{Key: key, Group: group, Reference: ref, Platform: platform, Source: c.Sources[source], Status: "planned"})
		return nil
	}
	for _, group := range c.Groups {
		switch group {
		case "launch-layer":
			registryHost := ""
			components := append(append([]imagebuild.Component{}, imagebuild.CSC...), imagebuild.DH...)
			for _, component := range components {
				if err := appendImage(group, "mono-"+component.Name, imagebuild.SourceImageTag(c.Sources[group].Revision), c.Platform, group); err != nil {
					return nil, err
				}
				host, _, _ := strings.Cut(images[len(images)-1].Reference, "/")
				if registryHost != "" && registryHost != host {
					return nil, fmt.Errorf("launch layer image overrides must use the same registry host")
				}
				registryHost = host
			}
		case "exchange":
			if err := appendImage(group, "auth-callout", imagebuild.SourceImageTag(c.Sources[group].Revision), c.Platform, group); err != nil {
				return nil, err
			}
		case "simulators":
			for _, pair := range []struct{ key, source, tag string }{{"stratumsim", "stratum", short(c.Sources["stratum"].Revision)}, {"stratumsim-rust-builder", "stratum", imagebuild.StratumBuilderTag(c.Sources["stratum"].Revision, c.Platform)}, {"rms", "rms", short(c.Sources["rms"].Revision)}, {"nico-fleet-network", "", "py312-v1"}} {
				if err := appendImage(group, pair.key, pair.tag, c.Platform, pair.source); err != nil {
					return nil, err
				}
			}
		case "rms-tests":
			for _, pair := range []struct{ key, source string }{{"rms-test-service", "rms-tests"}, {"rms-test-device-environment", "stratum-tests"}, {"rms-test-runner", ""}} {
				if err := appendImage(group, pair.key, short(c.Sources[pair.source].Revision), c.Platform, pair.source); err != nil {
					return nil, err
				}
			}
		case "nico", "vm-support":
			var specs []nico_lab.ImageSpec
			if group == "nico" {
				specs, err = nico_lab.ImageInventory(nicoRequest(c))
			} else {
				specs, err = nico_vm.DPFSupportImageInventory(dpfRequest(c))
			}
			if err != nil {
				return nil, err
			}
			if group == "vm-support" && enabled(c.IncludeDPF, true) {
				pxe, e := nico_vm.DPFPXEImageInventory(dpfPXERequest(c))
				if e != nil {
					return nil, e
				}
				specs = append(specs, pxe...)
			}
			for _, spec := range specs {
				source := c.Sources["nico"]
				switch spec.Key {
				case "nico-vm-bmc-mock":
					source = c.Sources["nico-vm-bmc"]
				case "nico-dpf-bmc-mock":
					source = types.Source{Repository: nico_vm.DefaultBMCSourceRepository, Revision: nico_vm.DefaultBMCSourceRevision}
				case "nico-dpf-ovs-cni":
					source = types.Source{Repository: "nvcr.io/nvidia/doca/ovs-cni-plugin", Revision: "sha256:162caeb599709a48bd847beadd9ea158b657158b64a7313ef9d9ea8862ead41e"}
					nativeCNI, policyErr := c.ImageRegistry.NativeDPFCNI()
					if policyErr != nil {
						return nil, policyErr
					}
					if enabled(c.SinglePlatform, false) || nativeCNI {
						source = types.Source{Repository: "https://github.com/NVIDIA/doca-platform.git", Revision: "8551df0d3ac4ed51a67d4a5148a7646493a30e10"}
					}
				}
				status := "planned"
				if spec.InputDerived {
					status = "awaiting-build-inputs"
				}
				images = append(images, types.Image{Key: spec.Key, Group: group, Reference: spec.Reference, Platform: spec.Platform, Source: source, Status: status, InputDerived: spec.InputDerived})
			}
		}
	}
	return images, nil
}

// Publish continues independent groups after a failure unless FailFast is set,
// and reports incomplete publication as an error. Existing remote tags are never
// intentionally replaced.
func Publish(ctx context.Context, config types.Config) (types.Result, error) {
	c, err := normalize(config)
	if err != nil {
		return types.Result{}, err
	}
	images, err := Inventory(c)
	if err != nil {
		return types.Result{}, err
	}
	result := types.Result{Images: images, Failures: map[string]string{}, Planned: enabled(c.InventoryOnly, false) || danteexec.DefaultExecMode == "dry-run"}
	if result.Planned {
		return result, danteexec.RecordActionEvent("DSX image publication inventory", map[string]any{"images": images, "platform": c.Platform})
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if runtime.GOOS != "linux" {
		return result, fmt.Errorf("publish-dsx-images must run on a Linux builder; use inventory_only to inspect the catalog elsewhere")
	}
	if "linux/"+runtime.GOARCH != c.Platform {
		return result, fmt.Errorf("native simulator and support builds require %s runner; this runner is linux/%s", c.Platform, runtime.GOARCH)
	}
	if err := os.MkdirAll(c.WorkDir, 0755); err != nil {
		return result, err
	}
	if err := writePublicationResult(c.WorkDir, result); err != nil {
		return result, err
	}
	if err := imagecache.AuthenticateLocal(c.ImageRegistry); err != nil {
		result.Failures["authentication"] = "registry authentication failed"
		writeErr := writePublicationResult(c.WorkDir, result)
		return result, errors.Join(fmt.Errorf("authenticate DSX image registry: %w", err), writeErr)
	}
	return publishGroups(ctx, c, result, publishGroup)
}

func publishGroups(ctx context.Context, c types.Config, result types.Result, publish func(context.Context, types.Config, string, *types.Result) error) (types.Result, error) {
	var failures []error
	for groupIndex, group := range c.Groups {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			result.Failures["context"] = err.Error()
			break
		}
		for index := range result.Images {
			if result.Images[index].Group == group {
				result.Images[index].Status = "publishing"
			}
		}
		if err := writePublicationResult(c.WorkDir, result); err != nil {
			failures = append(failures, err)
			result.Failures["publication-report"] = err.Error()
			break
		}
		fmt.Fprintf(os.Stdout, "Publishing DSX image group %s\n", group)
		groupCtx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
		err := publish(groupCtx, c, group, &result)
		if err == nil {
			err = groupCtx.Err()
		}
		cancel()
		for index := range result.Images {
			if result.Images[index].Group == group {
				if err == nil {
					result.Images[index].Status = "available"
				} else if result.Images[index].Status == "available" {
					// A later independent support-image build can fail after this
					// image has already reported a verified publication.
					continue
				} else if result.Images[index].InputDerived && result.Images[index].Reference == "" {
					result.Images[index].Status = "awaiting-build-inputs"
				} else {
					result.Images[index].Status = "unverified"
				}
			}
		}
		if err != nil {
			result.Failures[group] = err.Error()
			failures = append(failures, fmt.Errorf("%s: %w", group, err))
			fmt.Fprintf(os.Stderr, "DSX group %s failed: %v\n", group, err)
		}
		stopAfterGroup := err != nil && enabled(c.FailFast, false)
		if stopAfterGroup {
			for _, skipped := range c.Groups[groupIndex+1:] {
				for index := range result.Images {
					if result.Images[index].Group == skipped {
						result.Images[index].Status = "skipped"
					}
				}
			}
		}
		if err := writePublicationResult(c.WorkDir, result); err != nil {
			failures = append(failures, err)
			result.Failures["publication-report"] = err.Error()
			break
		}
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			result.Failures["context"] = ctx.Err().Error()
			break
		}
		if stopAfterGroup {
			break
		}
	}
	result.Complete = len(failures) == 0
	if err := writePublicationResult(c.WorkDir, result); err != nil {
		result.Complete = false
		failures = append(failures, err)
	}
	return result, errors.Join(failures...)
}

func checkout(c types.Config, key string) error {
	source := c.Sources[key]
	_, err := nico_lab.NewLocalClient().CheckoutSource(nico_lab.SourceCheckoutRequest{Repository: source.Repository, Revision: source.Revision, SourcePath: sourcePath(c, key), Update: true, IncludeSubmodules: key == "nico"})
	return err
}

func ensureStagingRegistry(c types.Config) error {
	// Custom staging registries are managed by their operator.
	if c.StagingRegistry != "127.0.0.1:5000/dsx-build" {
		return nil
	}
	script := `set -euo pipefail
if docker container inspect dante-dsx-image-registry >/dev/null 2>&1; then
 docker start dante-dsx-image-registry >/dev/null
else
 docker run -d --name dante-dsx-image-registry --restart unless-stopped -p 127.0.0.1:5000:5000 -v dante-dsx-image-registry:/var/lib/registry registry:2
fi
`
	cmd := danteexec.Command("bash", "-c", script)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func publishGroup(ctx context.Context, c types.Config, group string, result *types.Result) error {
	source := c.Sources[group]
	switch group {
	case "launch-layer", "exchange":
		components := imagebuild.Exchange
		if group == "launch-layer" {
			components = append(append([]imagebuild.Component{}, imagebuild.CSC...), imagebuild.DH...)
		}
		return imagebuild.Publish(source.Repository, buildtypes.Options{GitRef: source.Revision, Registry: c.ImageRegistry.Repository, Platform: c.Platform, ImageRegistry: c.ImageRegistry}, components)
	case "nico":
		if err := checkout(c, "nico"); err != nil {
			return err
		}
		if err := ensureStagingRegistry(c); err != nil {
			return err
		}
		_, err := nico_lab.NewLocalClient().BuildImages(nicoRequest(c))
		return err
	case "simulators":
		if err := ensureStagingRegistry(c); err != nil {
			return err
		}
		timeout := c.TimeoutSeconds
		if timeout > 14400 {
			timeout = 14400
		}
		_, err := nico_lab.NewLocalClient().BuildSimulatorImages(nico_lab.SimulatorBuildRequest{BuildFleetNetwork: true, SourceRoot: filepath.Join(c.WorkDir, "sources", "simulators"), StratumRepository: c.Sources["stratum"].Repository, StratumRevision: c.Sources["stratum"].Revision, RMSRepository: c.Sources["rms"].Repository, RMSRevision: c.Sources["rms"].Revision, Registry: c.StagingRegistry, BazelPath: c.BazelPath, BazelCachePath: filepath.Join(c.WorkDir, "bazel-cache"), Jobs: c.Jobs, TimeoutSeconds: timeout, ImageRegistry: c.ImageRegistry})
		if err != nil {
			return err
		}
		builderRef, err := c.ImageRegistry.Resolve("stratumsim-rust-builder", "stratumsim-rust-builder", imagebuild.StratumBuilderTag(c.Sources["stratum"].Revision, c.Platform))
		if err != nil {
			return err
		}
		found, err := imagecache.Pull(builderRef, c.Platform, "")
		if err != nil || found {
			return err
		}
		builderSource := filepath.Join(c.WorkDir, "sources", "simulators", "stratum")
		if _, err := nico_lab.NewLocalClient().CheckoutSource(nico_lab.SourceCheckoutRequest{Repository: c.Sources["stratum"].Repository, Revision: c.Sources["stratum"].Revision, SourcePath: builderSource, Update: true}); err != nil {
			return err
		}
		_, err = imagebuild.PublishStratumBuilder(imagebuild.StratumBuilderRequest{SourcePath: builderSource, Revision: c.Sources["stratum"].Revision, Platform: c.Platform, ImageRegistry: c.ImageRegistry})
		return err
	case "rms-tests":
		for _, pair := range []struct{ key, source string }{{"rms-test-service", "rms-tests"}, {"rms-test-device-environment", "stratum-tests"}} {
			ref, err := c.ImageRegistry.Resolve(pair.key, rms_test.ImagePath(pair.key), short(c.Sources[pair.source].Revision))
			if err != nil {
				return err
			}
			found, err := imagecache.Pull(ref, c.Platform, "")
			if err != nil {
				return err
			}
			if !found {
				if err := checkout(c, pair.source); err != nil {
					return err
				}
			}
		}
		_, err := rms_test.PublishImages(ctx, rmsTestRequest(c))
		return err
	case "vm-support":
		_, supportErr := nico_vm.DPFBuildSupportImages(dpfRequest(c))
		if supportErr == nil {
			markImagePrefixAvailable(result, "nico-dpf-bmc-mock", "nico-dpf-ovs-cni")
		}
		pxeRefs, pxeErr := nico_vm.DPFBuildPXEImages(dpfPXERequest(c))
		return errors.Join(supportErr, pxeErr, recordDPFPXEReferences(c, result, pxeRefs))

	}
	return fmt.Errorf("unknown image group %q", group)
}

func rmsTestRequest(c types.Config) rms_test.PublishImagesRequest {
	module := ""
	if c.DanteSourcePath != "" {
		module = filepath.Join(c.DanteSourcePath, "src", "dante")
	}
	return rms_test.PublishImagesRequest{RuntimeDir: filepath.Join(c.WorkDir, "rms-test-runtime"), DanteSourcePath: module, DeviceSourcePath: sourcePath(c, "stratum-tests"), DeviceRevision: c.Sources["stratum-tests"].Revision, RMSPath: sourcePath(c, "rms-tests"), RMSRevision: c.Sources["rms-tests"].Revision, Platform: c.Platform, ImageRegistry: c.ImageRegistry}
}

func hasImagePrefix(key string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func markImagePrefixAvailable(result *types.Result, prefixes ...string) {
	for index := range result.Images {
		if hasImagePrefix(result.Images[index].Key, prefixes) && result.Images[index].Reference != "" {
			result.Images[index].Status = "available"
		}
	}
}

// imageReferenceBases resolves generated image prefixes from their producer's
// inventory so path and role-tag defaults stay identical to the runtime cache.
func imageReferenceBases(config cachetypes.Config, specs []nico_lab.ImageSpec) (map[string]string, error) {
	bases := make(map[string]string, len(specs))
	for _, spec := range specs {
		ref, err := config.Resolve(spec.Key, spec.Path, spec.Tag)
		if err != nil {
			return nil, err
		}
		bases[spec.Key] = ref
	}
	return bases, nil
}

func recordDPFPXEReferences(c types.Config, result *types.Result, references map[string]string) error {
	specs, err := nico_vm.DPFPXEImageInventory(dpfPXERequest(c))
	if err != nil {
		return err
	}
	bases, err := imageReferenceBases(c.ImageRegistry, specs)
	if err != nil {
		return err
	}
	var failures []error
	for index := range result.Images {
		image := &result.Images[index]
		if !strings.HasPrefix(image.Key, "nico-dpf-pxe-") {
			continue
		}
		ref := references[image.Key]
		if ref == "" {
			if image.InputDerived {
				image.Status = "awaiting-build-inputs"
			}
			if image.Key == "nico-dpf-pxe-artifacts" {
				failures = append(failures, fmt.Errorf("include_dpf_pxe requires dpf_dpu_vmi_path to publish generated firmware"))
			} else {
				failures = append(failures, fmt.Errorf("DPF PXE builder did not report a published reference for %s", image.Key))
			}
			continue
		}
		base, ok := bases[image.Key]
		if !ok {
			failures = append(failures, fmt.Errorf("unknown generated DPF image %s", image.Key))
			continue
		}
		valid := ref == base
		if image.InputDerived {
			suffix, matched := strings.CutPrefix(ref, base+"-inputs")
			valid = matched && regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(suffix)
		}
		if !valid {
			failures = append(failures, fmt.Errorf("DPF PXE builder reported an unexpected reference for %s: %s", image.Key, ref))
			continue
		}
		image.Reference = ref
		image.Status = "available"
	}
	return errors.Join(failures...)
}
