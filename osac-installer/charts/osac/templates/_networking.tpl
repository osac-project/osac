{{/*
Networking helpers (unified networking design). values.schema.json checks each
field; osac.networking.validate checks the cross-field rules.
*/}}

{{/* Enabled services that shape the address plan (MaaS adds nothing). */}}
{{- define "osac.networking.enabledServices" -}}
{{- $s := .Values.global.services -}}
{{- toJson (dict "vmaas" $s.vmaas.enabled "bmaas" $s.bmaas.enabled "caas" $s.caas.enabled) -}}
{{- end -}}

{{/*
Prefix limit of a plan: 28 - log2(1/g), where g is the largest power of two at
most 1 that divides every non-zero share. Shares are multiples of 1/16, so the
limit is 24 + log2 of the largest of 16, 8, 4, 2, 1 that divides every non-zero
share counted in sixteenths.
*/}}
{{- define "osac.networking.prefixLimit" -}}
{{- $sixteenths := list -}}
{{- range $share := list .overlay .fabric .lbVip -}}
  {{- $n := mulf $share 16 | int -}}
  {{- if gt $n 0 }}{{ $sixteenths = append $sixteenths $n }}{{ end -}}
{{- end -}}
{{- $limit := 24 -}}
{{- range $exp, $m := list 1 2 4 8 16 -}}
  {{- $divides := true -}}
  {{- range $sixteenths }}{{ if ne (mod . $m) 0 }}{{ $divides = false }}{{ end }}{{ end -}}
  {{- if $divides }}{{ $limit = add 24 $exp }}{{ end -}}
{{- end -}}
{{- $limit -}}
{{- end -}}

{{/*
Parse an IPv4 CIDR string. Returns JSON {address, prefix, canonical}: the
address as an integer, the prefix length, and whether the host bits are zero.
*/}}
{{- define "osac.networking.parseCidr" -}}
{{- $parts := splitList "/" . -}}
{{- $octets := splitList "." (first $parts) -}}
{{- $address := 0 -}}
{{- range $octets }}{{ $address = add (mul $address 256) (atoi .) }}{{ end -}}
{{- $prefix := atoi (last $parts) -}}
{{- $size := 1 -}}
{{- range until (sub 32 $prefix | int) }}{{ $size = mul $size 2 }}{{ end -}}
{{- toJson (dict "address" $address "prefix" $prefix "size" $size "canonical" (eq (mod $address $size) 0)) -}}
{{- end -}}

{{/* Fail the render when the networking values break a cross-field rule. */}}
{{- define "osac.networking.validate" -}}
{{- $networking := .Values.global.networking -}}
{{- $services := include "osac.networking.enabledServices" . | fromJson -}}
{{- $nc := $networking.networkClass | default dict -}}
{{- /* The Kubernetes-only profile is derived, never typed: an empty Fabric
Manager with k8sManager k8s_only is the only selector (design IC-1). */}}
{{- $standalone := and (not $networking.fabricManager) (eq ($networking.k8sManager | default "") "k8s_only") -}}
{{- if not $networking.fabricManager -}}
  {{- if not $standalone -}}
    {{- fail "global.networking.fabricManager is required unless the installation is Kubernetes-only: set it to the name in the Fabric Manager registration, or set global.networking.k8sManager: k8s_only with an empty global.networking.fabricManager" -}}
  {{- end -}}
{{- else if eq ($networking.k8sManager | default "") "k8s_only" -}}
  {{- fail "global.networking.k8sManager: k8s_only is the Kubernetes-only profile and requires an empty global.networking.fabricManager" -}}
{{- end -}}
{{- if $standalone -}}
  {{- if not $networking.provisioningEnabled -}}
    {{- fail "the Kubernetes-only profile requires global.networking.provisioningEnabled=true" -}}
  {{- end -}}
  {{- if $services.bmaas -}}
    {{- fail "the Kubernetes-only profile does not support BMaaS: set global.services.bmaas.enabled=false" -}}
  {{- end -}}
  {{- if $services.caas -}}
    {{- fail "the Kubernetes-only profile does not support CaaS: set global.services.caas.enabled=false" -}}
  {{- end -}}
{{- else if $networking.kubernetesOnly -}}
  {{- fail "global.networking.kubernetesOnly applies only to the Kubernetes-only profile: set an empty global.networking.fabricManager with global.networking.k8sManager: k8s_only" -}}
{{- end -}}
{{- if and $services.vmaas (not $networking.k8sManager) -}}
  {{- fail "global.networking.k8sManager is required when VMaaS is enabled (set cudn_evpn)" -}}
{{- end -}}
{{- if and $networking.provisioningEnabled (not .Values.aap.instanceGroups.networkFulfillment.enabled) -}}
  {{- fail "global.networking.provisioningEnabled requires aap.instanceGroups.networkFulfillment.enabled=true" -}}
{{- end -}}

