// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package deploy_nico

import (
	"errors"
	"fmt"
	build_nico_vm_images "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/build_nico_vm_images"
	build_nico_vm_runtime "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/build_nico_vm_runtime"
	deploy_rms "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/simulator/deploy_rms"
	deploy_stratum_sim "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/simulator/deploy_stratum_sim"
	"reflect"
	"strings"

	vmtypes "github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm/types"
	"github.com/nvidia/dante/src/dante/pkg/log"
	"github.com/nvidia/dante/src/dante/tasks"
	stages "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages"
	build_nico_images "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/build_nico_images"
	build_nico_simulator_images "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/build_nico_simulator_images"
	configure_nico_registry_trust "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/configure_nico_registry_trust"
	deploy_nico_registry "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/deploy_nico_registry"
	validate_nico_build_host "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/validate_nico_build_host"
	validate_nico_registry "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/build/validate_nico_registry"
	deploy_nico_k3s "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/cluster/deploy_nico_k3s"
	deploy_nico_microk8s "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/cluster/deploy_nico_microk8s"
	export_nico_kubeconfig "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/cluster/export_nico_kubeconfig"
	configure_nico "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/config/configure_nico"
	prepare_nico_lab_config "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/config/prepare_nico_lab_config"
	deploy_nico_prerequisites "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/dpf/deploy_nico_prerequisites"
	prepare_nico_dpf "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/dpf/prepare_nico_dpf"
	deploy_nico_core "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/releases/deploy_nico_core"
	deploy_nico_flow "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/releases/deploy_nico_flow"
	deploy_nico_openapi "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/releases/deploy_nico_openapi"
	deploy_nico_rest "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/releases/deploy_nico_rest"
	deploy_nico_site_agent "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/releases/deploy_nico_site_agent"
	import_nico_expected_inventory "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/simulator/import_nico_expected_inventory"
	register_nico_simulator_site "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/simulator/register_nico_simulator_site"
	checkout_nico_source "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/source/checkout_nico_source"
	analyze_nico_run "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/validate/analyze_nico_run"
	diagnose_nico "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/validate/diagnose_nico"
	validate_nico "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/validate/validate_nico"
	validate_nico_hardware "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/validate/validate_nico_hardware"
	deploy_nico_vms "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/vms/deploy_nico_vms"
	exercise_nico_machine_flow "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/vms/exercise_nico_machine_flow"
	install_nico_vm_prereqs "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/vms/install_nico_vm_prereqs"

	types "github.com/nvidia/dante/src/dante/tasks/deploy_nico/types"
)

const (
	TaskName    = "deploy-nico"
	Description = "Deploys the NICo lab end to end: source, images, cluster, configuration, prerequisites, releases, and the optional DPF, simulator, and VM lifecycle stages, then diagnoses, validates, and analyzes the run"
)

type Task struct {
	conf         types.Config
	workflowConf tasks.WorkflowConfig
}

