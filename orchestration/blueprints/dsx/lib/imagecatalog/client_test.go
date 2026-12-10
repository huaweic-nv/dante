// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package imagecatalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	charttypes "github.com/nvidia/dante/src/dante/pkg/chartcache/types"
	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
	"github.com/nvidia/dante/src/dante/pkg/dsx/imagecatalog/types"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	danteexec "github.com/nvidia/dante/src/dante/pkg/exec"
)

func catalogConfig() types.Config {
	return types.Config{ImageRegistry: cachetypes.Config{Repository: "nvcr.io/0494871591892252/devtech-core"}}
}

func TestNICoImageBuildReceivesPristineChartRegistry(t *testing.T) {
	config := catalogConfig()
	config.ChartRegistry = charttypes.Config{Repository: "oci://nvcr.io/org/team", NGCAPIKey: "runtime-test-key"}
	request := nicoRequest(config)
	if request.ChartRegistry.Repository != config.ChartRegistry.Repository || request.ChartRegistry.NGCAPIKey != config.ChartRegistry.NGCAPIKey {
		t.Fatal("image publication lost inherited chart registry")
	}
}
func indexImages(images []types.Image) map[string]types.Image {
	out := map[string]types.Image{}
	for _, image := range images {
		out[image.Key] = image
	}
	return out
}

func TestPackagingBuilderPreservesMainBuilderAndImageSelection(t *testing.T) {
	config, err := normalize(catalogConfig())
	if err != nil {
		t.Fatal(err)
	}
	if nicoRequest(config).PackagingBuilderName != "" {
		t.Fatal("packaging must use the main builder unless explicitly configured")
	}
	original, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	config.PackagingBuilderName = "default"
	request := nicoRequest(config)
	if request.PackagingBuilderName != "default" || request.BuilderName != config.BuilderName || request.Architecture != "arm64" || request.Target != "images-all" {
		t.Fatalf("packaging override changed the source build selection: %+v", request)
	}
	withPackagingBuilder, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, withPackagingBuilder) {
		t.Fatal("packaging builder changed published references or target platforms")
	}
}

func TestBFBKernelChangesOnlyPhysicalBootArtifactReference(t *testing.T) {
	config := catalogConfig()
	config.Groups = []string{"nico"}
	disabled := false
	config.IncludeDPF = &disabled
	baseline, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	config.BFBKernelVersion = "6.8.0-1064-nvidia-64k"
	if nicoRequest(config).BFBKernelVersion != config.BFBKernelVersion {
		t.Fatal("physical BFB kernel selection was not passed to the source builder")
	}
	selected, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != len(baseline) {
		t.Fatal("kernel selection changed the image catalog size")
	}
	changed := 0
	for index, image := range selected {
		if image.Key == "boot-artifacts-aarch64" {
			if image.Reference != baseline[index].Reference+"-kernel-"+config.BFBKernelVersion {
				t.Fatalf("kernel-specific artifact cache tag missing: %+v", image)
			}
			image.Reference = baseline[index].Reference
			changed++
		}
		if !reflect.DeepEqual(image, baseline[index]) {
			t.Fatalf("kernel selection changed another image or target platform: %+v", image)
		}
	}
	if changed != 1 {
		t.Fatalf("expected exactly one physical BFB cache reference, got %d", changed)
	}
}

func TestInventoryRetainsKnownVersionsAndIsDeterministic(t *testing.T) {
	config := catalogConfig()
	config.Groups = []string{"launch-layer", "exchange", "simulators", "rms-tests"}
	first, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("inventory order or references changed between calls")
	}
	if len(first) != 24 {
		t.Fatalf("got %d images", len(first))
	}
	indexed := indexImages(first)
	for key, tag := range map[string]string{"mono-settings": "v1.1.0-rc.11", "mono-vm-image-controller": "v1.1.0-rc.11", "auth-callout": "v2.9.0", "stratumsim": "7e3296a19ec5", "stratumsim-rust-builder": "7e3296a19ec5-arm64", "rms": "5db9c6b3c380", "nico-fleet-network": "py312-v1", "rms-test-service": "9a8549cfb322", "rms-test-device-environment": "e3828b16616e", "rms-test-runner": "0.0.1"} {
		image, ok := indexed[key]
		if !ok {
			t.Fatalf("missing %s", key)
		}
		imagePath := key
		switch key {
		case "stratumsim":
			imagePath = "stratumsim-arm64"
		case "rms":
			imagePath = "rms-api"
		case "rms-test-runner":
			imagePath = "dante-local-run"
		}
		want := config.ImageRegistry.Repository + "/" + imagePath + ":" + tag
		if image.Reference != want {
			t.Errorf("%s: got %s want %s", key, image.Reference, want)
		}
		if image.Platform != "linux/arm64" || image.Status != "planned" {
			t.Errorf("unexpected metadata: %+v", image)
		}
	}
	if config.Sources != nil || config.Platform != "" {
		t.Fatal("inventory mutated input config")
	}
}

