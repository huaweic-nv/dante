<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Build NICo VM Runtime

Package runtime artifacts from a completed `build-nico-vm-images` workspace. The task builds host-side proxies and host PXE artifacts, fetches the checksum-pinned official BFB, publishes it unchanged, and packages the vendor CNI. It does not start the deployment or rebuild VM disks.

| Parameter | Default | Description |
| --- | --- | --- |
| `registry_insecure` | `false` | Allow plain HTTP manifest lookup only for the selected image_registry repository host; Docker daemon trust must already be configured |
| `local` | `true` | Run on the DANTE runner; false executes on the configured SSH target with target-local paths |
| `working_directory` | `unset` | Existing build-nico-vm-images workspace on the selected build host; runtime must not be activated |
| `image_registry` | `unset` | Published PXE and stock CNI inputs; inherits global image_registry |
| `artifact_cache` | `false` | Reuse input-addressed PXE/CNI and vmctl caches; publish missing entries only when image_registry.artifact_publish is true. Requires a `vm` with the `artifacts` command; a vmctl built from public source has none, so keep this `false` with `vm_source_revision`. |

```yaml
global:
  block_on_exit: always
  visualizer: {enabled: true, host: 127.0.0.1, port: 8888}
  image_registry:
    repository: nvcr.io/0494871591892252/devtech-core
tasks:
  build-nico-vm-runtime:
    working_directory: /var/tmp/dante-native-vm-images
workflows:
  build-runtime: [build-nico-vm-runtime]
```

```bash
dante execute --workspace /var/tmp/dante-image-workspace --config dante.yaml --workflow build-runtime
```

The result includes the prepared deployment stack, artifact receipt, published cache image references, and completion status. A deployment verifies the receipt before using the runtime. Dry-run records intended actions without creating files.
