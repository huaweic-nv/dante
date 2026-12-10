// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	dante_exec "github.com/nvidia/dante/src/dante/pkg/exec"
	"github.com/nvidia/dante/src/dante/pkg/kubectl"
	"github.com/nvidia/dante/src/dante/pkg/log"
	"gopkg.in/yaml.v3"
)

var safeSiteValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var uuidValue = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// BootstrapREST installs the upstream REST dependency phases without installing
// REST, Flow, or the site-agent releases themselves.
func (c Client) BootstrapREST(req RESTBootstrapRequest) (PhaseResult, error) {
	var root, restRoot string
	if c.remote {
		root = strings.TrimSpace(req.SourcePath)
		restRoot = filepath.ToSlash(filepath.Join(root, "rest-api"))
		if root == "" {
			return PhaseResult{}, fmt.Errorf("NICo REST source path is required")
		}
	} else {
		var err error
		root, restRoot, err = resolveRESTSource(req.SourcePath)
		if err != nil {
			return PhaseResult{}, err
		}
	}
	keycloak := "false"
	if req.KeycloakEnabled {
		keycloak = "true"
	}
	script := fmt.Sprintf(`
set -euo pipefail
kubectl create namespace nico-rest 2>/dev/null || true
if ! kubectl get secret ca-signing-secret -n nico-rest >/dev/null 2>&1; then
  (cd %s && ./scripts/gen-site-ca.sh)
fi
kubectl apply -k %s
kubectl apply -k %s
kubectl rollout status statefulset/postgres -n postgres --timeout=180s
if %s; then
  (cd %s && ./setup.sh)
fi
kubectl apply -f %s
kubectl apply -k %s
kubectl wait --for=condition=Ready certificate/server-interservice-cert -n temporal --timeout=120s
kubectl wait --for=condition=Ready certificate/server-cloud-cert -n temporal --timeout=120s
kubectl wait --for=condition=Ready certificate/server-site-cert -n temporal --timeout=120s
helm upgrade --install temporal %s --namespace temporal -f %s %s --timeout 300s --wait
kubectl rollout status deploy/temporal-frontend -n temporal --timeout=120s
kubectl rollout status deploy/temporal-admintools -n temporal --timeout=120s
for namespace in cloud site flow; do
  %s temporal-namespace "${namespace}"
done
postgres_primary="$(kubectl get pods -n postgres -l application=spilo,spilo-role=master -o jsonpath='{.items[0].metadata.name}')"
[ -n "${postgres_primary}" ] || { echo "NICo PostgreSQL primary pod is unavailable" >&2; exit 1; }
kubectl exec -n postgres "${postgres_primary}" -- \
  su postgres -c "psql -d nico_rest -v ON_ERROR_STOP=1 \
    -c 'CREATE EXTENSION IF NOT EXISTS btree_gin;' \
    -c 'CREATE EXTENSION IF NOT EXISTS pg_trgm;'"
`, shellQuote(restRoot), shellQuote(filepath.Join(restRoot, "deploy/kustomize/base/cert-manager-io")), shellQuote(filepath.Join(restRoot, "deploy/kustomize/base/postgres")), keycloak, shellQuote(filepath.Join(root, "helm-prereqs/keycloak")), shellQuote(filepath.Join(restRoot, "deploy/kustomize/base/temporal-helm/namespace.yaml")), shellQuote(filepath.Join(restRoot, "deploy/kustomize/base/temporal-helm")), shellQuote(filepath.Join(restRoot, "temporal-helm/temporal")), shellQuote(filepath.Join(restRoot, "temporal-helm/temporal/values-kind.yaml")), temporalWebServiceHelmOverrides(), shellQuote(filepath.Join(restRoot, "scripts/setup-local.sh")))
	if err := c.runBash(root, script); err != nil {
		return PhaseResult{}, fmt.Errorf("bootstrap NICo REST dependencies: %w", err)
	}
	return PhaseResult{Phase: "rest-dependencies", Managed: true}, nil
}

func temporalWebServiceHelmOverrides() string {
	// DANTE reaches Temporal through a Kubernetes service forward, so exposing
	// the UI through the fixed NodePort in upstream values-kind.yaml is both
	// unnecessary and unsafe when NICo Core already owns that port.
	return "--set web.service.type=ClusterIP --set web.service.nodePort=null"
}