{{- $planPath := "global.networking.networkClass.addressPlan" -}}
{{- if $nc.addressPlan -}}
  {{- $set := 0 -}}
  {{- range $share := list "overlay" "fabric" "lbVip" }}{{ if hasKey $nc.addressPlan $share }}{{ $set = add1 $set }}{{ end }}{{ end -}}
  {{- if ne $set 3 -}}
    {{- fail (printf "%s must set overlay, fabric, and lbVip together" $planPath) -}}
  {{- end -}}
{{- end -}}
{{- /* Only the fulfillment service consumes the plan, and its chart owns the
derivation: without it there is no plan to check. */}}
{{- $plan := dict -}}
{{- if .Values.service.enabled -}}
{{- $plan = include "fulfillment-service.addressPlan" . | fromJson -}}
{{- $sum := 0.0 -}}
{{- range $share := list "overlay" "fabric" "lbVip" -}}
  {{- $v := index $plan $share -}}
  {{- $sixteenths := mulf $v 16 -}}
  {{- if or (ne $v $v) (lt $v 0.0) (gt $v 1.0) (ne $sixteenths (floor $sixteenths)) -}}
    {{- fail (printf "%s.%s must be a multiple of 0.0625 from 0 to 1 (got %v)" $planPath $share $v) -}}
  {{- end -}}
  {{- $sum = addf $sum $v -}}
{{- end -}}
{{- if ne $sum 1.0 -}}
  {{- fail (printf "%s shares must sum to exactly 1 (got %v)" $planPath $sum) -}}
{{- end -}}
{{- if ne (gt (float64 $plan.overlay) 0.0) (not (empty $networking.k8sManager)) -}}
  {{- fail (printf "%s.overlay must be greater than 0 exactly when global.networking.k8sManager is set" $planPath) -}}
{{- end -}}
{{- if and (or $services.bmaas $services.caas) (eq (float64 $plan.fabric) 0.0) -}}
  {{- fail (printf "%s.fabric must be greater than 0 when BMaaS or CaaS is enabled" $planPath) -}}
{{- end -}}
{{- if and $services.caas (eq (float64 $plan.lbVip) 0.0) -}}
  {{- fail (printf "%s.lbVip must be greater than 0 when CaaS is enabled" $planPath) -}}
{{- end -}}
{{- end -}}

