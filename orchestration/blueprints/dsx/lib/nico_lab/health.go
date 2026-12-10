// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_lab

import (
	_ "embed"
	"strconv"
)

// HardwareHealthCheckCompatibility patches the HTTP probe in a managed lab worktree.
// A NICo source that probes the service root, which answers 404, is changed to
// probe /livez. A source that already probes /livez or /metrics is left as is.
// The script must hold exactly one of the three probes.
func HardwareHealthCheckCompatibility(enabled bool) string {
	if !enabled {
		return ""
	}
	return `health_check = root / 'helm-prereqs/health-check.sh'
content = health_check.read_text()
old = '"http://localhost:9009/"'
new = '"http://localhost:9009/livez"'
metrics = '"http://localhost:9009/metrics"'
probes = (content.count(old), content.count(new), content.count(metrics))
if probes == (1, 0, 0):
    health_check.write_text(content.replace(old, new, 1))
elif probes not in ((0, 1, 0), (0, 0, 1)):
    raise RuntimeError('expected one recognized NICo hardware-health HTTP check')
`
}

//go:embed plaintext_rms_health.py
var plaintextRMSHealth string

func plaintextRMSHealthCompatibility(endpoint string) string {
	return plaintextRMSHealth + "\nconfigure_plaintext_rms_check(root, " + strconv.Quote(endpoint) + ")\n"
}