// PrepareFlow pre-applies certificates and waits for operator-managed secrets.
func (c Client) PrepareFlow(req FlowPreparationRequest) error {
	chart := strings.TrimSpace(req.ChartPath)
	if !c.remote {
		var err error
		chart, err = filepath.Abs(req.ChartPath)
		if err != nil {
			return fmt.Errorf("resolve Flow chart path: %w", err)
		}
	}
	valuesArg := ""
	if strings.TrimSpace(req.ValuesPath) != "" {
		valuesArg = " -f " + shellQuote(req.ValuesPath)
	}
	script := fmt.Sprintf(`
set -euo pipefail
helm template flow %s --namespace flow%s --set createNamespace=true --show-only templates/namespace.yaml | kubectl apply -f -
helm template flow %s --namespace flow%s --show-only templates/certificate.yaml | kubectl apply -f -
kubectl annotate namespace flow meta.helm.sh/release-name=flow meta.helm.sh/release-namespace=flow --overwrite
kubectl label namespace flow app.kubernetes.io/managed-by=Helm --overwrite
wait_for_certificate() {
  certificate="$1"
  kubectl annotate certificate/${certificate} -n flow meta.helm.sh/release-name=flow meta.helm.sh/release-namespace=flow --overwrite
  kubectl label certificate/${certificate} -n flow app.kubernetes.io/managed-by=Helm --overwrite
  if ! kubectl wait --for=condition=Ready certificate/${certificate} -n flow --timeout=120s; then
    kubectl describe certificate/${certificate} -n flow || true
    kubectl get certificaterequests.cert-manager.io -n flow -o wide || true
    kubectl describe certificaterequests.cert-manager.io -n flow || true
    return 1
  fi
}
for certificate in flow-certificate temporal-client-certs; do
  wait_for_certificate "${certificate}"
done
for secret in %s; do
  for attempt in $(seq 1 24); do
    kubectl get secret "${secret}" -n flow >/dev/null 2>&1 && break
    [ "${attempt}" -eq 24 ] && { echo "secret/${secret} not ready in flow" >&2; exit 1; }
    sleep 5
  done
done
`, shellQuote(chart), valuesArg, shellQuote(chart), valuesArg, strings.Join(flowDependencySecrets(), " "))
	if err := c.runBash(req.SourcePath, script); err != nil {
		return fmt.Errorf("prepare NICo Flow dependencies: %w", err)
	}
	return nil
}

func flowDependencySecrets() []string {
	// infra-controller 856d2e2 removed PSM and NSM from the Flow release and
	// retired their Vault tokens and database credentials. Flow's database
	// credential is the only operator-managed Secret the current chart needs.
	return []string{"flow.nico.nico-pg-cluster.credentials"}
}

