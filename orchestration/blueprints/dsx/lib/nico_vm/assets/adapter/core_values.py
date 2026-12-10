#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Configure modeled DPF hardware through NICo-owned TOML values."""
import ipaddress
import json
from pathlib import Path
import re
import sys
import textwrap
try:
    import tomllib
except ModuleNotFoundError:  # Python 3.10 (Ubuntu 22.04): python3-tomli
    import tomli as tomllib
import yaml


def toml_value(value):
    if isinstance(value, dict):
        return "{ " + ", ".join(key + " = " + toml_value(item) for key,item in value.items()) + " }"
    if isinstance(value, list):
        return "[" + ", ".join(toml_value(item) for item in value) + "]"
    return json.dumps(value)


def set_values(site, tables):
    tomllib.loads(site)
    lines = site.splitlines()
    for table,values in tables.items():
        if table:
            matches = [i for i,line in enumerate(lines) if re.fullmatch(r'\s*\['+re.escape(table)+r'\]\s*(?:#.*)?',line)]
            if not matches:
                lines.extend(["", "["+table+"]"])
                matches = [len(lines)-1]
            if len(matches) != 1:
                raise ValueError("ambiguous Core table: "+table)
            start = matches[0]+1
        else:
            start = 0
        end = next((i for i in range(start,len(lines)) if re.match(r'\s*\[',lines[i])),len(lines))
        for key,value in values.items():
            matches = [i for i in range(start,end) if re.match(r'\s*'+re.escape(key)+r'\s*=',lines[i])]
            if len(matches)>1:
                raise ValueError("ambiguous Core option: "+table+"."+key)
            if value is None:
                if matches:
                    lines.pop(matches[0]); end -= 1
            else:
                rendered = key+" = "+toml_value(value)
                if matches:
                    lines[matches[0]] = rendered
                else:
                    lines.insert(end,rendered); end += 1
    result = "\n".join(lines)+"\n"
    tomllib.loads(result)
    return result


def site_ntp_servers(values):
    # NICo sets these servers on every BMC before it compares the BMC clock
    # with its own. Use the NTP Service addresses DHCP already advertises.
    configured = values['nico-dhcp']['config']['kea'].get('hookParameters', {}).get('ntpServer')
    servers = [str(ipaddress.IPv4Address(item.strip())) for item in str(configured or '').split(',') if item.strip()]
    if not servers:
        raise ValueError('NICo DHCP values are missing kea.hookParameters.ntpServer')
    return servers


