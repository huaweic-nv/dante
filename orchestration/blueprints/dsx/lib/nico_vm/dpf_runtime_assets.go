// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"io/fs"
	"strings"
)

//go:embed assets/adapter/*
var adapterAssets embed.FS

// DPFArchive packages the DPF example and its host configuration scripts.
func DPFArchive() ([]byte, string, error) {
	reference, _, err := referenceArchive()
	if err != nil {
		return nil, "", err
	}
	reader, err := gzip.NewReader(bytes.NewReader(reference))
	if err != nil {
		return nil, "", err
	}
	defer reader.Close()
	input := tar.NewReader(reader)
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	output := tar.NewWriter(compressed)
	for {
		header, err := input.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		if err := output.WriteHeader(header); err != nil {
			return nil, "", err
		}
		if _, err := io.Copy(output, input); err != nil {
			return nil, "", err
		}
	}
	err = fs.WalkDir(managedHostAssets, "assets/nico-local", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative := strings.TrimPrefix(name, "assets/nico-local/")
		if !strings.HasPrefix(relative, "bmc/") && !strings.HasPrefix(relative, "bmc-mock/") && relative != "build-bmc-mock.sh" {
			return nil
		}
		content, err := managedHostAssets.ReadFile(name)
		if err != nil {
			return err
		}
		mode := int64(0644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0755
		}
		if err := output.WriteHeader(&tar.Header{Name: "examples/nico-local/" + relative, Mode: mode, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = output.Write(content)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	err = fs.WalkDir(adapterAssets, "assets/adapter", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		content, err := adapterAssets.ReadFile(name)
		if err != nil {
			return err
		}
		if err := output.WriteHeader(&tar.Header{Name: "dante/" + strings.TrimPrefix(name, "assets/adapter/"), Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = output.Write(content)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if err := output.Close(); err != nil {
		return nil, "", err
	}
	if err := compressed.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buffer.Bytes())
	return buffer.Bytes(), hex.EncodeToString(sum[:]), nil
}

// stockDPUBMCAssetNames are the adapter files that build a stock BlueField-3 DPU BMC's flash pair and attach it to a
// stack.
var stockDPUBMCAssetNames = []string{"bf3-bfb-writer.go", "patch-bf3-usb.py", "stock-dpu-bmc.pkr.hcl",
	"stock_dpu_bmc.py"}

// StockDPUBMCAssets returns the stock DPU BMC adapter (stock_dpu_bmc.py, its vendor RShim daemon patch, its batching BFB
// writer and the writable flash's image build), keyed by file name, for another simulator that runs the same
// firmware. That simulator builds the vmctl-library FRU device.
func StockDPUBMCAssets() (map[string][]byte, error) {
	files := make(map[string][]byte, len(stockDPUBMCAssetNames))
	for _, name := range stockDPUBMCAssetNames {
		content, err := adapterAssets.ReadFile("assets/adapter/" + name)
		if err != nil {
			return nil, err
		}
		files[name] = content
	}
	return files, nil
}