// PrepareSiteAgent resolves a stable UUID, seeds its REST record, pre-applies
// the Core client certificate, and creates its Temporal namespace.
func (c Client) PrepareSiteAgent(req SiteAgentPreparationRequest) (SiteAgentPreparationResult, error) {
	siteName := strings.TrimSpace(req.SiteName)
	var err error
	if siteName == "" {
		siteName, err = readSiteName(req.PrerequisitesPath)
		if err != nil {
			return SiteAgentPreparationResult{}, err
		}
	}
	organization := strings.TrimSpace(req.Organization)
	if organization == "" {
		organization = "ncx"
	}
	if !safeSiteValue.MatchString(siteName) || !safeSiteValue.MatchString(organization) {
		return SiteAgentPreparationResult{}, fmt.Errorf("NICo site_name and organization must match [A-Za-z0-9][A-Za-z0-9._-]*")
	}
	siteUUID, err := c.resolveSiteUUID(req.SiteUUID, siteName, organization)
	if err != nil {
		return SiteAgentPreparationResult{}, err
	}
	valuesArg := ""
	if strings.TrimSpace(req.ValuesPath) != "" {
		valuesArg = " -f " + shellQuote(req.ValuesPath)
	}
	script := fmt.Sprintf(`
set -euo pipefail
primary="$(kubectl get pods -n postgres -l application=spilo -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels.spilo-role}{"\n"}{end}' | awk '$2=="master"{print $1}' | head -1)"
[ -n "${primary}" ] || { echo 'no Patroni primary found' >&2; exit 1; }
sql() { kubectl exec -n postgres "${primary}" -- su postgres -c "psql -d nico_rest -v ON_ERROR_STOP=1 -tAc \"$1\""; }
for attempt in $(seq 1 24); do
  sql 'SELECT 1 FROM site LIMIT 1;' >/dev/null 2>&1 && break
  [ "${attempt}" -eq 24 ] && { echo 'REST site table not ready' >&2; exit 1; }
  sleep 5
done
sql "INSERT INTO infrastructure_provider (id, name, display_name, org, created, updated, created_by) SELECT gen_random_uuid(), 'default', 'default', '%s', now(), now(), '%s' WHERE NOT EXISTS (SELECT 1 FROM infrastructure_provider WHERE org='%s' AND name='default' AND deleted IS NULL);" >/dev/null
sql "INSERT INTO site (id, name, display_name, org, infrastructure_provider_id, registration_token, registration_token_expiration, is_infinity_enabled, is_serial_console_enabled, status, created, updated, created_by, config) SELECT '%s', '%s', '%s', '%s', (SELECT id FROM infrastructure_provider WHERE org='%s' AND name='default' AND deleted IS NULL LIMIT 1), gen_random_uuid(), now() + interval '7 days', false, false, 'Pending', now(), now(), '%s', jsonb_build_object('native_networking', true, 'network_security_group', true, 'flow', true) WHERE NOT EXISTS (SELECT 1 FROM site WHERE id='%s');" >/dev/null
sql "INSERT INTO status_detail (id, entity_id, status, message, count, created, updated) SELECT gen_random_uuid(), '%s', 'Pending', 'received site creation request, pending pairing', 1, now(), now() WHERE NOT EXISTS (SELECT 1 FROM status_detail WHERE entity_id='%s');" >/dev/null
prior="$(kubectl get configmap nico-rest-site-agent-config -n nico-rest -o jsonpath='{.data.CLUSTER_ID}' 2>/dev/null || true)"
if kubectl get secret site-registration -n nico-rest >/dev/null 2>&1 && [ -n "${prior}" ] && [ "${prior}" != %s ]; then
  kubectl delete secret site-registration -n nico-rest
fi
helm template nico-rest-site-agent %s --namespace nico-rest%s --set envConfig.CLUSTER_ID=%s --show-only templates/certificate.yaml | kubectl apply -f -
kubectl annotate certificate/core-grpc-client-site-agent-certs -n nico-rest meta.helm.sh/release-name=nico-rest-site-agent meta.helm.sh/release-namespace=nico-rest --overwrite
kubectl label certificate/core-grpc-client-site-agent-certs -n nico-rest app.kubernetes.io/managed-by=Helm --overwrite
kubectl wait --for=condition=Ready certificate/core-grpc-client-site-agent-certs -n nico-rest --timeout=120s
output="$(kubectl exec -n temporal deploy/temporal-admintools -- temporal operator namespace create -n %s --retention 72h --address "temporal-frontend.temporal.svc.cluster.local.:7233" --tls-cert-path /var/secrets/temporal/certs/server-interservice/tls.crt --tls-key-path /var/secrets/temporal/certs/server-interservice/tls.key --tls-ca-path /var/secrets/temporal/certs/server-interservice/ca.crt --tls-server-name interservice.server.temporal.local 2>&1)" || {
  printf '%%s' "${output}" | grep -qi 'already exists' || { printf '%%s\n' "${output}" >&2; exit 1; }
}
`, organization, siteUUID, organization, siteUUID, siteName, siteName, organization, organization, siteUUID, siteUUID, siteUUID, siteUUID, shellQuote(siteUUID), shellQuote(req.ChartPath), valuesArg, shellQuote(siteUUID), shellQuote(siteUUID))
	if err := c.runBash(req.SourcePath, script); err != nil {
		return SiteAgentPreparationResult{}, fmt.Errorf("prepare NICo site-agent dependencies: %w", err)
	}
	return SiteAgentPreparationResult{SiteUUID: siteUUID}, nil
}