def modeled_site(site, config, top_digest, ntp_servers=()):
    current = tomllib.loads(site)
    if current.get("dpf",{}).get("enabled") is not True or current.get("allow_insecure_discovery") is not False:
        raise ValueError("prepare-nico-lab-config must enable DPF secure discovery before preparing modeled DPUs")
    for name,prefix in [("admin","192.168.49.0/24"),("oob","192.168.50.0/24")]:
        if current.get("networks",{}).get(name,{}).get("prefix") != prefix:
            raise ValueError("modeled DPF requires networks."+name+".prefix = "+prefix+" before Core initializes its database")
    if not re.fullmatch('[0-9a-f]{64}',top_digest):
        raise ValueError("invalid published DPU image hash")
    _,repository = config["registry"].split("/",1)
    tables = {
        "":{"tpm_required":False,"allow_insecure_discovery":False,"dhcp_servers":["192.168.49.200"]},
        "fnn":{"use_vpc_vrf_loopback":True},
        "vmaas_config.bridging":{"hbn_bridge":"br-hbn"},
        "dpf":{"enabled":True,"docker_image_pull_secret":None},
        "dpf.dpu_agent_bootstrap_ca":{"source":"mounted","object_kind":"secret","name":"nico-local-site-root","key":"ca.crt"},
        "dpf.deployments.bf3":{
            "bfb_url":"http://nico-pxe-external.nico-system.svc.cluster.local:8080/public/blobs/internal/dpu-image/layers/"+top_digest+"/disk.bfb",
            "flavor_name":"carbide-dpu-flavor","deployment_name":"nico-deployment-v2","node_label_key":"carbide.nvidia.com/controlled.node.v2"},
        "dpf.services.doca_hbn":{
            "helm_repo_url":"https://helm.ngc.nvidia.com/nvidia/doca","helm_chart":"doca-hbn","helm_version":"3.4.0",
            "docker_repo_url":"nvcr.io/nvidia/doca/doca_hbn","docker_image_tag":"3.4.0-doca3.4.0"},
        "dpf.services.doca_hbn.extra_helm_values.resources":{"memory":"6Gi"},
        "dpf.services.doca_hbn.extra_helm_values.configuration.user":{"create":True,"username":"carbide"},
        "dpf.services.doca_hbn.extra_helm_values.configuration.user.password":{"secretName":"hbn-user-password","secretKey":"password"},
        "dpf.services.dpu_agent.extra_helm_values":{"certsDir":"/opt/forge"},
        "dpf.services.dpu_agent.extra_helm_values.hbn":{"nvue_credentials_secret_name":"hbn-user-password","nvue_password_key":"password"},
        "dpf.services.fmds.extra_helm_values":{"compatibilityRestAddress":"0.0.0.0:7777"},
        "dpf.services.fmds.extra_helm_values.podSecurityContext":{"runAsUser":0,"runAsGroup":0},
        "dpf.services.otel.extra_helm_values.transceiverExporter.image":{"repository":"192.168.50.250:32000/"+repository+"/transceiver-exporter","tag":config.get("service_image_tag") or config["image_tag"]},
    }
    if ntp_servers:
        tables[""]["ntp_servers"] = list(ntp_servers)
    # DPF fetches raw OCI tags while Argo CD requires SemVer. Both must use
    # the same metadata-free tag; silently encoding + as _ breaks Argo CD.
    for service,chart,image in [("dpu_agent","nico-dpu-agent","forge-dpu-agent"),("dhcp_server","nico-dhcp-server","forge-dhcp-server"),("fmds","nico-fmds","carbide-fmds"),("otel","nico-otelcol","otelcol-contrib")]:
        version = config.get("service_chart_versions", {}).get(chart, config["chart_version"])
        if "+" in version or "_" in version:
            raise ValueError("DPF service chart " + chart + " requires a metadata-free SemVer OCI tag; copy the published digest to a compatible tag with pull-dsx-artifacts and select it in chart_registry")
        tables["dpf.services."+service] = {
            "helm_repo_url":"oci://192.168.49.250:32443/"+repository, "helm_chart":chart,"helm_version":version,
            "docker_repo_url":"192.168.50.250:32000/"+repository+"/"+image,"docker_image_tag":config.get("service_image_tag") or config["image_tag"]}
    for component in ["docaHbn","hbnInit","hbnSidecar"]:
        tables["dpf.services.doca_hbn.extra_helm_values."+component] = {"imagePullPolicy":"IfNotPresent"}
    for vf in [None,*range(14)]:
        name = "pf0hpf" if vf is None else "pf0vf"+str(vf)
        identity = {"controller_id":0,"pf_id":0}
        if vf is not None:
            identity["vf_id"] = vf
        tables["vmaas_config.bridging.host_representor_intercept_bridging."+name] = {
            "bridge":"br-vpc" if vf is None else "br-vf"+str(vf),"patch_port":"phost" if vf is None else "pvf"+str(vf),"dpf_interface":identity}
    # Match the lab's routed fabric; locate the typed resource table by its
    # current DANTE-generated allocator range instead of assuming a table name.
    def walk(value, prefix=""):
        if not isinstance(value,dict):
            return
        if value.get("ranges") == [{"start":"10.255.248.1","end":"10.255.248.254"}]:
            tables.setdefault(prefix,{})["ranges"] = [{"start":"10.120.0.240","end":"10.120.0.249"}]
        if "site_fabric_prefixes" in value:
            tables.setdefault(prefix,{})["site_fabric_prefixes"] = ["10.123.0.0/24"]
        for key,item in value.items():
            walk(item, prefix+"."+key if prefix else key)
    walk(current)
    return set_values(site,tables)


def update(runtime, mode="update"):
    config_path = runtime/"deployment-config.json"
    if not config_path.exists():
        config_path = runtime/"config.json"
    config = json.loads(config_path.read_text())
    path = Path(config["source_path"])/"helm-prereqs/values/nico-core.yaml"
    text = path.read_text()
    lines = text.splitlines(keepends=True)
    markers = [i for i,line in enumerate(lines) if re.fullmatch(r'\s*nicoApiSiteConfig:\s*\|[-+]?\s*',line)]
    if len(markers)!=1:
        raise ValueError("expected one Core nicoApiSiteConfig YAML literal block")
    marker = markers[0]
    indent = len(lines[marker])-len(lines[marker].lstrip())
    end = next((i for i in range(marker+1,len(lines)) if lines[i].strip() and len(lines[i])-len(lines[i].lstrip()) <= indent),len(lines))
    site = textwrap.dedent(''.join(lines[marker+1:end]))
    digest = "0"*64 if mode == "check" else (runtime/"install-images/dpu/top-hash").read_text().strip().removeprefix("sha256:")
    updated = modeled_site(site,config,digest,site_ntp_servers(yaml.safe_load(text)))
    backup = runtime/"backups/nico-core-values.yaml"
    if mode != "check" and not backup.exists():
        backup.write_text(text)
    lines[marker+1:end] = [(' '*(indent+2)+line+'\n') if line else '\n' for line in updated.splitlines()]
    # OOB leases must advertise a resolver on the OOB wire. The relay supplies
    # the matching admin address to host leases. Keep the rest of the YAML intact.
    rendered = ''.join(lines)
    values = yaml.safe_load(rendered)
    kea = values['nico-dhcp']['config']['kea'].get('hookParameters', {})
    if 'nameservers' not in kea:
        raise ValueError('NICo DHCP values are missing kea.hookParameters.nameservers')
    matches = list(re.finditer(r'(?m)^(\s*nameservers:\s*).+$',rendered))
    if len(matches)!=1:
        raise ValueError('ambiguous NICo DHCP nameserver setting')
    rendered = re.sub(r'(?m)^(\s*nameservers:\s*).+$',r'\g<1>"192.168.50.206"',rendered)
    if mode != "check":
        path.write_text(rendered)


if __name__ == '__main__':
    update(Path(sys.argv[1]),sys.argv[2] if len(sys.argv)>2 else "update")