func TestInventoryIncludesAllSelectedFamiliesWithoutDuplicateKeys(t *testing.T) {
	images, err := Inventory(catalogConfig())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, image := range images {
		if seen[image.Key] {
			t.Fatalf("duplicate key %s", image.Key)
		}
		seen[image.Key] = true
		if image.Key == "machine-a-tron" {
			t.Fatal("retired simulator must never be included in the default catalog")
		}
		if image.Reference == "" {
			t.Errorf("missing reference: %s", image.Key)
		}
		if strings.Count(image.Reference, "/") != 3 {
			t.Errorf("NVCR path exceeds supported team depth: %s", image.Reference)
		}
	}
	for _, key := range []string{"mono-settings", "auth-callout", "nico", "stratumsim", "rms", "rms-test-runner"} {
		if !seen[key] {
			t.Errorf("missing family image %s", key)
		}
	}
	config := catalogConfig()
	disabled := false
	config.Groups = []string{"nico"}
	config.IncludeDPF = &disabled
	reduced, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range reduced {
		if image.Key == "machine-a-tron" || strings.HasPrefix(image.Key, "nico-dpf-") {
			t.Errorf("disabled image included: %s", image.Key)
		}
	}
}

func TestInventoryPreservesOriginalNamesAndDistinctRecipeTags(t *testing.T) {
	config := catalogConfig()
	images, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed := indexImages(images)
	bmcInput, err := nico_vm.BMCBuildInputDigest(nico_vm.DefaultBMCSourceRepository, nico_vm.DefaultBMCSourceRevision)
	if err != nil {
		t.Fatal(err)
	}
	for key, suffix := range map[string]string{
		"nico":                         "nico:b2a72e643609a8c188d06fb31ee2781c638d6bf8",
		"nico-buildcontainer-amd64":    "nico-buildcontainer:b2a72e643609a8c188d06fb31ee2781c638d6bf8-amd64",
		"nico-buildcontainer-arm64":    "nico-buildcontainer:b2a72e643609a8c188d06fb31ee2781c638d6bf8-arm64",
		"nico-runtime-container-amd64": "nico-runtime-container:b2a72e643609a8c188d06fb31ee2781c638d6bf8-amd64",
		"nico-runtime-container-arm64": "nico-runtime-container:b2a72e643609a8c188d06fb31ee2781c638d6bf8-arm64",
		"nico-dpf-arm64-builder":       "build-artifacts-container-cross-aarch64:b2a72e643609a8c188d06fb31ee2781c638d6bf8",
		"nico-dpf-pxe-builder":         "nico-local-pxe-builder:nico-local",
		"nico-dpf-bmc-mock":            "bmc-mock:nico-local-018bb3322d3c-vm-inputs" + bmcInput,
		"rms":                          "rms-api:5db9c6b3c380",
		"rms-test-runner":              "dante-local-run:0.0.1",
	} {
		if got := indexed[key].Reference; got != config.ImageRegistry.Repository+"/"+suffix {
			t.Errorf("%s: got %s, want original name/tag %s", key, got, suffix)
		}
	}
	seen := make(map[string]string)
	for _, image := range images {
		if previous := seen[image.Reference]; previous != "" {
			t.Fatalf("different recipes %s and %s collide at %s", previous, image.Key, image.Reference)
		}
		seen[image.Reference] = image.Key
		if strings.Contains(image.Reference, "/dsx-") {
			t.Errorf("added prefix remains in %s", image.Reference)
		}
	}
	config.Platform = "linux/amd64"
	config.Groups = []string{"simulators", "vm-support"}
	images, err = Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed = indexImages(images)
	if got := indexed["stratumsim"].Reference; got != config.ImageRegistry.Repository+"/stratumsim-amd64:7e3296a19ec5" {
		t.Fatalf("native Stratum image name differs from the source recipe: %s", got)
	}
}

func TestDPFPXEInventoryDistinguishesCompilerAndGeneratedInputs(t *testing.T) {
	config := catalogConfig()
	config.Groups = []string{"vm-support"}
	images, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed := indexImages(images)
	if indexed["nico-dpf-pxe-builder"].Reference != config.ImageRegistry.Repository+"/nico-local-pxe-builder:nico-local" {
		t.Fatal("default publication does not include the independent DPF PXE compiler")
	}
	if _, exists := indexed["nico-dpf-pxe-artifacts"]; exists {
		t.Fatal("generated firmware was selected without its explicit profile")
	}
	include := true
	config.IncludeDPFPXE = &include
	images, err = Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed = indexImages(images)
	for _, key := range []string{"nico-dpf-pxe-static", "nico-dpf-pxe-artifacts"} {
		if !indexed[key].InputDerived || indexed[key].Reference != "" || indexed[key].Status != "awaiting-build-inputs" {
			t.Fatalf("generated DPF image advertised a generic tag before its inputs were known: %+v", indexed[key])
		}
	}
	disabled := false
	config.IncludeDPF = &disabled
	if _, err := Inventory(config); err == nil {
		t.Fatal("generated DPF profile accepted with DPF disabled")
	}
}