// DeployREST installs REST with the operator-generated database credentials in
// a mode-0600 temporary values file so credentials never enter process args.
func (c Client) DeployREST(req RESTRequest) (PhaseResult, error) {
	if c.remote {
		return c.deployRESTRemote(req)
	}
	username, err := c.readSecretKey("nico-rest", "nico-rest-pg-creds", "username")
	if err != nil {
		return PhaseResult{}, err
	}
	password, err := c.readSecretKey("nico-rest", "nico-rest-pg-creds", "password")
	if err != nil {
		return PhaseResult{}, err
	}
	fileValues := map[string]any{}
	if req.ValuesPath != "" {
		content, readErr := os.ReadFile(req.ValuesPath)
		if readErr != nil {
			return PhaseResult{}, fmt.Errorf("read NICo REST values: %w", readErr)
		}
		if err := yaml.Unmarshal(content, &fileValues); err != nil {
			return PhaseResult{}, fmt.Errorf("parse NICo REST values: %w", err)
		}
	}
	values := mergeChartValues(req.DefaultValues, fileValues, req.Values)
	setNestedValue(values, "nico-rest-common.secrets.dbCreds.username", username)
	setNestedValue(values, "nico-rest-common.secrets.dbCreds.password", password)
	setNestedValue(values, "nico-rest-workflow.secrets.dbCreds", "db-creds")
	setNestedValue(values, "nico-rest-workflow.config.db.name", "nico_rest")
	setNestedValue(values, "nico-rest-workflow.config.db.user", "nico-rest.nico")
	forceRESTServiceDNS(values)
	temp, err := os.CreateTemp("", "dante-nico-rest-values-*.yaml")
	if err != nil {
		return PhaseResult{}, err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return PhaseResult{}, err
	}
	encoder := yaml.NewEncoder(temp)
	if err := encoder.Encode(values); err != nil {
		temp.Close()
		return PhaseResult{}, err
	}
	if err := temp.Close(); err != nil {
		return PhaseResult{}, err
	}
	chartReq := req.ChartRequest
	originalValuesPath := chartReq.ValuesPath
	chartReq.DefaultValues = nil
	chartReq.ValuesPath = tempPath
	chartReq.Values = nil
	result, err := c.DeployChart(chartReq)
	result.ValuesPath = originalValuesPath
	return result, err
}

// DeployFlow installs Flow with absolute Kubernetes service DNS names.
func (c Client) DeployFlow(req FlowRequest) (PhaseResult, error) {
	chartReq := req.ChartRequest
	chartReq.Values = cloneValues(req.Values)
	forceFlowServiceDNS(chartReq.Values)
	return c.DeployChart(chartReq)
}

// DeploySiteAgent installs the site-agent with absolute Kubernetes service DNS names.
func (c Client) DeploySiteAgent(req ChartRequest) (PhaseResult, error) {
	return c.DeploySiteAgentAt(req, "")
}

// DeploySiteAgentAt keeps a separately registered site attached to its own
// Core endpoint instead of applying the single-site lab default.
func (c Client) DeploySiteAgentAt(req ChartRequest, coreAddress string) (PhaseResult, error) {
	req.Values = cloneValues(req.Values)
	forceSiteAgentServiceDNS(req.Values)
	if err := setSiteAgentCoreAddress(req.Values, coreAddress); err != nil {
		return PhaseResult{}, err
	}
	return c.DeployChart(req)
}

