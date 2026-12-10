// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"strings"
	"testing"

	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
)

func TestDPFImageInventoryPreservesSourceNamesAndRoleTags(t *testing.T) {
	config := cachetypes.Config{Repository: "nvcr.io/org/team"}
	support, err := DPFSupportImageInventory(DPFBuildSupportImagesRequest{ImageRegistry: config})
	if err != nil {
		t.Fatal(err)
	}
	bmcDigest, err := BMCBuildInputDigest(DefaultBMCSourceRepository, DefaultBMCSourceRevision)
	if err != nil {
		t.Fatal(err)
	}
	if support[0].Reference != "nvcr.io/org/team/bmc-mock:nico-local-018bb3322d3c-vm-inputs"+bmcDigest || !strings.HasPrefix(support[1].Reference, "nvcr.io/org/team/nico-local-ovs-cni:0.0.1-inputs") {
		t.Fatalf("wrong support source names: %+v", support)
	}
	images, err := DPFPXEImageInventory(DPFBuildPXEImagesRequest{Architecture: "arm64", Tag: "source", ImageRegistry: config})
	if err != nil {
		t.Fatal(err)
	}
	env, err := DPFImageCacheEnvironment(config, "source")
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range images {
		switch image.Key {
		case "nico-dpf-pxe-builder":
			if image.Reference != "nvcr.io/org/team/nico-local-pxe-builder:nico-local" || env["DANTE_DPF_PXE_BUILDER_CACHE_IMAGE"] != image.Reference {
				t.Fatalf("DPF builder lost original recipe tag: %+v", image)
			}
		case "nico-dpf-pxe-static", "nico-dpf-pxe-artifacts":
			if image.Path != "nvmetal-carbide" || image.Reference != "" || !image.InputDerived {
				t.Fatalf("generated artifact invented an input reference: %+v", image)
			}
		}
	}
	if env["DANTE_DPF_PXE_STATIC_CACHE_IMAGE"] != "nvcr.io/org/team/nvmetal-carbide:nico-local-pxe-static" || env["DANTE_DPF_PXE_FINAL_CACHE_IMAGE"] != "nvcr.io/org/team/nvmetal-carbide:nico-local-pxe-artifacts" {
		t.Fatalf("generated artifacts lost distinct original role tags: %v", env)
	}
}
