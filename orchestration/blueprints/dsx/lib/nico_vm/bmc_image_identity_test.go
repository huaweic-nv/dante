// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
	danteexec "github.com/nvidia/dante/src/dante/pkg/exec"
)

func TestBMCBuildIdentityTracksOnlySourceAdapterInputsAndRecipe(t *testing.T) {
	adapterInput := bmcAdapterInputsDir + "/adapter/src/main.rs"
	assets := fstest.MapFS{
		adapterInput:                           &fstest.MapFile{Data: []byte("adapter")},
		bmcAdapterInputsDir + "/Containerfile": &fstest.MapFile{Data: []byte("containerfile")},
		bmcAdapterSourcePin:                    &fstest.MapFile{Data: []byte("BMC_SOURCE_REVISION=pinned")},
		bmcBuildRecipePath:                     &fstest.MapFile{Data: []byte("build recipe")},
	}
	repository, revision := DefaultBMCSourceRepository, DefaultBMCSourceRevision
	original, err := bmcBuildInputDigest(assets, repository, revision)
	if err != nil || len(original) != 64 {
		t.Fatalf("invalid BMC input digest: %s %v", original, err)
	}
	for _, name := range []string{adapterInput, bmcBuildRecipePath} {
		before := assets[name].Data
		assets[name].Data = append(append([]byte{}, before...), []byte(" changed")...)
		changed, err := bmcBuildInputDigest(assets, repository, revision)
		assets[name].Data = before
		if err != nil || changed == original {
			t.Fatalf("changed %s with the same git revision retained stale identity: %s %v", name, changed, err)
		}
	}
	assets[bmcAdapterInputsDir+"/adapter/src/new.rs"] = &fstest.MapFile{Data: []byte("new")}
	if added, err := bmcBuildInputDigest(assets, repository, revision); err != nil || added == original {
		t.Fatalf("an added adapter input retained stale identity: %s %v", added, err)
	}
	delete(assets, bmcAdapterInputsDir+"/adapter/src/new.rs")
	for _, source := range [][2]string{{repository + "-fork", revision}, {repository, strings.Repeat("a", 40)}} {
		changed, err := bmcBuildInputDigest(assets, source[0], source[1])
		if err != nil || changed == original {
			t.Fatalf("changed source retained stale identity: %v %s %v", source, changed, err)
		}
	}
	assets[bmcAdapterSourcePin] = &fstest.MapFile{Data: []byte("BMC_SOURCE_REVISION=other")}
	assets["assets/adapter/unrelated-runtime.sh"] = &fstest.MapFile{Data: []byte("changed runtime")}
	unchanged, err := bmcBuildInputDigest(assets, repository, revision)
	if err != nil || unchanged != original {
		t.Fatalf("source pin text or an unrelated runtime changed BMC identity: %s %v", unchanged, err)
	}
	delete(assets, bmcBuildRecipePath)
	if _, err := bmcBuildInputDigest(assets, repository, revision); err == nil {
		t.Fatal("accepted a missing build recipe")
	}
}

// The shell recipe and the Go identity must agree on the adapter input digest.
func TestBMCAdapterInputsDigestMatchesBuildRecipe(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is unavailable")
	}
	want, err := bmcAdapterInputsDigest(managedHostAssets)
	if err != nil {
		t.Fatal(err)
	}
	script := `cd "$1" && find . -type f ! -name source.env | LC_ALL=C sort | while IFS= read -r input; do sha256sum "${input#./}"; done | sha256sum`
	output, err := exec.Command("sh", "-c", script, "sh", filepath.Join("assets", "nico-local", "bmc-mock")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(output))[0]; got != want {
		t.Fatalf("build-bmc-mock.sh digest %s differs from Go identity %s", got, want)
	}
	recipe, err := managedHostAssets.ReadFile(bmcBuildRecipePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"find . -type f ! -name source.env | LC_ALL=C sort", `while IFS= read -r input; do sha256sum "${input#./}"; done | sha256sum`} {
		if !strings.Contains(string(recipe), fragment) {
			t.Fatalf("build-bmc-mock.sh no longer uses the shared adapter digest recipe: missing %q", fragment)
		}
	}
}