func cloneValues(values map[string]any) map[string]any {
	cloned := make(map[string]any, len(values)+1)
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func (c Client) readSecretKey(namespace, name, key string) (string, error) {
	if dante_exec.DefaultExecMode == "dry-run" {
		return "DRY_RUN_REDACTED", nil
	}
	k, err := kubectl.NewClient(kubectl.WithConfigPath(c.kubeconfigPath))
	if err != nil {
		return "", err
	}
	out, stderr, err := k.Exec("get", "secret", name, "-n", namespace, "-o", "jsonpath={.data."+key+"}")
	if err != nil {
		return "", fmt.Errorf("read secret/%s[%s]: %s: %w", name, key, strings.TrimSpace(string(stderr)), err)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil {
		return "", fmt.Errorf("decode secret/%s[%s]: %w", name, key, err)
	}
	return string(decoded), nil
}

func (c Client) resolveSiteUUID(configured, siteName, organization string) (string, error) {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		if !uuidValue.MatchString(configured) {
			return "", fmt.Errorf("site_uuid is not a valid UUID: %s", configured)
		}
		return configured, nil
	}
	if dante_exec.DefaultExecMode == "dry-run" {
		return "00000000-0000-4000-8000-000000000001", nil
	}
	if c.remote {
		query := fmt.Sprintf(`
prior="$(kubectl get configmap nico-rest-site-agent-config -n nico-rest -o jsonpath='{.data.CLUSTER_ID}' 2>/dev/null || true)"
if [ -n "${prior}" ]; then
  printf '%%s\n' "${prior}"
  exit 0
fi
primary="$(kubectl get pods -n postgres -l application=spilo -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels.spilo-role}{"\n"}{end}' 2>/dev/null | awk '$2=="master"{print $1}' | head -1 || true)"
[ -n "${primary}" ] || exit 0
kubectl exec -n postgres "${primary}" -- su postgres -c "psql -d nico_rest -tAc \"SELECT id FROM site WHERE name='%s' AND org='%s' AND deleted IS NULL LIMIT 1;\"" 2>/dev/null
`, siteName, organization)
		existing, err := c.runBashOutput("", query)
		if err != nil {
			return "", fmt.Errorf("look up existing NICo site UUID on remote host: %w", err)
		}
		existing = strings.TrimSpace(existing)
		if existing != "" {
			if !uuidValue.MatchString(existing) {
				return "", fmt.Errorf("existing remote NICo site ID is not a UUID: %s", existing)
			}
			return existing, nil
		}
		bytes := make([]byte, 16)
		if _, err := rand.Read(bytes); err != nil {
			return "", fmt.Errorf("generate site UUID: %w", err)
		}
		bytes[6] = (bytes[6] & 0x0f) | 0x40
		bytes[8] = (bytes[8] & 0x3f) | 0x80
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16]), nil
	}
	k, err := kubectl.NewClient(kubectl.WithConfigPath(c.kubeconfigPath))
	if err != nil {
		return "", err
	}
	out, _, _ := k.Exec("get", "configmap", "nico-rest-site-agent-config", "-n", "nico-rest", "-o", "jsonpath={.data.CLUSTER_ID}")
	prior := strings.TrimSpace(string(out))
	if prior != "" {
		if !uuidValue.MatchString(prior) {
			return "", fmt.Errorf("existing site-agent CLUSTER_ID is not a UUID: %s", prior)
		}
		return prior, nil
	}
	query := fmt.Sprintf(`
set -euo pipefail
primary="$(kubectl get pods -n postgres -l application=spilo -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels.spilo-role}{"\n"}{end}' 2>/dev/null | awk '$2=="master"{print $1}' | head -1 || true)"
[ -n "${primary}" ] || exit 0
kubectl exec -n postgres "${primary}" -- su postgres -c "psql -d nico_rest -tAc \"SELECT id FROM site WHERE name='%s' AND org='%s' AND deleted IS NULL LIMIT 1;\"" 2>/dev/null
`, siteName, organization)
	existing, err := c.runBashOutput("", query)
	if err != nil {
		return "", fmt.Errorf("look up existing NICo site UUID: %w", err)
	}
	existing = strings.TrimSpace(existing)
	if existing != "" {
		if !uuidValue.MatchString(existing) {
			return "", fmt.Errorf("existing REST site ID is not a UUID: %s", existing)
		}
		return existing, nil
	}
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate site UUID: %w", err)
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16]), nil
}

func (c Client) runBashOutput(directory, script string) (string, error) {
	return c.runBashOutputWithEnv(directory, script, nil)
}

func (c Client) runBashOutputWithEnv(directory, script string, env map[string]string) (string, error) {
	if c.remote {
		return c.remoteScript(c.withRemoteKubeconfig(remoteWorkingDirectory(directory)+script), env)
	}
	script, env, err := c.wrapChartScript(script, env)
	if err != nil {
		return "", err
	}
	cmd := dante_exec.Command("bash", "-c", script)
	cmd.Dir = directory
	cmd.Env = filteredEnvironment(false)
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if c.kubeconfigPath != "" {
		cmd.Env = append(cmd.Env, "KUBECONFIG="+c.kubeconfigPath)
	}
	stdout := bytes.NewBuffer(nil)
	stderr := bytes.NewBuffer(nil)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w", strings.TrimSpace(stderr.String()), err)
	}
	return stdout.String(), nil
}