func TestInventoryRejectsInvalidGroupSelections(t *testing.T) {
	for _, selection := range [][]string{{"unknown"}, {"nico", "nico"}, {""}} {
		config := catalogConfig()
		config.Groups = selection
		if _, err := Inventory(config); err == nil {
			t.Fatalf("accepted groups %v", selection)
		}
	}
	config := catalogConfig()
	config.Groups = []string{"exchange"}
	images, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0].Key != "auth-callout" {
		t.Fatalf("group filtering returned %v", images)
	}
	config.NicoTarget = "unsupported"
	if _, err := Inventory(config); err == nil {
		t.Fatal("accepted unknown NICo build target")
	}
}

func TestInventoryMergesGlobalTaskAndImageOverrides(t *testing.T) {
	global := cachetypes.Config{Repository: "nvcr.io/0494871591892252/devtech-core", Tag: "1.0.0", Images: map[string]cachetypes.Reference{"mono-settings": {Path: "shared-settings", Tag: "1.1.0"}}}
	task := cachetypes.Config{Tag: "2.0.0", Images: map[string]cachetypes.Reference{"mono-settings": {Tag: "2.1.0"}, "auth-callout": {Repository: "registry.example/custom", Path: "auth", Tag: "3.0.0"}}}
	config := types.Config{Groups: []string{"launch-layer", "exchange"}, ImageRegistry: task.WithDefaults(global)}
	images, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed := indexImages(images)
	expected := map[string]string{"mono-settings": "nvcr.io/0494871591892252/devtech-core/shared-settings:2.1.0", "mono-inventory": "nvcr.io/0494871591892252/devtech-core/mono-inventory:2.0.0", "auth-callout": "registry.example/custom/auth:3.0.0"}
	for key, ref := range expected {
		if indexed[key].Reference != ref {
			t.Errorf("%s = %s; want %s", key, indexed[key].Reference, ref)
		}
	}
	if global.Images["mono-settings"].Tag != "1.1.0" || task.Images["mono-settings"].Path != "" {
		t.Fatal("defaults merge mutated caller maps")
	}
}

func TestInventoryBranchRefsUseSameFallbackTagsAsBuilders(t *testing.T) {
	config := catalogConfig()
	config.Groups = []string{"launch-layer", "exchange", "rms-tests"}
	config.Sources = map[string]types.Source{"launch-layer": {Revision: "main"}, "exchange": {Revision: "feature/work"}, "rms-tests": {Revision: "main"}, "stratum-tests": {Revision: "feature/work"}}
	images, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range images {
		if !strings.HasSuffix(image.Reference, ":0.0.1") {
			t.Errorf("%s does not match unversioned build fallback: %s", image.Key, image.Reference)
		}
	}
}

func TestInventoryAndDryRunHaveNoBuildSideEffects(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "inventory", true: "dry-run"}[dryRun], func(t *testing.T) {
			previousMode, previousRecord := danteexec.DefaultExecMode, danteexec.DefaultRecordFile
			t.Cleanup(func() { danteexec.DefaultExecMode, danteexec.DefaultRecordFile = previousMode, previousRecord })
			directory := t.TempDir()
			danteexec.DefaultRecordFile = filepath.Join(directory, "actions.jsonl")
			danteexec.DefaultExecMode = "normal"
			if dryRun {
				danteexec.DefaultExecMode = "dry-run"
			}
			t.Setenv("PATH", filepath.Join(directory, "no-executables"))
			config := catalogConfig()
			config.ImageRegistry.NGCAPIKey = "test-ngc-key-must-not-login"
			config.WorkDir = filepath.Join(directory, "must-not-be-created")
			config.Groups = []string{"exchange"}
			inventory := !dryRun
			config.InventoryOnly = &inventory
			failFast := true
			config.FailFast = &failFast
			result, err := Publish(context.Background(), config)
			if err != nil {
				t.Fatal(err)
			}
			if !result.Planned || result.Complete || len(result.Images) != 1 || len(result.Failures) != 0 {
				t.Fatalf("unexpected result %+v", result)
			}
			if _, err := os.Stat(config.WorkDir); !os.IsNotExist(err) {
				t.Fatalf("planning touched build workdir: %v", err)
			}
		})
	}
}