func InitTask(c tasks.WorkflowConfig) (tasks.Task, error) {
	conf := c.Tasks.DeployNico
	if err := validateArtifactBuildStages(conf); err != nil {
		return nil, err
	}
	if err := validateStockDPUBMC(conf); err != nil {
		return nil, err
	}
	conf.ChartRegistry = conf.ChartRegistry.WithDefaults(c.ChartRegistryDefaults())
	conf.BuildNicoImages.ChartRegistry = conf.BuildNicoImages.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.PrepareNicoLabConfig.ChartRegistry = conf.PrepareNicoLabConfig.ChartRegistry.WithDefaults(conf.ChartRegistry)
	if err := prepareReleaseChartSelections(&conf, c.Tasks.DeployNico); err != nil {
		return nil, err
	}
	conf.PrepareNicoDpf.ChartRegistry = conf.PrepareNicoDpf.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.DeployNicoPrerequisites.ChartRegistry = conf.DeployNicoPrerequisites.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.DeployNicoCore.ChartRegistry = conf.DeployNicoCore.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.DeployNicoRest.ChartRegistry = conf.DeployNicoRest.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.DeployNicoFlow.ChartRegistry = conf.DeployNicoFlow.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.DeployNicoSiteAgent.ChartRegistry = conf.DeployNicoSiteAgent.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.ImageRegistry = conf.ImageRegistry.WithDefaults(c.ImageRegistryDefaults())
	conf.BuildNicoImages.ImageRegistry = conf.BuildNicoImages.ImageRegistry.WithDefaults(conf.ImageRegistry)
	if conf.BuildNicoImages.ImageRegistry.Enabled() {
		if len(conf.ValidateNicoBuildHost.Commands) == 0 {
			conf.ValidateNicoBuildHost.Commands = []string{"git", "make", "docker", "helm", "helmfile", "python3"}
		}
		conf.ValidateNicoBuildHost.Commands = append(conf.ValidateNicoBuildHost.Commands, "skopeo")
	}
	conf.BuildNicoSimulatorImages.ImageRegistry = conf.BuildNicoSimulatorImages.ImageRegistry.WithDefaults(conf.ImageRegistry)
	conf.BuildNicoVmImages.ImageRegistry = conf.BuildNicoVmImages.ImageRegistry.WithDefaults(conf.ImageRegistry)
	conf.BuildNicoVmRuntime.ImageRegistry = conf.BuildNicoVmRuntime.ImageRegistry.WithDefaults(conf.ImageRegistry)
	conf.DeployRms.ImageRegistry = conf.DeployRms.ImageRegistry.WithDefaults(conf.ImageRegistry)
	conf.DeployStratumSim.ImageRegistry = conf.DeployStratumSim.ImageRegistry.WithDefaults(conf.ImageRegistry)
	conf.DeployRms.ChartRegistry = conf.DeployRms.ChartRegistry.WithDefaults(conf.ChartRegistry)
	conf.PrepareNicoDpf.ImageRegistry = conf.PrepareNicoDpf.ImageRegistry.WithDefaults(conf.ImageRegistry)
	switch strings.TrimSpace(conf.ClusterBackend) {
	case types.ClusterBackendMicroK8s, types.ClusterBackendK3s:
	default:
		return nil, fmt.Errorf("%s cluster_backend must be %q or %q, got %q", TaskName, types.ClusterBackendMicroK8s, types.ClusterBackendK3s, conf.ClusterBackend)
	}
	// exercise-nico-machine-flow submits non-idempotent NICo mutations. As a
	// standalone task it refused retrying control settings; it now runs inside
	// deploy-nico, so the same guard applies to deploy-nico's own settings.
	if enabled(conf.VMLifecycle) && !enabled(conf.ExerciseNicoMachineFlow.Skip) {
		control := c.GetTaskControlConfig(TaskName)
		if control.MaxRetries != 1 || control.MinSuccesses != 1 || control.NumExecutions < 0 || control.NumExecutions > 1 {
			return nil, fmt.Errorf("%s runs exercise-nico-machine-flow, which submits non-idempotent NICo mutations; it requires max_retries: 1, min_successes: 1, and num_executions no greater than 1 (or vm_lifecycle: false, or exercise-nico-machine-flow.skip: true)", TaskName)
		}
	}
	return &Task{conf: conf, workflowConf: c}, nil
}

func (t Task) GetName() string { return TaskName }

func validateArtifactBuildStages(conf types.Config) error {
	if (enabled(conf.BuildNicoVmImages.Enabled) || enabled(conf.BuildNicoVmRuntime.Enabled)) && (!enabled(conf.DPFLifecycle.Enabled) || !enabled(conf.VMLifecycle)) {
		return fmt.Errorf("VM artifact build stages require dpf_lifecycle.enabled and vm_lifecycle")
	}
	return nil
}

// validateStockDPUBMC rejects a stock DPU BMC selection that this task would
// accept and then not apply, which would start the simulated BMC instead.
func validateStockDPUBMC(conf types.Config) error {
	selected, err := conf.PrepareNicoDpf.DPF.DPUBMC.NormalizeFRURevision()
	if err != nil {
		return fmt.Errorf("%s prepare-nico-dpf.dpf: %w", TaskName, err)
	}
	images, err := conf.BuildNicoVmImages.DPUBMC.NormalizeFRURevision()
	if err != nil {
		return fmt.Errorf("%s build-nico-vm-images: %w", TaskName, err)
	}
	for _, mapping := range []struct {
		name string
		bmc  *vmtypes.DPUBMCConfig
	}{{"prepare-nico-dpf.dpf.dpu_bmc", selected}, {"build-nico-vm-images.dpu_bmc", images}} {
		if bmc := mapping.bmc; bmc != nil && !bmc.Selected() && (enabled(bmc.EnableProxy) || enabled(bmc.LargeWrites)) {
			return fmt.Errorf("%s %s sets options without firmware and rshim_image, so no stock DPU BMC is selected", TaskName, mapping.name)
		}
	}
	// deploy passes prepare-nico-dpf's selection to its VM image build and
	// replaces whatever the build stage itself was given.
	if images.Selected() && (!selected.Selected() || !reflect.DeepEqual(images, selected)) {
		return fmt.Errorf("%s takes the stock DPU BMC selection from prepare-nico-dpf.dpf.dpu_bmc and passes it to its VM image build; build-nico-vm-images.dpu_bmc differs from it and would be replaced. Set prepare-nico-dpf.dpf.dpu_bmc and remove the other", TaskName)
	}
	if selected.Selected() && !enabled(conf.DPFLifecycle.Enabled) {
		return fmt.Errorf("%s prepare-nico-dpf.dpf.dpu_bmc requires dpf_lifecycle.enabled, and vm_lifecycle to build and start the VMs; without the DPF stages the selection is not applied and the simulated DPU BMC starts", TaskName)
	}
	return nil
}