func readSiteName(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read NICo prerequisites values for siteName: %w", err)
	}
	values := struct {
		SiteName string `yaml:"siteName"`
	}{}
	if err := yaml.Unmarshal(content, &values); err != nil {
		return "", fmt.Errorf("parse NICo prerequisites values: %w", err)
	}
	if strings.TrimSpace(values.SiteName) == "" {
		return "", fmt.Errorf("site_name is required because siteName is empty in %s", path)
	}
	return strings.TrimSpace(values.SiteName), nil
}

func resolveRESTSource(sourcePath string) (string, string, error) {
	root, err := filepath.Abs(strings.TrimSpace(sourcePath))
	if err != nil {
		return "", "", err
	}
	restRoot := filepath.Join(root, "rest-api")
	for _, path := range []string{filepath.Join(restRoot, "scripts/gen-site-ca.sh"), filepath.Join(restRoot, "temporal-helm/temporal/Chart.yaml")} {
		if _, err := os.Stat(path); err != nil {
			return "", "", fmt.Errorf("NICo REST bootstrap asset not found: %s", path)
		}
	}
	return root, restRoot, nil
}

func (c Client) runBash(directory, script string) error {
	return c.runBashWithEnv(directory, script, nil)
}

func (c Client) runBashWithEnv(directory, script string, env map[string]string) error {
	if c.remote {
		_, err := c.remoteScript(c.withRemoteKubeconfig(remoteWorkingDirectory(directory)+script), env)
		return err
	}
	var err error
	script, env, err = c.wrapChartScript(script, env)
	if err != nil {
		return err
	}
	cmd := dante_exec.Command("bash", "-c", script)
	cmd.Dir = directory
	cmd.Env = filteredEnvironment(false)
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if c.kubeconfigPath != "" {
		cmd.Env = append(cmd.Env, "KUBECONFIG="+c.kubeconfigPath)
	}
	sort.Strings(cmd.Env)
	cmd.Stdout = log.StdoutStream()
	cmd.Stderr = log.StderrStream()
	return cmd.Run()
}

func remoteWorkingDirectory(directory string) string {
	if strings.TrimSpace(directory) == "" {
		return ""
	}
	return "cd " + shellQuote(directory) + "\n"
}

func filteredEnvironment(includeInstaller bool) []string {
	allowed := map[string]bool{
		"HOME": true, "LANG": true, "LC_ALL": true, "PATH": true, "TMPDIR": true,
	}
	result := make([]string, 0, len(allowed)+8)
	for _, entry := range os.Environ() {
		key, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		installerKey := strings.HasPrefix(key, "NICO_") || strings.HasPrefix(key, "REGISTRY_PULL_") || key == "PREFLIGHT_CHECK_IMAGE" || key == "CERT_MANAGER_NS" || key == "VAULT_NS"
		if !allowed[key] && !(includeInstaller && installerKey) {
			continue
		}
		if dante_exec.DefaultExecMode == "dry-run" && isSensitiveEnvironmentKey(key) {
			value = "DRY_RUN_REDACTED"
		}
		result = append(result, key+"="+value)
	}
	sort.Strings(result)
	return result
}

func isSensitiveEnvironmentKey(key string) bool {
	upper := strings.ToUpper(key)
	return strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "TOKEN") || strings.HasSuffix(upper, "_KEY") || upper == "DANTE_CHART_SOURCE_KEYS"
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func setNestedValue(values map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	cursor := values
	for _, part := range parts[:len(parts)-1] {
		next, ok := cursor[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			cursor[part] = next
		}
		cursor = next
	}
	cursor[parts[len(parts)-1]] = value
}

func mergeChartValues(defaultValues, fileValues, inlineValues map[string]any) map[string]any {
	values := expandDottedValues(defaultValues)
	mergeNestedValues(values, fileValues)
	for key, value := range inlineValues {
		setNestedValue(values, key, value)
	}
	return values
}

func mergeNestedValues(values, overrides map[string]any) {
	for key, value := range overrides {
		nested, nestedOK := value.(map[string]any)
		if !nestedOK {
			values[key] = value
			continue
		}
		current, currentOK := values[key].(map[string]any)
		if !currentOK {
			current = map[string]any{}
			values[key] = current
		}
		mergeNestedValues(current, nested)
	}
}