func TestDPFBMCCacheReferencesAgreeAndPreserveExplicitAliases(t *testing.T) {
	digest, err := BMCBuildInputDigest(DefaultBMCSourceRepository, DefaultBMCSourceRevision)
	if err != nil {
		t.Fatal(err)
	}
	canonical := "nvcr.io/org/team/bmc-mock:nico-local-" + DefaultBMCSourceRevision[:12] + "-vm-inputs" + digest
	for _, tc := range []struct {
		name   string
		config cachetypes.Config
		tag    string
		want   string
	}{
		{"canonical", cachetypes.Config{Repository: "nvcr.io/org/team"}, "", canonical},
		{"common selection", cachetypes.Config{Repository: "nvcr.io/org/team", Tag: "selected.1"}, "", "nvcr.io/org/team/bmc-mock:selected.1"},
		{"generic source tag", cachetypes.Config{Repository: "nvcr.io/org/team"}, "source", canonical},
		{"generic PXE tag", cachetypes.Config{Repository: "nvcr.io/org/team"}, "0.0.1", canonical},
		{"bundle alias", cachetypes.Config{Repository: "nvcr.io/org/team", Images: map[string]cachetypes.Reference{
			"nico-dpf-bmc-mock": {Repository: "nvcr.io/org/other", Path: "selected-bmc", Tag: "nico-local-018bb3322d3c-vm-bundle-2.0.2"},
		}}, "", "nvcr.io/org/other/selected-bmc:nico-local-018bb3322d3c-vm-bundle-2.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inventory, err := DPFSupportImageInventory(DPFBuildSupportImagesRequest{ImageRegistry: tc.config, Tag: tc.tag})
			if err != nil || inventory[0].Reference != tc.want {
				t.Fatalf("unexpected BMC inventory: %+v %v", inventory, err)
			}
			environment, err := DPFImageCacheEnvironment(tc.config, tc.tag)
			if err != nil || environment["DANTE_DPF_BMC_CACHE_IMAGE"] != tc.want {
				t.Fatalf("runtime and inventory diverged: %v %v", environment, err)
			}
			labels, err := DPFBMCExpectedLabels()
			if err != nil || environment["DANTE_DPF_BMC_SOURCE_REVISION"] != labels["org.opencontainers.image.revision"] ||
				environment["DANTE_DPF_BMC_PATCH_SHA256"] != labels["io.dante.bmc.runtime-patch.sha256"] {
				t.Fatalf("runtime and publisher expected different labels: %v %v", labels, err)
			}
		})
	}
	inputs, err := bmcAdapterInputsDigest(managedHostAssets)
	if err != nil {
		t.Fatal(err)
	}
	labels, err := BMCExpectedLabels(strings.Repeat("b", 40))
	if err != nil || labels["org.opencontainers.image.revision"] != strings.Repeat("b", 40) ||
		labels["io.dante.bmc.runtime-patch.sha256"] != inputs {
		t.Fatalf("custom source labels lost the patched recipe: %v %v", labels, err)
	}
}

func TestValidateBMCImageRejectsStaleLabelsAndWrongPlatform(t *testing.T) {
	previous := danteexec.DefaultExecMode
	danteexec.DefaultExecMode = "standard"
	t.Cleanup(func() { danteexec.DefaultExecMode = previous })
	for _, tc := range []struct {
		name, architecture, revision, patch, diagnostic string
		modern, invalidJSON                             bool
	}{
		{name: "correct ARM64 sibling", architecture: "arm64", modern: true},
		{name: "legacy daemon", architecture: "arm64"},
		{name: "wrong sibling", architecture: "amd64", modern: true, diagnostic: "has platform linux/amd64; expected linux/arm64"},
		{name: "old runtime patch", architecture: "arm64", patch: "f22f23f213bcda580eb17c29e0995edc152371d23e320fdfe85dafde7d871256", diagnostic: "runtime-patch.sha256="},
		{name: "wrong source", architecture: "arm64", revision: strings.Repeat("c", 40), diagnostic: "image.revision="},
		{name: "missing labels", architecture: "arm64", patch: "absent", diagnostic: `runtime-patch.sha256=""`},
		{name: "invalid metadata", architecture: "arm64", invalidJSON: true, diagnostic: "decode BMC image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labels, err := DPFBMCExpectedLabels()
			if err != nil {
				t.Fatal(err)
			}
			if tc.revision != "" {
				labels["org.opencontainers.image.revision"] = tc.revision
			}
			if tc.patch != "" {
				labels["io.dante.bmc.runtime-patch.sha256"] = tc.patch
			}
			if tc.patch == "absent" {
				delete(labels, "io.dante.bmc.runtime-patch.sha256")
			}
			metadata, err := json.Marshal(map[string]any{"Os": "linux", "Architecture": tc.architecture, "Config": map[string]any{"Labels": labels}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.invalidJSON {
				metadata = []byte("invalid JSON")
			}
			if err := os.WriteFile(filepath.Join(dir, "metadata.json"), metadata, 0600); err != nil {
				t.Fatal(err)
			}
			fake := `#!/bin/sh
printf '%s\n' "$*" >>"$BMC_TEST_ROOT/calls"
case "$1 $2 $3" in
  'image inspect --help') [ "$BMC_TEST_MODERN" != true ] || echo ' --platform string'; exit 0 ;;
  'version --format '*) echo '1.56 1.56'; exit 0 ;;
  'image inspect --platform'|'image inspect --format') cat "$BMC_TEST_ROOT/metadata.json"; exit 0 ;;
  *) echo 'unexpected Docker operation' >&2; exit 99 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("BMC_TEST_ROOT", dir)
			t.Setenv("BMC_TEST_MODERN", fmt.Sprint(tc.modern))
			ref := "nvcr.io/org/team/bmc-mock:explicit-bundle-alias"
			err = ValidateDPFBMCImage(context.Background(), ref, "linux/arm64")
			if (err != nil) != (tc.diagnostic != "") || err != nil && !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("unexpected validation result: %v", err)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(calls), "inspect --platform linux/arm64") != tc.modern ||
				!strings.Contains(string(calls), ref) || strings.Contains(string(calls), "pull ") || strings.Contains(string(calls), "push ") {
				t.Fatalf("validation changed the selected image or inspected the wrong platform: %s", calls)
			}
		})
	}
}

func TestValidateBMCImageHonorsCancellationAndDryRun(t *testing.T) {
	previous := danteexec.DefaultExecMode
	t.Cleanup(func() { danteexec.DefaultExecMode = previous })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ValidateDPFBMCImage(ctx, "nvcr.io/org/team/bmc:explicit", "linux/arm64"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled validation continued: %v", err)
	}
	danteexec.DefaultExecMode = "dry-run"
	t.Setenv("PATH", t.TempDir())
	if err := ValidateDPFBMCImage(context.Background(), "nvcr.io/org/team/bmc:explicit", "linux/arm64"); err != nil {
		t.Fatalf("dry-run required Docker: %v", err)
	}
}