// Run executes the deploy stages in dependency order. diagnose-nico,
// validate-nico, and analyze-nico-run always run afterwards, even when an
// earlier stage failed, matching their former run_when: always settings.
func (t Task) Run(r tasks.WorkflowResults) (out tasks.WorkflowResults, err error) {
	sr := &stages.Results{Workflow: r}
	if r.DeployNico != nil {
		// Repeated invocations can interleave standalone workflow tasks with
		// selected stages. Keep earlier outputs when their stages are skipped.
		sr.Result = *r.DeployNico
	}
	defer func() {
		err = errors.Join(err, t.runAlways(sr))
		result := sr.Result
		r.DeployNico = &result
		out = r
	}()
	return r, t.deploy(sr)
}

func (t Task) deploy(sr *stages.Results) error {
	w, c := t.workflowConf, t.conf
	if err := c.PrepareNicoLabConfig.ValidateSkippedChartSelection(sr.PrepareNicoLabConfig); err != nil {
		return err
	}
	if _, err := timedStage("checkout-nico-source", checkout_nico_source.Run, w, c.CheckoutNicoSource, sr); err != nil {
		return err
	}
	if _, err := timedStage("validate-nico-build-host", validate_nico_build_host.Run, w, c.ValidateNicoBuildHost, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-nico-registry", deploy_nico_registry.Run, w, c.DeployNicoRegistry, sr); err != nil {
		return err
	}
	if _, err := timedStage("build-nico-images", build_nico_images.Run, w, c.BuildNicoImages, sr); err != nil {
		return err
	}
	if enabled(c.SimulatorSiteLifecycle.Enabled) {
		if _, err := timedStage("build-nico-simulator-images", build_nico_simulator_images.Run, w, c.BuildNicoSimulatorImages, sr); err != nil {
			return err
		}
	}
	if _, err := timedStage("validate-nico-registry", validate_nico_registry.Run, w, c.ValidateNicoRegistry, sr); err != nil {
		return err
	}
	if err := t.deployCluster(sr); err != nil {
		return err
	}
	if _, err := timedStage("prepare-nico-lab-config", prepare_nico_lab_config.Run, w, c.PrepareNicoLabConfig, sr); err != nil {
		return err
	}
	if _, err := timedStage("configure-nico", configure_nico.Run, w, c.ConfigureNico, sr); err != nil {
		return err
	}
	if enabled(c.DPFLifecycle.Enabled) {
		// prepare-nico-dpf consumes the install-nico-vm-prereqs result, so the
		// DPF lifecycle installs the VM prerequisites ahead of it.
		if enabled(c.VMLifecycle) {
			if _, err := timedStage("install-nico-vm-prereqs", install_nico_vm_prereqs.Run, w, c.InstallNicoVmPrereqs, sr); err != nil {
				return err
			}
			// Keep the generated flavor and deployment selection consistent.
			images := c.BuildNicoVmImages
			images.DPUBMC = c.PrepareNicoDpf.DPF.DPUBMC
			images.DPUBootDiagnostics = c.PrepareNicoDpf.DPF.DPUBootDiagnostics
			if _, err := timedStage("build-nico-vm-images", build_nico_vm_images.Run, w, images, sr); err != nil {
				return err
			}
			if _, err := timedStage("build-nico-vm-runtime", build_nico_vm_runtime.Run, w, c.BuildNicoVmRuntime, sr); err != nil {
				return err
			}
		}
		if _, err := timedStage("prepare-nico-dpf", prepare_nico_dpf.Run, w, c.PrepareNicoDpf, sr); err != nil {
			return err
		}
	}
	if _, err := timedStage("deploy-nico-prerequisites", deploy_nico_prerequisites.Run, w, c.DeployNicoPrerequisites, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-rms", deploy_rms.Run, w, c.DeployRms, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-stratum-sim", deploy_stratum_sim.Run, w, c.DeployStratumSim, sr); err != nil {
		return err
	}
	if err := t.deployReleases(sr); err != nil {
		return err
	}
	if enabled(c.SimulatorSiteLifecycle.Enabled) {
		if _, err := timedStage("register-nico-simulator-site", register_nico_simulator_site.Run, w, c.RegisterNicoSimulatorSite, sr); err != nil {
			return err
		}
		if _, err := timedStage("import-nico-expected-inventory", import_nico_expected_inventory.Run, w, c.ImportNicoExpectedInventory, sr); err != nil {
			return err
		}
	}
	if enabled(c.VMLifecycle) {
		if err := t.deployVMs(sr); err != nil {
			return err
		}
	}
	if enabled(c.HardwareValidation) {
		if _, err := timedStage("validate-nico-hardware", validate_nico_hardware.Run, w, c.ValidateNicoHardware, sr); err != nil {
			return err
		}
	}
	return nil
}