func TestCanceledPublicationDoesNotCreateWorkspace(t *testing.T) {
	config := catalogConfig()
	config.WorkDir = filepath.Join(t.TempDir(), "not-created")
	config.Groups = []string{"exchange"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Publish(ctx, config)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	if _, err := os.Stat(config.WorkDir); !os.IsNotExist(err) {
		t.Fatalf("canceled publish touched workspace: %v", err)
	}
}

func TestPublicationAuthenticationFailureStopsBeforeGroupsAndWritesSafeReport(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("real catalog publication requires a Linux builder")
	}
	directory := t.TempDir()
	logPath := filepath.Join(directory, "commands")
	if err := os.WriteFile(filepath.Join(directory, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$AUTH_TEST_LOG\"\nexit 17\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AUTH_TEST_LOG", logPath)
	config := catalogConfig()
	config.Platform = "linux/" + runtime.GOARCH
	config.WorkDir = filepath.Join(directory, "publication")
	config.Groups = []string{"exchange"}
	config.ImageRegistry.NGCAPIKey = "test-ngc-key-must-not-be-recorded"
	result, err := Publish(context.Background(), config)
	if err == nil || !strings.Contains(err.Error(), "authentication failed") || result.Complete || result.Failures["authentication"] == "" {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	commands, _ := os.ReadFile(logPath)
	if string(commands) != "login\n" {
		t.Fatalf("unexpected Docker commands: %q", commands)
	}
	report, err := os.ReadFile(filepath.Join(config.WorkDir, "publication.json"))
	if err != nil || strings.Contains(string(report), config.ImageRegistry.NGCAPIKey) {
		t.Fatalf("publication report missing or contains credential: %v", err)
	}
}

func TestRMSRunnerUsesGoModuleWithinRepository(t *testing.T) {
	config, err := normalize(catalogConfig())
	if err != nil {
		t.Fatal(err)
	}
	config.DanteSourcePath = "/build/dante"
	request := rmsTestRequest(config)
	if request.DanteSourcePath != "/build/dante/src/dante" {
		t.Fatalf("runner module=%s", request.DanteSourcePath)
	}
	if request.RMSPath != filepath.Join(config.WorkDir, "sources", "rms-tests") || request.DeviceSourcePath != filepath.Join(config.WorkDir, "sources", "stratum-tests") {
		t.Fatalf("wrong source request: %+v", request)
	}
}

func TestSourceOverridesRejectCredentialsBeforeReporting(t *testing.T) {
	for _, repository := range []string{"https://token:secret@git.example/repo.git", "ssh://git:secret@git.example/repo.git", "https://git.example/repo.git?access_token=secret", "ext::run-command", "/private/source", "file:///private/source"} {
		config := catalogConfig()
		config.Sources = map[string]types.Source{"exchange": {Repository: repository}}
		_, err := Inventory(config)
		if err == nil {
			t.Errorf("accepted unsafe or unsupported repository %q", repository)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("credential leaked in error: %v", err)
		}
	}
	for _, repository := range []string{"ssh://git@git.example:12051/team/repo.git", "https://git.example/team/repo.git", "git@git.example:team/repo.git"} {
		config := catalogConfig()
		config.Groups = []string{"exchange"}
		config.Sources = map[string]types.Source{"exchange": {Repository: repository}}
		images, err := Inventory(config)
		if err != nil {
			t.Fatalf("valid repository: %v", err)
		}
		if images[0].Source.Repository != repository {
			t.Fatalf("source override lost: %+v", images[0])
		}
	}
}

func TestNICoServiceInventoryUsesCanonicalSourceWithIndependentAlias(t *testing.T) {
	config := catalogConfig()
	config.Groups = []string{"nico"}
	config.NicoTag = "runtime-alias"
	config.Sources = map[string]types.Source{"nico": {Revision: strings.Repeat("a", 40)}}
	first, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	config.Sources["nico"] = types.Source{Revision: strings.Repeat("b", 40)}
	second, err := Inventory(config)
	if err != nil {
		t.Fatal(err)
	}
	indexed := indexImages(second)
	changed := 0
	for _, image := range first {
		other := indexed[image.Key]
		switch image.Key {
		case "nico-dpf-forge-dpu-agent", "nico-dpf-forge-dhcp-server":
			if image.Reference == other.Reference || !strings.Contains(image.Reference, ":runtime-alias-dpf-") {
				t.Fatalf("service source identity lost: %+v vs %+v", image, other)
			}
			changed++
		default:
			if image.Reference != other.Reference {
				t.Fatalf("unrelated image reference changed: %s", image.Key)
			}
		}
	}
	if changed != 2 {
		t.Fatalf("got %d adapted service images", changed)
	}
}