{{- $defaultsPath := "global.networking.networkClass.defaults" -}}
{{- $defaults := $nc.defaults -}}
{{- $cidrs := dict -}}
{{- range $field := list "virtualNetworkIPv4CIDR" "subnetIPv4CIDR" -}}
  {{- $value := index $defaults $field -}}
  {{- $cidr := include "osac.networking.parseCidr" $value | fromJson -}}
  {{- if not $cidr.canonical -}}
    {{- /* The value stays out of the message: the render error reaches the
    terminal and CI logs, and the CIDR is customer infrastructure data. */}}
    {{- fail (printf "%s.%s must be a canonical IPv4 CIDR (host bits must be zero)" $defaultsPath $field) -}}
  {{- end -}}
  {{- $_ := set $cidrs $field $cidr -}}
{{- end -}}
{{- $vn := $cidrs.virtualNetworkIPv4CIDR -}}
{{- $subnet := $cidrs.subnetIPv4CIDR -}}
{{- $subnetStart := int64 $subnet.address -}}
{{- if or (lt (int $subnet.prefix) (int $vn.prefix)) (ne (sub $subnetStart (mod $subnetStart (int64 $vn.size))) (int64 $vn.address)) -}}
  {{- fail (printf "%s.subnetIPv4CIDR must be inside virtualNetworkIPv4CIDR" $defaultsPath) -}}
{{- end -}}
{{- if $plan -}}
{{- $limit := include "osac.networking.prefixLimit" $plan | int -}}
{{- if gt (int $subnet.prefix) $limit -}}
  {{- fail (printf "%s.subnetIPv4CIDR prefix /%d is longer than the address plan's prefix limit /%d" $defaultsPath (int $subnet.prefix) $limit) -}}
{{- end -}}
{{- end -}}
{{- $defaultVnStart := int64 $vn.address -}}
{{- $defaultVnEnd := sub (add $defaultVnStart (int64 $vn.size)) 1 -}}
{{- range $i, $excluded := ($networking.excludedIpv4Cidrs | default list) -}}
  {{- $other := include "osac.networking.parseCidr" $excluded | fromJson -}}
  {{- $otherStart := int64 $other.address -}}
  {{- $otherEnd := sub (add $otherStart (int64 $other.size)) 1 -}}
  {{- if and (le $defaultVnStart $otherEnd) (le $otherStart $defaultVnEnd) -}}
    {{- fail (printf "global.networking.excludedIpv4Cidrs[%d] overlaps %s.virtualNetworkIPv4CIDR" $i $defaultsPath) -}}
  {{- end -}}
{{- end -}}
{{- $agentlessPath := "global.networking.agentlessNet.transitPoolCidr" -}}
{{- $agentless := $networking.agentlessNet | default dict -}}
{{- if eq ($networking.fabricManager | default "") "agentless_net" -}}
  {{- if and $networking.provisioningEnabled (not $agentless.transitPoolCidr) -}}
    {{- fail (printf "%s is required when global.networking.fabricManager is agentless_net and provisioningEnabled is true" $agentlessPath) -}}
  {{- end -}}
  {{- with $agentless.transitPoolCidr -}}
    {{- $pool := include "osac.networking.parseCidr" . | fromJson -}}
    {{- if not $pool.canonical -}}
      {{- fail (printf "%s must be a canonical IPv4 CIDR (host bits must be zero)" $agentlessPath) -}}
    {{- end -}}
    {{- if gt (int $pool.prefix) 19 -}}
      {{- fail (printf "%s must be /19 or shorter: it needs two addresses for each of the 4094 AgentlessNet VLANs" $agentlessPath) -}}
    {{- end -}}
    {{- $poolStart := int64 $pool.address -}}
    {{- $poolEnd := sub (add $poolStart (int64 $pool.size)) 1 -}}
    {{- $vnStart := int64 $vn.address -}}
    {{- $vnEnd := sub (add $vnStart (int64 $vn.size)) 1 -}}
    {{- if and (le $poolStart $vnEnd) (le $vnStart $poolEnd) -}}
      {{- fail (printf "%s overlaps the tenant address plan in %s.virtualNetworkIPv4CIDR" $agentlessPath $defaultsPath) -}}
    {{- end -}}
    {{- range $excluded := ($networking.excludedIpv4Cidrs | default list) -}}
      {{- $other := include "osac.networking.parseCidr" $excluded | fromJson -}}
      {{- $otherStart := int64 $other.address -}}
      {{- $otherEnd := sub (add $otherStart (int64 $other.size)) 1 -}}
      {{- if and (le $poolStart $otherEnd) (le $otherStart $poolEnd) -}}
        {{- fail (printf "%s overlaps an entry of global.networking.excludedIpv4Cidrs" $agentlessPath) -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- else if $agentless.transitPoolCidr -}}
  {{- fail (printf "%s applies only when global.networking.fabricManager is agentless_net" $agentlessPath) -}}
{{- end -}}
{{- $networkInstanceGroup := (((.Values.aap | default dict).instanceGroups | default dict).networkFulfillment | default dict) -}}
{{- range $map := list "config" "secret" -}}
  {{- if hasKey ((index $networkInstanceGroup $map) | default dict) "AGENTLESS_NET_TRANSIT_POOL" -}}
    {{- fail (printf "AGENTLESS_NET_TRANSIT_POOL must not be set through aap.instanceGroups.networkFulfillment.%s; use global.networking.agentlessNet.transitPoolCidr" $map) -}}
  {{- end -}}
{{- end -}}
{{- range $direction := list "ingressRules" "egressRules" -}}
  {{- range $i, $rule := (index $defaults $direction | default list) -}}
    {{- if and (hasKey $rule "portFrom") (hasKey $rule "portTo") (gt (int $rule.portFrom) (int $rule.portTo)) -}}
      {{- fail (printf "%s.%s[%d]: portFrom (%v) must be <= portTo (%v)" $defaultsPath $direction $i $rule.portFrom $rule.portTo) -}}
    {{- end -}}
    {{- $ruleCidr := include "osac.networking.parseCidr" $rule.ipv4Cidr | fromJson -}}
    {{- if not $ruleCidr.canonical -}}
      {{- fail (printf "%s.%s[%d].ipv4Cidr must be a canonical IPv4 CIDR (host bits must be zero)" $defaultsPath $direction $i) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- if and $networking.k8sManager $networking.securityGroupICMP -}}
  {{- fail (printf "global.networking.securityGroupICMP cannot be true with k8sManager %s, which does not declare the security_group_icmp capability" $networking.k8sManager) -}}
{{- end -}}
{{- /* The fulfillment chart owns the ICMP derivation and creates the default SecurityGroups. */}}
{{- if and .Values.service.enabled $networking.provisioningEnabled (ne (include "fulfillment-service.securityGroupICMP" .) "true") -}}
  {{- $reason := "; set global.networking.securityGroupICMP: true if the registration of the Fabric Manager declares it, or use PROTOCOL_ALL" -}}
  {{- if $networking.k8sManager -}}
    {{- $reason = printf ", which %s does not declare; use PROTOCOL_ALL" $networking.k8sManager -}}
  {{- end -}}
  {{- range $field := list "ingressRules" "egressRules" -}}
    {{- range $i, $rule := (index $defaults $field | default list) -}}
      {{- if eq $rule.protocol "PROTOCOL_ICMP" -}}
        {{- fail (printf "%s.%s[%d]: PROTOCOL_ICMP needs the security_group_icmp capability%s" $defaultsPath $field $i $reason) -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- end -}}

{{/*
Service account names of the OSAC controllers that may write OSAC-managed
resources (ValidatingAdmissionPolicy). They mirror the subcharts' own
serviceAccountName helpers, which cannot be called with the umbrella's values.
*/}}
{{- define "osac.subchartFullname" -}}
{{- $values := index . 0 -}}
{{- $chartName := index . 1 -}}
{{- $release := index . 2 -}}
{{- if $values.fullnameOverride -}}
{{- $values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default $chartName $values.nameOverride -}}
{{- if contains $name $release -}}
{{- $release | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" $release $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "osac.operatorServiceAccountName" -}}
{{- $values := .Values.operator -}}
{{- (($values.serviceAccount | default dict).name) | default (include "osac.subchartFullname" (list $values "operator" .Release.Name)) -}}
{{- end -}}

{{- define "osac.bmfServiceAccountName" -}}
{{- $values := .Values.bmf -}}
{{- (($values.serviceAccount | default dict).name) | default (include "osac.subchartFullname" (list $values "bmf" .Release.Name)) -}}
{{- end -}}