func (t Task) deployCluster(sr *stages.Results) error {
	w, c := t.workflowConf, t.conf
	if strings.TrimSpace(c.ClusterBackend) == types.ClusterBackendK3s {
		if _, err := timedStage("deploy-nico-k3s", deploy_nico_k3s.Run, w, c.DeployNicoK3s, sr); err != nil {
			return err
		}
		_, err := timedStage("configure-nico-registry-trust", configure_nico_registry_trust.Run, w, c.ConfigureNicoRegistryTrust, sr)
		return err
	}
	if _, err := timedStage("deploy-nico-microk8s", deploy_nico_microk8s.Run, w, c.DeployNicoMicrok8s, sr); err != nil {
		return err
	}
	_, err := timedStage("export-nico-kubeconfig", export_nico_kubeconfig.Run, w, c.ExportNicoKubeconfig, sr)
	return err
}

func (t Task) deployReleases(sr *stages.Results) error {
	w, c := t.workflowConf, t.conf
	if _, err := timedStage("deploy-nico-core", deploy_nico_core.Run, w, c.DeployNicoCore, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-nico-rest", deploy_nico_rest.Run, w, c.DeployNicoRest, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-nico-openapi", deploy_nico_openapi.Run, w, c.DeployNicoOpenapi, sr); err != nil {
		return err
	}
	if _, err := timedStage("deploy-nico-flow", deploy_nico_flow.Run, w, c.DeployNicoFlow, sr); err != nil {
		return err
	}
	_, err := timedStage("deploy-nico-site-agent", deploy_nico_site_agent.Run, w, c.DeployNicoSiteAgent, sr)
	return err
}

func (t Task) deployVMs(sr *stages.Results) error {
	w, c := t.workflowConf, t.conf
	if !enabled(c.DPFLifecycle.Enabled) || sr.InstallNicoVmPrereqs == nil {
		if _, err := timedStage("install-nico-vm-prereqs", install_nico_vm_prereqs.Run, w, c.InstallNicoVmPrereqs, sr); err != nil {
			return err
		}
	}
	if _, err := timedStage("deploy-nico-vms", deploy_nico_vms.Run, w, c.DeployNicoVms, sr); err != nil {
		return err
	}
	_, err := timedStage("exercise-nico-machine-flow", exercise_nico_machine_flow.Run, w, c.ExerciseNicoMachineFlow, sr)
	return err
}

// runAlways runs the diagnostic and reporting stages. Each runs regardless of
// the others' outcome; their errors are joined.
func (t Task) runAlways(sr *stages.Results) error {
	w, c := t.workflowConf, t.conf
	var errs []error
	if _, err := timedStage("diagnose-nico", diagnose_nico.Run, w, c.DiagnoseNico, sr); err != nil {
		log.Error(fmt.Sprintf("%s: diagnose-nico failed: %s", TaskName, err))
		errs = append(errs, err)
	}
	if _, err := timedStage("validate-nico", validate_nico.Run, w, c.ValidateNico, sr); err != nil {
		log.Error(fmt.Sprintf("%s: validate-nico failed: %s", TaskName, err))
		errs = append(errs, err)
	}
	if _, err := timedStage("analyze-nico-run", analyze_nico_run.Run, w, c.AnalyzeNicoRun, sr); err != nil {
		log.Error(fmt.Sprintf("%s: analyze-nico-run failed: %s", TaskName, err))
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func enabled(value *bool) bool {
	return value != nil && *value
}
