# OSAC Installer -- single deployment API.
#
# Entities:  Infra (osac-deps + osac-infra), Osac (osac chart), Test
# Parameters are REQUIRED -- missing params produce hard errors.
#
# Usage:
# Every deployment target requires PLATFORM, PROFILE, and NS. No exceptions.
#   make install         PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg  NS=osac
#   make install-multicluster PLATFORM=openshift PROFILE=vmaas-ci NS=osac KUBECONFIG=... REMOTE_KUBECONFIG=...
#   make prepare-remote-cluster NS=osac REMOTE_KUBECONFIG=...
#   make uninstall       PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg|vcluster-ci  NS=osac
#   make install-infra   PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg  NS=osac
#   make install-osac    PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg|vcluster-ci  NS=osac
#   make uninstall-osac  PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg|vcluster-ci  NS=osac
#   make uninstall-infra PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg  NS=osac
#   make install-outer   PLATFORM=openshift PROFILE=full-ci NS=osac   (once per outer cluster)
#   make vcluster-up     RUN= SUITE=vmaas|bmaas|caas REMOTE_KUBECONFIG= CLUSTER_DOMAIN=
#   make vcluster-down   RUN= REMOTE_KUBECONFIG= CLUSTER_DOMAIN=
#   make test            PLATFORM=kind|openshift  PROFILE=dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg  NS=osac  SUITE=all|fulfillment|compute-storage|operator|bmf|bmf-netbox|caas
#
# PROFILE=stg (openshift only) deploys the SNO staging environment. Secret values
# (Keycloak URL, AAP base domains, etc.) live in gitignored overlays that must
# be passed explicitly — do not omit them:
#   make install-infra PLATFORM=openshift PROFILE=stg NS=osac \
#     INFRA_VALUES_EXTRA="-f values/stg/infra-secrets.yaml"
#   make install-osac  PLATFORM=openshift PROFILE=stg NS=osac \
#     INSTANCE_VALUES_EXTRA="-f values/stg/instance-secrets.yaml"
#
# PROFILE=vcluster-ci (install-osac only) is vmaas-ci for a run inside a vcluster
# on a shared outer cluster; REMOTE_KUBECONFIG and CLUSTER_DOMAIN supply what a
# vcluster cannot report. The installer itself prepares the run: `make vcluster-up
# RUN=... SUITE=vmaas|bmaas|caas REMOTE_KUBECONFIG=... CLUSTER_DOMAIN=...`
# creates the per-run vcluster and its outer-cluster share
# (scripts/vcluster/vcluster-run.sh).
#
# PROFILE=dev-full (kind only) is a superset of dev: it runs the same chart-based
# control plane, then layers on the full local dev stack (KubeVirt/CDI/Multus, AWX,
# UI, seeded catalog) via scripts/dev-full/. It needs a rootful container runtime
# (Linux: rootful podman or Docker; macOS: Docker Desktop or Colima) and /dev/kvm on Linux —
# see scripts/dev-full/kind-runtime.sh and README.md.
#
# PROFILE=vcluster-ci (install-osac only) is vmaas-ci for a run inside a vcluster
# on a shared outer cluster, in remote mode against that cluster. CLUSTER_DOMAIN
# and CLUSTER_OCP_VERSION supply what a vcluster cannot report. The installer
# itself prepares the run: `make vcluster-up RUN=... SUITE=vmaas|bmaas|caas
# REMOTE_KUBECONFIG=... CLUSTER_DOMAIN=...` creates the per-run vcluster and
# the run's share of the outer cluster's shared services
# (scripts/vcluster/vcluster-run.sh).
#
# Helm chart management (no parameters required):
#   make helm-lint
#   make mce-render-test
#   make helm-validate

SHELL := /usr/bin/env bash -o pipefail
.SHELLFLAGS := -ec

# Extra helm --set/--set-string args appended to the OSAC chart command.
# This variable and the caller-supplied values lists below are data, never
# command text: each value is frozen verbatim -- Make-side references such
# as DRY_RUN_HELM_FLAGS below read the frozen text without expanding Make
# expressions in it -- and exported. Recipes parse it into the ARGV array
# with split_argv from the environment, so shell metacharacters in a
# caller value reach Helm as argument text instead of executing, while
# quotes and backslashes still group a value that contains spaces into one
# argument. The array is expanded with the ${ARGV[@]+...} form so an empty
# list stays valid under `set -u` on every supported bash.
#
# INFRA_HELM_ARGS, INSTANCE_HELM_ARGS, and DEVSTACK_HELM_ARGS are outside
# that guarantee. Their plain `:=` defaults ignore the environment, so
# they hold Makefile-assembled profile values unless a caller overrides
# one on the command line, and Make expands them into the recipe text as
# it always has. Only the caller's own command line can set them.
EXTRA_HELM_ARGS ?=
override EXTRA_HELM_ARGS := $(value EXTRA_HELM_ARGS)
export EXTRA_HELM_ARGS
# Optional PEM CA bundle file for Keycloak's external OIDC identity providers.
# Freeze the caller value verbatim before exporting it, like EXTRA_HELM_ARGS:
# exporting a recursive variable makes Make expand a value such as
# 'ca$(shell ...).pem', while the validator and Helm must receive the caller's
# literal path.
OIDC_IDP_CA_FILE ?=
override OIDC_IDP_CA_FILE := $(value OIDC_IDP_CA_FILE)
export OIDC_IDP_CA_FILE
OIDC_IDP_CA_HELM_ARGS = $(if $(strip $(OIDC_IDP_CA_FILE)),--set-file keycloak.oidcIdpTrust.caPem="$${OIDC_IDP_CA_FILE}")
FULFILLMENT_GINKGO_ARGS ?=
FULFILLMENT_GINKGO_TIMEOUT ?=
FULFILLMENT_SERVICE_ONLY_VALUES = --set service.images.service.repository=localhost/fulfillment-service --set service.images.service.tag=it --set service.images.service.pullPolicy=Never --set service.controller.sync=false --set operator.enabled=false --set global.networking.provisioningEnabled=false --set global.quota.enabled=true $(MCP_TEST_HELM_ARGS) $(METERING_IT_IMAGE_ARGS)
FULFILLMENT_SERVICE_ONLY_ARGS = $(call fulfillment-json-report,service-only) $(call junit-report,service-only) --timeout $(or $(FULFILLMENT_GINKGO_TIMEOUT),1h30m) --skip 'Networking with operator|ComputeInstance storage handoff' $(FULFILLMENT_GINKGO_ARGS) it
FULFILLMENT_IT_REPORT_DIR ?=
fulfillment-json-report = $(if $(strip $(FULFILLMENT_IT_REPORT_DIR)),--json-report="$(abspath $(FULFILLMENT_IT_REPORT_DIR)/$(1).json)")
# Optional JUnit output, same contract as the JSON reports above: one file
# per ginkgo phase (<dir>/<phase>.xml), written only when the directory is
# set. CI passes it in and merges the phase files into the run's single
# junit.xml log bundle; the phases of one suite share Ginkgo's suite
# description, so the phase file names carry which phase ran which specs.
JUNIT_REPORT_DIR ?=
# The ginkgo command of every integration phase. CI sets it to .github/scripts/quarantine_gate.py wrapped around
# ginkgo, so a failed spec on the quarantine list of osac-test-infra does not fail the phase. Needs the JUnit report above.
GINKGO ?= ginkgo
junit-report = $(if $(strip $(JUNIT_REPORT_DIR)),--junit-report="$(abspath $(JUNIT_REPORT_DIR)/$(1).xml)")

define clear-fulfillment-reports
$(if $(strip $(FULFILLMENT_IT_REPORT_DIR)),rm -f "$(abspath $(FULFILLMENT_IT_REPORT_DIR)/$(1).json)")
$(if $(strip $(JUNIT_REPORT_DIR)),rm -f "$(abspath $(JUNIT_REPORT_DIR)/$(1).xml)")
endef
MCP_TEST_ENABLED ?= false

ifeq ($(MCP_TEST_ENABLED),true)
MCP_TEST_HELM_ARGS := --set service.mcp.enabled=true --set-string service.mcp.externalHostname=mcp.osac.localhost --set service.mcp.externalPort=8443
MCP_TEST_URL := https://mcp.osac.localhost:8443
MCP_SCOPE_UPGRADE_HELM_ARGS := --set keycloak.devFixtures.enabled=false
endif
DRY_RUN ?= 0
DRY_RUN_HELM_FLAGS := $(filter --%,$(EXTRA_HELM_ARGS))
DRY_RUN_INVALID_HELM_FLAGS := $(filter-out --set --set-string --set=% --set-string=%,$(DRY_RUN_HELM_FLAGS))

REMOTE_STORAGE_CLASS ?= lvms-vg1
REMOTE_KUBECONFIG_SECRET_NAME ?= osac-remote-kubeconfig
REMOTE_KUBECONFIG_SECRET_KEY ?= kubeconfig
# Freeze command-line values without expanding Make expressions in them. The
# gate's validate_remote_kubeconfig_secret check (and install-osac's re-check)
# receive them through the environment and validate them before the shared
# Helm args below are expanded; the DNS-subdomain and Secret-key grammars
# cannot produce shell metacharacters, so the shell expands those references
# as a word list.
override REMOTE_KUBECONFIG_SECRET_NAME := $(value REMOTE_KUBECONFIG_SECRET_NAME)
override REMOTE_KUBECONFIG_SECRET_KEY := $(value REMOTE_KUBECONFIG_SECRET_KEY)
export REMOTE_KUBECONFIG_SECRET_NAME REMOTE_KUBECONFIG_SECRET_KEY
# REMOTE_API_ADDRESS is caller-supplied and is read by the parse-time
# multicluster conditionals below and by install recipes, so it is frozen
# verbatim before either runs: a Make expression in the value must not
# execute at parse time. The https check reads it from the exported
# environment rather than from Make expansion into recipe text.
override REMOTE_API_ADDRESS := $(value REMOTE_API_ADDRESS)
export REMOTE_API_ADDRESS
# NS is validated through the exported environment -- never through Make
# expansion into command text -- so a value carrying shell metacharacters
# cannot execute. Freezing the value verbatim (like the identifiers above)
# also keeps Make expressions such as $(shell ...) from running at
# expansion time, before validation can reject the value. Every target
# that interpolates NS validates it first through the validate-ns
# prerequisite (the gate reuses it), so a value that reaches any recipe
# text is namespace-safe. The freeze sits outside the MAKECMDGOALS gate
# above because make auto-exports command-line variables by expanding
# them: a goal the gate does not cover (install-dry-run,
# prepare-remote-cluster, validate-ns itself) would otherwise run the
# expressions in an unvalidated NS at recipe-launch time.
override NS := $(value NS)
export NS
# REMOTE_KUBECONFIG is caller-supplied and read by the parse-time
# multicluster conditionals and by the REMOTE_CLUSTER_HELM_ARGS below, and
# install-multicluster/prepare-remote-cluster pass it to sub-makes. Freeze
# it verbatim before any of those run so a Make expression in the value
# cannot execute at parse or export time; recipes read it from the exported
# environment instead of Make expansion into shell text. It has no
# Make-level default, so an unconditional freeze is safe.
override REMOTE_KUBECONFIG := $(value REMOTE_KUBECONFIG)
export REMOTE_KUBECONFIG
# Freeze caller-supplied kubeconfig paths before any parse-time shell calls.
# Make exports command-line variables to those calls and expands recursive values.
ifneq ($(filter command line environment override,$(origin KUBECONFIG)),)
override KUBECONFIG := $(value KUBECONFIG)
endif
ifeq ($(origin KIND_KUBECONFIG),command line)
override KIND_KUBECONFIG := $(value KIND_KUBECONFIG)
endif

# oc names the kubeconfig file in its own errors, and that path can carry
# user or customer names while this output reaches terminals and CI logs.
# The cluster lookups under $(shell ...) capture stdout only, so their stderr
# would otherwise pass straight through. Each lookup feeds a value-free guard
# that names the remedy ("Is oc logged in?"), which is all the caller needs.
OC_QUERY_STDERR := 2>/dev/null

# Remote-cluster kubeconfig Helm flags, shared by the input-validation gate's
# osac-chart render and install-osac's upgrade so both see the same merged
# values. They only name Secret metadata; the kubeconfig file itself is
# staged by scripts/stage-remote-cluster-secret.sh at install time. The
# identifiers stay shell references resolved from the exported, validated
# environment, so the recipe text make echoes -- and any failure that
# quotes it -- carries the variable names, never the identifier values.
REMOTE_CLUSTER_HELM_ARGS :=
ifneq ($(strip $(REMOTE_KUBECONFIG)),)
REMOTE_CLUSTER_HELM_ARGS := \
	--set-string operator.remoteClusterKubeconfig=/var/run/secrets/remote/$${REMOTE_KUBECONFIG_SECRET_KEY} \
	--set-string operator.remoteClusterKubeconfigSecretName=$${REMOTE_KUBECONFIG_SECRET_NAME} \
	--set-string operator.remoteClusterKubeconfigSecretKey=$${REMOTE_KUBECONFIG_SECRET_KEY} \
	--set-string aap.configAsCode.remoteClusterKubeconfigSecretName=$${REMOTE_KUBECONFIG_SECRET_NAME} \
	--set-string aap.configAsCode.remoteClusterKubeconfigSecretKey=$${REMOTE_KUBECONFIG_SECRET_KEY} \
	--set-string bmf.remoteClusterKubeconfig=/var/run/secrets/remote/$${REMOTE_KUBECONFIG_SECRET_KEY} \
	--set-string bmf.remoteClusterKubeconfigSecretName=$${REMOTE_KUBECONFIG_SECRET_NAME} \
	--set-string bmf.remoteClusterKubeconfigSecretKey=$${REMOTE_KUBECONFIG_SECRET_KEY}
endif

# Work around HTTP/2 stream resets from proxy.golang.org during container
# builds (see osac-test-infra#543).  Override with `make test GODEBUG=` to
# disable, or set a different value to experiment.
GODEBUG ?= http2client=0
TOPOLVM_BACKING_SIZE ?= 20G
# Ordinary Kind suites use placeholders; native-provider suites supply their APIs.
KIND_FAKE_CRDS ?= true

# -- Fail-fast parameter validation ------------------------------------
# Guards fire at parse time, gated by MAKECMDGOALS so `make help` works.

ALL_TARGETS := install install-multicluster uninstall install-infra uninstall-infra install-osac uninstall-osac install-devstack kind-build-load-images validate-inputs kind-load-images test test-platform-images

ifneq ($(filter $(ALL_TARGETS),$(MAKECMDGOALS)),)
ifndef PLATFORM
$(error PLATFORM is required (kind|openshift))
endif
ifeq ($(filter $(PLATFORM),kind openshift),)
$(error PLATFORM=$(PLATFORM) is invalid; must be kind or openshift)
endif
ifndef PROFILE
$(error PROFILE is required (dev|dev-full|vmaas-ci|bmaas-ci|bmaas-netbox-ci|caas-ci|full-ci|stg|vcluster-ci))
endif
ifeq ($(filter $(PROFILE),dev dev-full vmaas-ci bmaas-ci bmaas-netbox-ci caas-ci full-ci stg vcluster-ci),)
$(error PROFILE=$(PROFILE) is invalid; must be dev, dev-full, vmaas-ci, bmaas-ci, bmaas-netbox-ci, caas-ci, full-ci, stg, or vcluster-ci)
endif
ifndef NS
$(error NS is required (namespace for OSAC instance, e.g. NS=osac))
endif
ifeq ($(PLATFORM),kind)
ifeq ($(filter $(PROFILE),dev dev-full),)
$(error PLATFORM=kind only supports PROFILE=dev or PROFILE=dev-full)
endif
endif
ifneq ($(filter install,$(MAKECMDGOALS)),)
ifeq ($(DRY_RUN),1)
ifneq ($(strip $(DRY_RUN_INVALID_HELM_FLAGS)),)
$(error DRY_RUN=1 only accepts --set/--set-string overrides in EXTRA_HELM_ARGS; unsupported: $(DRY_RUN_INVALID_HELM_FLAGS))
endif
ifeq ($(PLATFORM),openshift)
ifeq ($(strip $(DRY_RUN_CLUSTER_DOMAIN)),)
$(error DRY_RUN_CLUSTER_DOMAIN is required for PLATFORM=openshift DRY_RUN=1)
endif
ifeq ($(strip $(DRY_RUN_OCP_VERSION)),)
$(error DRY_RUN_OCP_VERSION is required for PLATFORM=openshift DRY_RUN=1 (major.minor, e.g. 4.20))
endif
endif
else ifneq ($(DRY_RUN),0)
$(error DRY_RUN must be 0 or 1)
endif
endif
endif

# Ingress driver for the OSAC release (OSAC-7866). envoy (default) deploys
# the bundled fulfillment-ingress-proxy; gatewayapi uses the OpenShift
# CIO-managed Gateway API and the installer-managed bridge
# (scripts/gateway-bridge.sh). The gatewayapi driver is experimental:
# replacing a gateway Pod can leave the bridge EndpointSlices pointing at
# old addresses until the installer is re-run (manual recovery).
INGRESS_DRIVER ?= envoy
# Exported so reject_gatewayapi_object_assign can compare an EXTRA_HELM_ARGS
# global.ingressDriver value against the driver the installer renders.
export INGRESS_DRIVER
GATEWAY_NAMESPACE ?= openshift-ingress
# Release-qualified by default: gateway-namespace objects are shared between
# releases and must not collide (the chart computes the same default).
# The CIO names the Gateway Service "<name>-<GatewayClass>"; the bridge
# selects it by the kubernetes.io/service-name label (63-char value cap).
# The recipe checks the derived length after NS validation; namespaces
# longer than 32 chars need an explicit, shorter GATEWAY_NAME.
GATEWAY_NAME ?= osac-gateway-$(NS)
GATEWAY_CLASS_NAME ?= openshift-default
# private Gateway for the internal hostname. The class is the
# load balancer boundary and is REQUIRED for a production gatewayapi
# install (the service chart fails rendering without it, unless
# INTERNAL_SHARED_INGRESS=true is set explicitly for single-network
# labs). Name/namespace are optional and default in the chart.
INTERNAL_GATEWAY_CLASS_NAME ?=
INTERNAL_GATEWAY_NAME ?=
INTERNAL_GATEWAY_SERVICE_DNS ?=
INTERNAL_SHARED_INGRESS ?=
# One source of truth shared by install-osac, install-dry-run and the
# input-validation gate: the driver is ALWAYS passed so an instance-values
# overlay cannot silently select a different one than the installer acts on
# (the bridge only runs for INGRESS_DRIVER=gatewayapi). The Gateway identity
# is set together with a gatewayapi selection, from these variables only --
# once under service.ingress.gatewayapi (the fulfillment subchart) and once
# under global.gatewayapi (the UI subchart, which cannot see the service
# subchart's values).
# The internalGateway class and the shared-ingress flag are passed
# UNCONDITIONALLY (empty string / false when unset): --set takes
# precedence over values files, so a values file can neither enable the
# shared-ingress escape hatch nor inject a private class behind the
# make-level fail-closed gate below. The optional identity fields stay
# conditional; the chart defaults are authoritative there.
# The driver and the identity it needs, assembled in readable steps. Both
# value trees (service.* for the fulfillment subchart, global.* for the
# charts that cannot see it) always receive the same values together.
INGRESS_DRIVER_HELM_ARGS := --set global.ingressDriver=$(INGRESS_DRIVER) \
	--set service.ingress.driver=$(INGRESS_DRIVER)

ifeq ($(INGRESS_DRIVER),gatewayapi)
INGRESS_DRIVER_HELM_ARGS += --set service.ingress.gatewayapi.gatewayName=$(GATEWAY_NAME) \
	--set service.ingress.gatewayapi.gatewayNamespace=$(GATEWAY_NAMESPACE) \
	--set service.ingress.gatewayapi.gatewayClassName=$(GATEWAY_CLASS_NAME) \
	--set global.gatewayapi.gatewayName=$(GATEWAY_NAME) \
	--set global.gatewayapi.gatewayNamespace=$(GATEWAY_NAMESPACE) \
	--set global.gatewayapi.gatewayClassName=$(GATEWAY_CLASS_NAME) \
	--set service.ingress.gatewayapi.internalGateway.gatewayClassName=$(INTERNAL_GATEWAY_CLASS_NAME) \
	--set global.gatewayapi.internalGateway.gatewayClassName=$(INTERNAL_GATEWAY_CLASS_NAME)
ifneq ($(INTERNAL_GATEWAY_NAME),)
INGRESS_DRIVER_HELM_ARGS += --set service.ingress.gatewayapi.internalGateway.name=$(INTERNAL_GATEWAY_NAME) \
	--set global.gatewayapi.internalGateway.name=$(INTERNAL_GATEWAY_NAME)
endif
ifneq ($(INTERNAL_GATEWAY_SERVICE_DNS),)
INGRESS_DRIVER_HELM_ARGS += --set service.ingress.gatewayapi.internalGateway.serviceDns=$(INTERNAL_GATEWAY_SERVICE_DNS) \
	--set global.gatewayapi.internalGateway.serviceDns=$(INTERNAL_GATEWAY_SERVICE_DNS)
endif
INGRESS_DRIVER_HELM_ARGS += --set service.ingress.gatewayapi.internalSharedIngress=$(if $(INTERNAL_SHARED_INGRESS),$(INTERNAL_SHARED_INGRESS),false) \
	--set global.gatewayapi.internalSharedIngress=$(if $(INTERNAL_SHARED_INGRESS),$(INTERNAL_SHARED_INGRESS),false)
ifeq ($(PLATFORM)$(INGRESS_DRIVER),kindgatewayapi)
INGRESS_DRIVER_HELM_ARGS += --set operator.fulfillment.serverAddress=$(GATEWAY_NAME)-$(GATEWAY_CLASS_NAME).$(GATEWAY_NAMESPACE).svc:443
endif
endif
# Exact comparison, not filter: filter of an empty value returns an empty
# string that compares equal to it, and a multiword value matches both
# words, so both slipped through to --set service.ingress.driver=.
ifneq ($(INGRESS_DRIVER),envoy)
ifneq ($(INGRESS_DRIVER),gatewayapi)
$(error INGRESS_DRIVER must be envoy or gatewayapi)
endif
endif
# findstring, not filter: an override can hide inside a comma-joined
# --set value, where make word-splitting never sees it as a word. The
# searches run on a copy with quote characters removed, so a quoted key
# (--set-string "service.ingress.driver"=gatewayapi) is caught too.
EXTRA_HELM_ARGS_PLAIN := $(subst ",,$(subst ',,$(EXTRA_HELM_ARGS)))
ifneq (,$(findstring service.ingress.driver=,$(EXTRA_HELM_ARGS_PLAIN)))
$(error set the ingress driver with INGRESS_DRIVER=, not EXTRA_HELM_ARGS --set service.ingress.driver)
endif
ifeq ($(INGRESS_DRIVER),gatewayapi)
ifneq ($(PLATFORM),)
ifneq ($(PLATFORM),openshift)
$(error INGRESS_DRIVER=gatewayapi requires PLATFORM=openshift (the CIO-managed Gateway API))
endif
endif
ifneq (,$(findstring service.ingress.gatewayapi.gatewayAddress=,$(EXTRA_HELM_ARGS_PLAIN)))
$(error gatewayAddress (chart-managed static slices) cannot be combined with INGRESS_DRIVER=gatewayapi (installer-managed bridge); leave gatewayAddress empty)
endif
# Fail-closed, at make level so the message surfaces before helm:
# a gatewayapi install must name the private GatewayClass for the internal
# hostname, or explicitly opt into the shared-Gateway escape hatch. Only
# goals that install or render the deployment are gated: parameter-free
# goals (help, helm-lint, unittests) must not require install inputs.
# Teardown goals are excluded: uninstall must work on an install whose
# inputs are gone.
ifneq (,$(filter install% validate-inputs,$(MAKECMDGOALS)))
ifeq (,$(filter uninstall%,$(MAKECMDGOALS)))
ifneq ($(INTERNAL_GATEWAY_CLASS_NAME),)
ifneq ($(INTERNAL_SHARED_INGRESS),)
$(error set either INTERNAL_GATEWAY_CLASS_NAME or INTERNAL_SHARED_INGRESS, not both)
endif
else
ifneq ($(INTERNAL_SHARED_INGRESS),true)
$(error INGRESS_DRIVER=gatewayapi requires INTERNAL_GATEWAY_CLASS_NAME (a private GatewayClass whose load balancer is unreachable from outside the provider network); single-network labs may set INTERNAL_SHARED_INGRESS=true instead)
endif
endif
endif
endif
ifneq ($(INTERNAL_SHARED_INGRESS),)
ifneq ($(INTERNAL_SHARED_INGRESS),true)
$(error INTERNAL_SHARED_INGRESS must be true or empty)
endif
endif
ifneq (,$(findstring service.ingress.gatewayapi.,$(EXTRA_HELM_ARGS_PLAIN)))
$(error configure the gatewayapi driver with GATEWAY_NAME/GATEWAY_NAMESPACE/GATEWAY_CLASS_NAME, not EXTRA_HELM_ARGS service.ingress.gatewayapi.*)
endif
# Whole-object assignments evade the literal-key check above: --set-json
# 'service.ingress.gatewayapi={"internalSharedIngress":true}' (or either
# parent key) applies AFTER INGRESS_DRIVER_HELM_ARGS and silently enables
# shared mode, bypassing the fail-closed private-class gate. The values are
# caller data and must never expand into shell code here: lib.sh's
# reject_gatewayapi_object_assign inspects the split_argv result instead,
# and every recipe that splits EXTRA_HELM_ARGS before Helm runs calls it.
endif

ifneq ($(filter install-multicluster,$(MAKECMDGOALS)),)
ifneq ($(PLATFORM),openshift)
$(error install-multicluster requires PLATFORM=openshift)
endif
ifneq ($(PROFILE),vmaas-ci)
$(error install-multicluster requires PROFILE=vmaas-ci)
endif
ifndef REMOTE_KUBECONFIG
$(error REMOTE_KUBECONFIG is required (workload cluster kubeconfig))
endif
endif
ifneq ($(filter install-devstack,$(MAKECMDGOALS)),)
ifneq ($(PLATFORM),kind)
$(error install-devstack requires PLATFORM=kind)
endif
ifneq ($(PROFILE),dev-full)
$(error install-devstack requires PROFILE=dev-full)
endif
endif
ifneq ($(filter install-osac,$(MAKECMDGOALS)),)
ifeq ($(PROFILE),vcluster-ci)
ifeq ($(strip $(REMOTE_KUBECONFIG)),)
$(error PROFILE=vcluster-ci requires REMOTE_KUBECONFIG (the outer cluster))
endif
endif
ifneq ($(strip $(REMOTE_KUBECONFIG)$(REMOTE_API_ADDRESS)),)
ifneq ($(PLATFORM),openshift)
$(error remote-cluster installation requires PLATFORM=openshift)
endif
ifeq ($(filter $(PROFILE),vmaas-ci vcluster-ci),)
$(error remote-cluster installation requires PROFILE=vmaas-ci or PROFILE=vcluster-ci)
endif
ifeq ($(strip $(REMOTE_KUBECONFIG)),)
$(error REMOTE_KUBECONFIG is required when REMOTE_API_ADDRESS is set)
endif
endif
endif
ifneq ($(filter install,$(MAKECMDGOALS)),)
ifneq ($(strip $(REMOTE_KUBECONFIG)$(REMOTE_API_ADDRESS)),)
$(error install does not configure the multicluster infrastructure overlay; use install-multicluster or run install-infra and install-osac separately)
endif
endif

ifneq ($(filter prepare-remote-cluster,$(MAKECMDGOALS)),)
ifndef NS
$(error NS is required (namespace for remote workload access, e.g. NS=osac))
endif
ifeq ($(strip $(REMOTE_KUBECONFIG)),)
$(error REMOTE_KUBECONFIG is required (workload cluster kubeconfig))
endif
endif

FULFILLMENT_PHASES := fulfillment-prepare fulfillment-service-only fulfillment-networking fulfillment-bmaas-disabled fulfillment-compute-storage
# vcluster lifecycle goals. RUN is the run id: it becomes the vcluster name,
# the prefix of every outer-cluster object the run creates, and global.instanceId
# for the install, so it must be 1-12 lowercase letters and digits with no '-'
# (generated names add prefixes to it and must stay within the 63-character DNS
# label limit). REMOTE_KUBECONFIG and CLUSTER_DOMAIN are read from the exported
# environment (REMOTE_KUBECONFIG is frozen verbatim above), never through Make
# expansion into shell text, so a value carrying shell metacharacters cannot
# execute; RUN reaches the checks the same way because make exports
# command-line variables.
VCLUSTER_RUN_GOALS := vcluster-up vcluster-down
ifneq ($(filter $(VCLUSTER_RUN_GOALS),$(MAKECMDGOALS)),)
ifndef RUN
$(error RUN is required (vcluster run id: 1-12 lowercase letters and digits, no '-'))
endif
ifneq ($(shell printf '%s' "$$RUN" | grep -Eq '^[a-z0-9]{1,12}$$' && echo ok),ok)
$(error RUN=$(RUN) is invalid: it must be 1-12 lowercase letters and digits, with no '-')
endif
ifeq ($(strip $(REMOTE_KUBECONFIG)),)
$(error REMOTE_KUBECONFIG is required (the outer cluster's kubeconfig))
endif
ifneq ($(shell [ -r "$$REMOTE_KUBECONFIG" ] && echo ok),ok)
$(error REMOTE_KUBECONFIG is not readable; check the path or its permissions and retry)
endif
ifndef CLUSTER_DOMAIN
$(error CLUSTER_DOMAIN is required (the outer cluster's ingress domain; a vcluster cannot report it))
endif
ifneq ($(filter $(VCLUSTER_RUN_GOALS),vcluster-up),)
ifneq ($(SUITE),)
ifneq ($(shell printf '%s' "$$SUITE" | grep -Eq '^(vmaas|bmaas|caas)$$' && echo ok),ok)
$(error SUITE=$(SUITE) is invalid: it must be vmaas, bmaas or caas)
endif
endif
endif
endif

# install-outer prepares the long-lived outer cluster: the full-ci
# infrastructure plus the shared AAP instance. full-ci is the only profile
# covering everything the vcluster suites reach (metal3, MCE, CNV, Keycloak,
# Kafka, bundled PostgreSQL/OpenBao, the AAP operator); anything weaker
# leaves the outer cluster without a component a run will need mid-suite.
ifneq ($(filter install-outer,$(MAKECMDGOALS)),)
ifneq ($(PLATFORM),openshift)
$(error install-outer requires PLATFORM=openshift)
endif
ifneq ($(PROFILE),full-ci)
$(error install-outer requires PROFILE=full-ci (the only profile covering metal3, MCE, CNV, Keycloak, Kafka and the AAP operator together))
endif
ifeq ($(strip $(AAP_LICENSE_FILE)),)
$(error install-outer requires AAP_LICENSE_FILE (the AAP subscription manifest; the aap chart's bootstrap job mounts it))
endif
ifneq ($(shell [ -r "$$AAP_LICENSE_FILE" ] && echo ok),ok)
$(error AAP_LICENSE_FILE is not readable; check the path or its permissions and retry)
endif
endif

SUITE_TARGETS := test
ifneq ($(filter $(SUITE_TARGETS),$(MAKECMDGOALS)),)
ifndef SUITE
$(error SUITE is required (all|fulfillment|compute-storage|operator|bmf|bmf-netbox|caas))
endif
ifeq ($(filter $(SUITE),all fulfillment compute-storage operator bmf bmf-netbox caas $(FULFILLMENT_PHASES)),)
$(error SUITE=$(SUITE) is invalid; must be all, fulfillment, compute-storage, operator, bmf, bmf-netbox, caas, or one of $(FULFILLMENT_PHASES))
endif
ifeq ($(SUITE),caas)
ifneq ($(PLATFORM)/$(PROFILE)/$(NS),kind/dev/osac)
$(error SUITE=caas requires PLATFORM=kind PROFILE=dev NS=osac)
endif
endif
ifeq ($(MCP_TEST_ENABLED),true)
ifneq ($(PLATFORM),kind)
$(error MCP_TEST_ENABLED=true requires PLATFORM=kind (the MCP test endpoint uses mcp.osac.localhost:8443))
endif
endif
endif

# -- Paths and constants -----------------------------------------------

CHARTS         := charts
DEPS_CHART     := $(CHARTS)/osac-deps
INFRA_CHART    := $(CHARTS)/osac-infra
OSAC_CHART     := $(CHARTS)/osac
# Override both to install-osac from a published OCI chart artifact (e.g.
# oci://registry.stage.redhat.io/cloud-extensions/osac-chart) instead of
# building the chart from this checkout -- for validating a real staged
# release rather than the current commit. Leave unset for normal use.
# OSAC_CHART_OCI_VERSION is a semver tag, passed to Helm as --version; for a
# ref already pinned by content digest (OSAC_CHART_OCI_REF containing
# @sha256:...), leave OSAC_CHART_OCI_VERSION unset instead -- Helm parses
# --version as a semver constraint unconditionally, so it can never carry a
# digest or any other non-semver string. Installing a @sha256:-pinned ref
# requires Helm 3.17+ (the release that added OCI install-by-digest); see
# docs/guides/installation/helm-deployment-guide.md's Phase 2 section.
OSAC_CHART_OCI_REF ?=
OSAC_CHART_OCI_VERSION ?=
# Both are caller-supplied: freeze them verbatim so a Make expression in a
# value cannot execute at parse or export time, and export them so the
# validation and every render/install recipe reads them from the shell
# environment (quoted) rather than through Make expansion into command text.
# The parse-time conditionals below still test their presence.
override OSAC_CHART_OCI_REF := $(value OSAC_CHART_OCI_REF)
override OSAC_CHART_OCI_VERSION := $(value OSAC_CHART_OCI_VERSION)
export OSAC_CHART_OCI_REF OSAC_CHART_OCI_VERSION
# Runtime supplies hostnames and credentials; use the minimal CI fixture for
# local chart checks without loosening the required-values schema.
HELM_VALIDATION_VALUES := $(OSAC_CHART)/ci/default-values.yaml
# Command-line variables are auto-exported, and GNU Make 4.4+ expands every
# exported variable when it builds the environment for a parse-time
# $(shell ...) call. Suppress the export of the caller-supplied values lists
# until their freeze block below, so a Make expression in a caller value
# cannot run during these dependency lookups; the freeze block re-exports
# both.
unexport INFRA_VALUES_EXTRA INSTANCE_VALUES_EXTRA
# One archive and repository per external subchart declared in the chart's
# Chart.yaml; both lists are derived, so adding a dependency to osac-infra or
# osac-devstack requires no Makefile change.
INFRA_DEP_ARCHIVES := $(shell awk '/^dependencies:/ {deps = 1; next} deps && /^  - name:/ {dep = $$3} deps && /^    version:/ {gsub(/"/, ""); print "$(INFRA_CHART)/charts/" dep "-" $$2 ".tgz"} deps && /^[^ ]/ {deps = 0}' $(INFRA_CHART)/Chart.yaml)
INFRA_DEP_REPOS := $(shell awk '/^dependencies:/ {deps = 1; next} deps && /^  - name:/ {dep = $$3} deps && /^    repository:/ {gsub(/"/, ""); if ($$2 ~ /^https/) print dep "=" $$2} deps && /^[^ ]/ {deps = 0}' $(INFRA_CHART)/Chart.yaml)
DEVSTACK_DEP_ARCHIVES := $(shell awk '/^dependencies:/ {deps = 1; next} deps && /^  - name:/ {dep = $$3} deps && /^    version:/ {gsub(/"/, ""); version = $$2} deps && /^    repository:/ {gsub(/"/, ""); if ($$2 ~ /^https/) print "$(CHARTS)/osac-devstack/charts/" dep "-" version ".tgz"} deps && /^[^ ]/ {deps = 0}' $(CHARTS)/osac-devstack/Chart.yaml)
DEVSTACK_DEP_REPOS := $(shell awk '/^dependencies:/ {deps = 1; next} deps && /^  - name:/ {dep = $$3} deps && /^    repository:/ {gsub(/"/, ""); if ($$2 ~ /^https/) print dep "=" $$2} deps && /^[^ ]/ {deps = 0}' $(CHARTS)/osac-devstack/Chart.yaml)
# The osac chart only has local file:// dependencies; ignore user Helm repos.
LOCAL_HELM_REPOSITORY_CONFIG := /dev/null

# Browser-facing hostname of the OSAC UI Route. The osac-ui chart names its
# Route "osac-ui" in the instance namespace, so OpenShift would auto-assign
# exactly this host; pinning it makes the value knowable at install-infra time,
# where Keycloak needs it for the osac-ui client's redirectUris (OSAC-3884).
# Recursively expanded on purpose -- DOMAIN is $(eval)'d inside the recipes.
UI_HOSTNAME     = osac-ui-$(NS).$(DOMAIN)

# Values file selection: kind uses kind-specific files, OpenShift uses profile files.
# dev-full reuses the dev control-plane values, plus an overlay that disables
# AAP-based networking provisioning and enables its local TopoLVM StorageClass.
INSTANCE_VALUES_EXTRA :=
INSTANCE_HELM_ARGS :=
INFRA_VALUES_EXTRA :=
INFRA_HELM_ARGS :=
ifeq ($(PLATFORM),kind)
INFRA_VALUES    := values/dev/kind-infra.yaml
INSTANCE_VALUES := values/dev/kind-instance.yaml
ifeq ($(PROFILE),dev-full)
INSTANCE_VALUES_EXTRA := -f values/dev/kind-instance-devfull.yaml
# AWX and the OSAC operator share NS; build the in-cluster URL from the selected namespace.
INSTANCE_HELM_ARGS := --set-string operator.aap.url=http://awx-service.$(NS).svc.cluster.local:80/api
INFRA_VALUES_EXTRA := -f values/dev/kind-infra-devfull.yaml
# Keep the OpenShift LVMS operator off on Kind and enable its TopoLVM CSI path.
INFRA_HELM_ARGS := --set topolvm.enabled=true --set lvms.enabled=false
endif
else ifeq ($(PROFILE),bmaas-netbox-ci)
INFRA_VALUES         := values/bmaas-ci/infra.yaml
INFRA_VALUES_EXTRA   := -f values/bmaas-netbox-ci/infra.yaml
INSTANCE_VALUES      := values/bmaas-ci/instance.yaml
INSTANCE_VALUES_EXTRA := -f values/bmaas-netbox-ci/instance.yaml
else ifeq ($(PROFILE),vcluster-ci)
INFRA_VALUES         := values/vmaas-ci/infra.yaml
INSTANCE_VALUES      := values/vmaas-ci/instance.yaml
INSTANCE_VALUES_EXTRA := -f values/vcluster-ci/instance.yaml
else ifdef PROFILE
INFRA_VALUES    := values/$(PROFILE)/infra.yaml
INSTANCE_VALUES := values/$(PROFILE)/instance.yaml
endif

# install-multicluster's recipe passes the multicluster infra overlay to its
# recursive install-infra; the gate must see the same effective values, or an
# invalid overlay would only surface after prepare-remote-cluster has already
# changed the remote workload cluster. `override` keeps the append even when
# INFRA_VALUES_EXTRA is set on the command line, matching the install's
# unconditional overlay.
ifneq ($(filter install-multicluster,$(MAKECMDGOALS)),)
override INFRA_VALUES_EXTRA += -f values/vmaas-ci/multicluster-infra.yaml
endif

# A vmaas-ci source install runs the hub csi-driver from the checkout it
# installs; a published chart (OSAC_CHART_OCI_REF) keeps its own stamped
# aap.csiCharts. The file goes before the caller's INSTANCE_VALUES_EXTRA so a
# caller's own csiCharts still wins; `override` applies it when
# INSTANCE_VALUES_EXTRA is set on the command line, and $(value ...) keeps
# the caller's text unexpanded for the freeze below.
ifeq ($(PROFILE),vmaas-ci)
ifeq ($(OSAC_CHART_OCI_REF),)
override INSTANCE_VALUES_EXTRA := -f values/vmaas-ci/source-csi-driver.yaml $(value INSTANCE_VALUES_EXTRA)
endif
endif

# Caller-supplied values lists are data, never command text. Freezing the
# final value verbatim (after every profile assignment and the multicluster
# append above) means no Make expression in a command-line or environment
# value expands -- including at export time -- and recipes word-split
# $${INFRA_VALUES_EXTRA}/$${INSTANCE_VALUES_EXTRA} from the environment,
# so shell command syntax in a caller value reaches Helm as argument text
# instead of executing. Their export is suppressed before the first
# parse-time $(shell ...) call above, so this freeze is what first makes
# the frozen value exportable. These lists still expand unquoted, so
# pathname patterns (*, ?, [) glob against the working directory and a
# leading ~ is not expanded; pass expanded paths. Makefile-authored profile
# values contain no Make expressions, so freezing them is a no-op.
override INFRA_VALUES_EXTRA := $(value INFRA_VALUES_EXTRA)
export INFRA_VALUES_EXTRA
override INSTANCE_VALUES_EXTRA := $(value INSTANCE_VALUES_EXTRA)
export INSTANCE_VALUES_EXTRA

# A static gatewayAddress can also arrive through the instance values files
# (or -f overlays in INSTANCE_VALUES_EXTRA), which the EXTRA_HELM_ARGS
# findstring above never sees. The check runs here, after the profile
# selection and the freeze above, so it sees the same effective file list
# the install recipes pass to Helm; the chart's static slices and the
# installer bridge use identical slice names, so a release that later
# clears the value makes Helm delete the slices the bridge applied. An
# empty value ("") stays allowed.
#
# The list is never interpolated into the shell command: scripts/
# check-gateway-address.py reads INSTANCE_VALUES and INSTANCE_VALUES_EXTRA
# from the exported environment, so a file name stays data even when it
# carries shell metacharacters. The check parses each file with a real
# YAML parser (uv run --script with a pinned pyyaml), so every valid
# spelling of the setting counts. A failed check run - including a
# missing uv - must fail the install rather than read as "no
# gatewayAddress anywhere", so the sentinel turns a nonzero script exit
# into an error too. Teardown goals skip the check: an operator with a
# stale driver setting or a rejected overlay must still be able to
# uninstall.
ifeq ($(INGRESS_DRIVER),gatewayapi)
ifeq ($(filter uninstall%,$(MAKECMDGOALS)),)
# GNU Make only passes exported variables to $(shell ...) calls from 4.4
# on, and the .FEATURES list carries shell-export exactly then. Testing
# the feature here, inside Make, cannot be spoofed through the launching
# environment the way an exported MAKE_VERSION could - on 4.3 the shell
# would inherit that environment's stale MAKE_VERSION instead.
ifeq ($(filter shell-export,$(.FEATURES)),)
$(error INGRESS_DRIVER=gatewayapi requires GNU Make 4.4+ (this make is $(MAKE_VERSION) and does not pass exported variables to $$(shell) calls, so the values check would see no files))
endif
export INSTANCE_VALUES
GATEWAYADDR_VALUES_RAW := $(shell uv run -q --script scripts/check-gateway-address.py || echo GATEWAYADDR_CHECK_FAILED)
ifneq (,$(findstring GATEWAYADDR_CHECK_FAILED,$(GATEWAYADDR_VALUES_RAW)))
$(error the gatewayAddress values check could not run; uv and its scripts/check-gateway-address.py dependencies must be available, and the values files must be readable YAML)
endif
ifneq (,$(findstring values-url:,$(GATEWAYADDR_VALUES_RAW)))
$(error values URLs cannot be checked for a static gatewayAddress ($(filter values-url:%,$(GATEWAYADDR_VALUES_RAW))); with INGRESS_DRIVER=gatewayapi, download the overlay and pass the local file in INSTANCE_VALUES_EXTRA)
endif
GATEWAYADDR_VALUES_HIT := $(filter-out GATEWAYADDR_CHECK_FAILED,$(GATEWAYADDR_VALUES_RAW))
ifneq (,$(GATEWAYADDR_VALUES_HIT))
$(error gatewayAddress (chart-managed static slices) is set in $(GATEWAYADDR_VALUES_HIT) and cannot be combined with INGRESS_DRIVER=gatewayapi (installer-managed bridge); leave gatewayAddress empty)
endif
endif
endif

# Kind cluster create/delete routing. dev-full needs a rootful runtime (KubeVirt
# chowns /dev/kvm), so it goes through the cross-platform wrapper. Apple Silicon
# also uses the wrapper for both Kind profiles, keeping image build/load and Kind
# provider selection aligned.
KIND_RUNTIME := scripts/dev-full/kind-runtime.sh
KIND_ARM64_CLI_IMAGE := quay.io/openshift/origin-cli:4.20.0
KIND_AAP_CLI_IMAGE := quay.io/openshift/origin-cli:4.19
KIND_FEDORA_IMAGE := localhost/osac-dev/fedora-arm64:pci-nomsi-v1

# quay.io/openshift/origin-cli:4.20.0 has no arm64 manifest. On Apple Silicon,
# build a compatible local image with the same tag so every chart can continue
# using the shared cliImage value without platform-specific values files.
HOST_IS_MAC_ARM := $(shell if [ "$$(uname -s)" = "Darwin" ] && { [ "$$(uname -m)" = "arm64" ] || [ "$$(sysctl -in hw.optional.arm64 2>/dev/null)" = "1" ]; }; then echo true; fi)
KIND_ARM64_CLI_IMAGE_SCRIPT := scripts/dev-full/build-arm64-cli-image.sh
DEVSTACK_HELM_ARGS :=
DEVSTACK_CLUSTER_CHECK :=
ifeq ($(PLATFORM)/$(PROFILE),kind/dev-full)
ifeq ($(HOST_IS_MAC_ARM),true)
DEVSTACK_HELM_ARGS := --set arm64VmCompatibility.enabled=true \
	--set-string 'catalog.diskImages[0].name=fedora-mac-arm64' \
	--set-string 'catalog.diskImages[0].sourceRef=$(KIND_FEDORA_IMAGE)' \
	--set-json 'catalog.diskImages[0].architecture=["ARCHITECTURE_ARM64"]'
DEVSTACK_CLUSTER_CHECK := scripts/dev-full/check-cluster-compatibility.sh
endif
endif
# Apple Silicon and dev-full use the runtime wrapper. Plain non-macOS dev
# keeps its existing direct Kind/container-tool behavior.
KIND_RUNTIME_REQUIRED := $(if $(filter true,$(HOST_IS_MAC_ARM)),true,$(if $(filter dev-full,$(PROFILE)),true,false))
KIND_REQUIRE_UV := false
ifeq ($(PLATFORM)/$(PROFILE),kind/dev-full)
ifeq ($(HOST_IS_MAC_ARM),true)
KIND_REQUIRE_UV := true
endif
endif

ifeq ($(PLATFORM)/$(PROFILE)/$(KIND_RUNTIME_REQUIRED),kind/dev/false)
ifeq ($(strip $(KIND_EXPERIMENTAL_PROVIDER)),)
ifneq ($(shell command -v podman 2>/dev/null),)
override KIND_EXPERIMENTAL_PROVIDER := podman
export KIND_EXPERIMENTAL_PROVIDER
endif
endif
endif

# Helm 4 moved post-renderers into plugins; Helm 3 still accepts an executable path.
HELM_MAJOR := $(shell version=$$(helm version --short 2>/dev/null) || exit; printf '%s\n' "$$version" | sed -nE 's/^v([0-9]+).*/\1/p')
# Only meaningful to compare when HELM_MAJOR is 3 -- Helm 4 always postdates
# 3.17, the release that added OCI chart install by @sha256: digest.
HELM_MINOR := $(shell version=$$(helm version --short 2>/dev/null) || exit; printf '%s\n' "$$version" | sed -nE 's/^v[0-9]+\.([0-9]+).*/\1/p')
DEVSTACK_HELM_APPLY_ARGS :=
ifeq ($(HELM_MAJOR),4)
DEV_FULL_HELM_POST_RENDERER := osac-dev-full-awx-image
# AWX mutates its resources, so devstack uses client-side apply. Helm rejects
# --force-conflicts with this mode, including during initial CRD creation.
DEVSTACK_HELM_APPLY_ARGS := --server-side=false
# Helm 4 SSA: AAP operator owns app.kubernetes.io/managed-by on the osac-aap CR.
OSAC_HELM_FORCE_CONFLICTS := --force-conflicts
else ifeq ($(HELM_MAJOR),3)
DEV_FULL_HELM_POST_RENDERER := scripts/dev-full/helm-post-renderer/helm-post-render.sh
OSAC_HELM_FORCE_CONFLICTS :=
else
DEV_FULL_HELM_POST_RENDERER :=
OSAC_HELM_FORCE_CONFLICTS :=
endif

# Container tool and Kind cluster config.
CONTAINER_TOOL ?= $(or $(shell command -v podman 2>/dev/null),$(shell command -v docker 2>/dev/null),$(error neither podman nor docker found in PATH))
# On Apple Silicon, honor an explicitly selected container tool when the Kind
# provider has not been set separately. This keeps an existing Docker- or
# Podman-backed cluster on the same runtime for all installer operations.
KIND_RUNTIME_PROVIDER := $(strip $(KIND_EXPERIMENTAL_PROVIDER))
ifeq ($(HOST_IS_MAC_ARM),true)
ifeq ($(KIND_RUNTIME_PROVIDER),)
ifneq ($(filter command line environment,$(origin CONTAINER_TOOL)),)
KIND_RUNTIME_PROVIDER := $(notdir $(CONTAINER_TOOL))
endif
endif
endif
KIND_RUNTIME_ENV := KIND_PROFILE=$(PROFILE) \
	KIND_OSAC_NAMESPACE=$(NS) \
	TOPOLVM_BACKING_SIZE=$(TOPOLVM_BACKING_SIZE) \
	KIND_REQUIRE_UV=$(KIND_REQUIRE_UV) \
	$(if $(KIND_RUNTIME_PROVIDER),KIND_EXPERIMENTAL_PROVIDER=$(KIND_RUNTIME_PROVIDER))
KIND_RUNTIME_CMD := $(KIND_RUNTIME_ENV) $(KIND_RUNTIME)
KIND_CLUSTER_NAME ?= osac-dev
KIND_CONFIG := kind-config.yaml
ifeq ($(PROFILE),dev-full)
KIND_CONFIG := kind-config-dev-full.yaml
endif
# dev-full runs its cluster in a separate (rootful) podman daemon; give it a
# distinct kubeconfig so it never collides with the rootless PROFILE=dev cluster
# of the same name (both would otherwise share this one file and clobber it).
ifeq ($(PROFILE),dev-full)
KIND_KUBECONFIG := $(HOME)/.kube/$(KIND_CLUSTER_NAME)-kind-root.kubeconfig
else
KIND_KUBECONFIG := $(HOME)/.kube/$(KIND_CLUSTER_NAME)-kind.kubeconfig
endif
export KIND_KUBECONFIG
# Kind installs use the exported file and the context for the selected cluster.
ifeq ($(PLATFORM),kind)
KIND_INSTALL_TARGET = --kubeconfig "$$KIND_KUBECONFIG"
INSTALL_HELM_TARGET = $(KIND_INSTALL_TARGET) --kube-context "kind-$(KIND_CLUSTER_NAME)"
KIND_KUBECTL_TARGET = $(KIND_INSTALL_TARGET) --context "kind-$(KIND_CLUSTER_NAME)"
# The cert-manager install fragment below targets the Kind cluster whenever
# a kind-platform goal expands it; without PLATFORM it keeps the ambient
# KUBECONFIG (make cert-manager, openshift-style).
CERT_MANAGER_HELM_ARGS = $(INSTALL_HELM_TARGET)
endif
# Use the caller's KUBECONFIG if they set a non-empty one. An empty-but-defined
# value still gets a default, because a shell that exports KUBECONFIG= would
# otherwise leave helm/kubectl on localhost:8080. The default is the kind file
# for PLATFORM=kind and ~/.kube/config otherwise, so an OpenShift caller keeps
# the path oc and helm would use on their own instead of a kind file that may
# not exist. A caller value was frozen verbatim above, under an origin guard;
# here it is only compared through $(value ...) so a Make expression in it
# cannot expand. The defaults need override because the frozen value carries
# origin "override", which a plain assignment cannot replace.
KUBECONFIG_DEFAULTED := $(if $(strip $(value KUBECONFIG)),false,true)
ifeq ($(KUBECONFIG_DEFAULTED),true)
ifeq ($(PLATFORM),kind)
override KUBECONFIG := $(KIND_KUBECONFIG)
else
override KUBECONFIG := $(HOME)/.kube/config
endif
endif
export KUBECONFIG

# These local image references match the dev-full chart values.
KIND_FULFILLMENT_IMAGE := ghcr.io/osac-project/fulfillment-service:latest
KIND_OPERATOR_IMAGE := ghcr.io/osac-project/osac-operator:latest
KIND_METERING_IMAGE := ghcr.io/osac-project/metering-service:latest
KIND_AAP_IMAGE := ghcr.io/osac-project/osac-aap:latest
# UI has no component Makefile, so the installer keeps its local image reference.
KIND_UI_IMAGE := ghcr.io/osac-project/osac-ui:latest
KIND_LOAD_IMAGE_SCRIPT ?= $(abspath scripts/dev-full/kind-load-image.sh)
define kind-load-local-image
	$(KIND_RUNTIME_ENV) NS="$(NS)" \
	KIND_CLUSTER_NAME="$(KIND_CLUSTER_NAME)" KUBECONFIG="$${KUBECONFIG}" \
	CONTAINER_TOOL="$(CONTAINER_TOOL)" "$(KIND_LOAD_IMAGE_SCRIPT)" "$(1)"
endef

include scripts/kind-images.mk

# -- Help --------------------------------------------------------------

.PHONY: help
help: ## Display this help
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-30s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Entity: Local Kind Images

.PHONY: kind-load-images
kind-load-images: validate-ns ## Load previously built dev-full images into Kind (PLATFORM=kind PROFILE=dev-full NS= required)
	@if [ "$(PLATFORM)/$(PROFILE)" != "kind/dev-full" ]; then \
		echo "ERROR: kind-load-images requires PLATFORM=kind PROFILE=dev-full" >&2; exit 1; \
	fi
	$(MAKE) -C ../fulfillment-service kind-load-image IMG=$(KIND_FULFILLMENT_IMAGE) NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) -C ../osac-operator kind-load-image IMG=$(KIND_OPERATOR_IMAGE) NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) -C ../osac-aap kind-load-image IMG=$(KIND_AAP_IMAGE) NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(call kind-load-local-image,$(KIND_METERING_IMAGE))
	$(call kind-load-local-image,$(KIND_UI_IMAGE))

.PHONY: kind-build-load-images
kind-build-load-images: ## Build and load dev-full images into Kind (PLATFORM=kind PROFILE=dev-full NS= required)
	@if [ "$(PLATFORM)/$(PROFILE)" != "kind/dev-full" ]; then \
		echo "ERROR: kind-build-load-images requires PLATFORM=kind PROFILE=dev-full" >&2; exit 1; \
	fi
	$(MAKE) -C ../fulfillment-service image-build IMG=$(KIND_FULFILLMENT_IMAGE) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) -C ../osac-operator image-build IMG=$(KIND_OPERATOR_IMAGE) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) -C ../osac-metering/metering-service image-build IMG=$(KIND_METERING_IMAGE) CONTAINER_TOOL=$(CONTAINER_TOOL)
ifeq ($(HOST_IS_MAC_ARM),true)
	$(KIND_RUNTIME_ENV) scripts/dev-full/build-arm64-cli-image.sh $(KIND_CLUSTER_NAME) $(KIND_AAP_CLI_IMAGE) 4.19.0
# The AAP build uses CONTAINER_TOOL. Copy the ARM64 CLI image there when the
# Kind provider uses a different engine.
ifneq ($(KIND_RUNTIME_PROVIDER),)
ifneq ($(KIND_RUNTIME_PROVIDER),$(notdir $(CONTAINER_TOOL)))
	@set -e; archive=$$(mktemp "$${TMPDIR:-/tmp}/osac-aap-cli-image-XXXXXX.tar"); \
		trap 'rm -f "$$archive"' EXIT; \
		$(KIND_RUNTIME_CMD) container save $(KIND_AAP_CLI_IMAGE) -o "$$archive"; \
		$(CONTAINER_TOOL) load -i "$$archive"
endif
endif
endif
	$(MAKE) -C ../osac-aap execution-environment-build IMG=$(KIND_AAP_IMAGE) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(CONTAINER_TOOL) build -f ../osac-ui/Containerfile -t $(KIND_UI_IMAGE) ..
	$(MAKE) kind-load-images PLATFORM=kind PROFILE=dev-full NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
##@ Entity: Infra

# The single pin for the cert-manager chart version and install shape: the
# cert-manager target, install-infra's kind branch and install-dry-run's
# render all expand this fragment. PLATFORM=kind points
# CERT_MANAGER_HELM_ARGS at the Kind cluster (see the kind block above);
# standalone `make cert-manager` keeps the ambient KUBECONFIG (helm's own
# resolution) and needs no PLATFORM. The kind branch cannot call the target
# recursively: recipe lines containing $(MAKE) run even under `make -n`,
# and their child database pollutes the `make -p -n` output
# scripts/test-input-validation.sh parses.
CERT_MANAGER_VERSION ?= v1.20.0
CERT_MANAGER_HELM_ARGS ?=
define cert-manager-install
	helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
		--version $(CERT_MANAGER_VERSION) --namespace cert-manager --create-namespace \
		--set crds.enabled=true $(CERT_MANAGER_HELM_ARGS) --wait --timeout 5m
endef

.PHONY: cert-manager
cert-manager: ## Install the pinned cert-manager release (uses the ambient KUBECONFIG; no PLATFORM required)
	$(cert-manager-install)

.PHONY: install-infra
install-infra: validate-inputs helm-infra-deps ## Install infrastructure (PLATFORM= PROFILE= NS= required)
ifeq ($(PLATFORM),kind)
ifeq ($(HOST_IS_MAC_ARM),true)
	@$(KIND_RUNTIME_CMD) check
	@$(KIND_RUNTIME_CMD) create-cluster "$(KIND_CLUSTER_NAME)" "$(KIND_CONFIG)" "$$KIND_KUBECONFIG"
else ifeq ($(PROFILE),dev-full)
	@$(KIND_RUNTIME_CMD) check
	@$(KIND_RUNTIME_CMD) create-cluster "$(KIND_CLUSTER_NAME)" "$(KIND_CONFIG)" "$$KIND_KUBECONFIG"
else
	@command -v python3 >/dev/null || { \
		echo 'ERROR: python3 is required to install Kind infrastructure. Add Python 3 to PATH and retry.' >&2; exit 1; }
	@source scripts/lib.sh; \
	if kind get nodes --name "$(KIND_CLUSTER_NAME)" | grep -q .; then \
		echo "Kind cluster '$(KIND_CLUSTER_NAME)' already exists"; \
	else \
		echo "Creating Kind cluster '$(KIND_CLUSTER_NAME)'..."; \
		create_kind_cluster kind "$(KIND_CLUSTER_NAME)" "$(KIND_CONFIG)"; \
	fi; \
	if [[ "$${KIND_EXPERIMENTAL_PROVIDER:-}" == podman ]]; then \
		ensure_podman_pid_limits "$(KIND_CLUSTER_NAME)" kind podman; \
	fi; \
	kind export kubeconfig --name "$(KIND_CLUSTER_NAME)" $(KIND_INSTALL_TARGET); \
	printf 'Use: kubectl cluster-info --context %q --kubeconfig %q\n' "kind-$(KIND_CLUSTER_NAME)" "$$KIND_KUBECONFIG"
endif
ifeq ($(HOST_IS_MAC_ARM),true)
	@$(KIND_RUNTIME_ENV) $(KIND_ARM64_CLI_IMAGE_SCRIPT) $(KIND_CLUSTER_NAME) $(KIND_ARM64_CLI_IMAGE)
endif
	$(cert-manager-install)
# Keep Helm's pull output private because registry errors can contain signed URLs.
	@version=v0.22.0; \
	chart_dir=$$(mktemp -d "$${TMPDIR:-/tmp}/osac-trust-manager.XXXXXX"); \
	trap 'rm -rf "$$chart_dir"' EXIT; \
	for attempt in 1 2 3; do \
		rm -f "$$chart_dir"/trust-manager-*.tgz; \
		SECONDS=0; \
		if python3 -c 'import subprocess, sys; sys.exit(subprocess.run(sys.argv[1:], timeout=60).returncode)' \
			helm pull oci://quay.io/jetstack/charts/trust-manager --version "$$version" \
			--destination "$$chart_dir" >"$$chart_dir/pull.log" 2>&1; then \
			archives=("$$chart_dir"/trust-manager-*.tgz); \
			if [[ $${#archives[@]} == 1 && -s "$${archives[0]}" ]]; then break; fi; \
			status=1; reason='expected a single chart archive'; \
		else \
			status=$$?; reason="Helm pull exited with status $$status"; \
			if grep -q 'subprocess.TimeoutExpired:' "$$chart_dir/pull.log"; then reason='60s deadline exceeded'; \
			elif grep -q 'tls:' "$$chart_dir/pull.log"; then reason='TLS error'; fi; \
		fi; \
		printf 'trust-manager %s pull from quay.io failed (attempt %s/3, %ss): %s\n' \
			"$$version" "$$attempt" "$$SECONDS" "$$reason" >&2; \
		if [[ $$attempt == 3 ]]; then \
			printf 'ERROR: could not retrieve the trust-manager %s chart after 3 attempts\n' "$$version" >&2; \
			exit "$$status"; \
		fi; \
		sleep 2; \
	done; \
	helm upgrade --install trust-manager "$${archives[0]}" --namespace cert-manager \
		--set defaultPackage.enabled=false $(INSTALL_HELM_TARGET) --wait --timeout 5m
	helm upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm \
		--version v1.6.5 --namespace envoy-gateway --create-namespace \
		$(INSTALL_HELM_TARGET) --wait --timeout 5m
	helm upgrade --install strimzi-cluster-operator oci://quay.io/strimzi-helm/strimzi-kafka-operator \
		--version 1.1.0 --namespace osac-kafka --create-namespace \
		$(INSTALL_HELM_TARGET) --wait --timeout 5m
	helm upgrade --install osac-infra $(INFRA_CHART) \
		--namespace osac-infra --create-namespace \
		-f $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		$(INFRA_HELM_ARGS) --set fakeCrds.enabled=$(KIND_FAKE_CRDS) \
		$(MCP_SCOPE_UPGRADE_HELM_ARGS) \
		$(OIDC_IDP_CA_HELM_ARGS) \
		$(INSTALL_HELM_TARGET) --wait-for-jobs --timeout 30m \
	|| { echo "=== osac-infra hook jobs ==="; \
		kubectl $(KIND_KUBECTL_TARGET) get jobs,pods,cm -n osac-infra || true; \
		kubectl $(KIND_KUBECTL_TARGET) logs -n osac-infra -l job-name=osac-infra-apply-ca-bundle --tail=200 || true; \
		kubectl $(KIND_KUBECTL_TARGET) get deploy,endpoints,certificate -n cert-manager || true; exit 1; }
	@source scripts/lib.sh; \
	kind_kubectl() { kubectl $(KIND_KUBECTL_TARGET) "$$@"; }; \
	wait_for_infra_ready kind_kubectl
ifeq ($(KIND_FAKE_CRDS),true)
	@for f in ../osac-operator/config/crd/fakes/*.yaml; do \
		case "$$(basename "$$f")" in \
			*osac.openshift.io*|kustomization.*) continue ;; \
		esac; \
		kubectl $(KIND_KUBECTL_TARGET) apply --server-side --force-conflicts -f "$$f"; \
	done
endif
else
	$(eval OCP_VERSION := $(shell oc get clusterversion version -o jsonpath='{.status.desired.version}' $(OC_QUERY_STDERR) | cut -d. -f1,2 | grep -Eo '^[0-9]+\.[0-9]+' | head -1))
	@bash -c 'source scripts/lib.sh && \
		for ns in ansible-aap cert-manager-operator cert-manager openshift-storage metallb-system multicluster-engine openshift-cnv osac-kafka; do \
			wait_for_namespace_cleanup "$$ns"; \
		done'
	helm upgrade --install osac-deps $(DEPS_CHART) \
		--namespace osac-deps --create-namespace \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set lvms.channel=stable-$(OCP_VERSION) \
		$(INFRA_HELM_ARGS) \
		--timeout 30m --wait
	@bash -c 'source scripts/lib.sh && wait_for_namespace_cleanup keycloak'
	$(eval DOMAIN := $(shell oc get ingresses.config/cluster -o jsonpath='{.spec.domain}' $(OC_QUERY_STDERR) | grep -Eo '^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*' | head -1))
	@[ -n "$(DOMAIN)" ] || { echo "ERROR: could not determine cluster domain" >&2; exit 1; }
	# Render the full chart because the EVPN Job is optional and --show-only fails
	# when EVPN is disabled. Match Helm's wait to its deadline plus a margin.
	@evpn_job_deadline="$$(helm template osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set lvms.channel=stable-$(OCP_VERSION) \
		--set keycloak.hostname=https://keycloak-keycloak.$(DOMAIN) \
		--set keycloak.route.hostname=https://keycloak-keycloak.$(DOMAIN) \
		--set "bundledVault.keycloakIssuerUrl=https://keycloak-keycloak.$(DOMAIN)/realms/osac" \
		$(OIDC_IDP_CA_HELM_ARGS) \
		$(INFRA_HELM_ARGS) \
		2>/dev/null \
		| awk \
			-e '/^kind: Job$$/ { job=1 }' \
			-e 'job && /^  name: osac-infra-configure-evpn$$/ { evpn=1 }' \
			-e 'evpn && /^  activeDeadlineSeconds:/ { print $$2; exit }' \
			-e '/^---$$/ { job=0; evpn=0 }')"; \
	helm_timeout_seconds=3600; \
	if [ -n "$$evpn_job_deadline" ]; then \
		helm_timeout_seconds=$$((evpn_job_deadline + 300)); \
	fi; \
	helm upgrade --install osac-infra $(INFRA_CHART) \
		--namespace osac-infra --create-namespace \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set lvms.channel=stable-$(OCP_VERSION) \
		--set gatewayapi.gatewayClassName=$(GATEWAY_CLASS_NAME) \
		--set keycloak.hostname=https://keycloak-keycloak.$(DOMAIN) \
		--set keycloak.route.hostname=keycloak-keycloak.$(DOMAIN) \
		--set keycloak.uiUrl=https://$(UI_HOSTNAME) \
		--set "bundledVault.keycloakIssuerUrl=https://keycloak-keycloak.$(DOMAIN)/realms/osac" \
		$(OIDC_IDP_CA_HELM_ARGS) \
		$(INFRA_HELM_ARGS) \
		--timeout "$${helm_timeout_seconds}s" --wait-for-jobs \
	|| { \
		echo "=== osac-infra release status ==="; \
		helm status osac-infra -n osac-infra --show-desc || true; \
		echo "=== osac-infra hook jobs ==="; \
		oc get jobs,pods,cm -n osac-infra || true; \
		oc logs -n osac-infra -l job-name=osac-infra-apply-ca-bundle --tail=200 || true; \
		echo "=== ca-bundle resources ==="; \
		oc get bundle.trust.cert-manager.io ca-bundle -o yaml || true; \
		oc get configmap ca-bundle -n osac-infra -o yaml || true; \
		echo "=== cert-manager and trust-manager ==="; \
		oc get deploy,endpoints,certificate -n cert-manager || true; \
		oc logs deploy/trust-manager -n cert-manager --tail=100 || true; \
		exit 1; \
	}
	@bash -c 'source scripts/lib.sh && wait_for_infra_ready oc'
endif

.PHONY: uninstall-infra
uninstall-infra: validate-ns ## Uninstall infrastructure (PLATFORM= PROFILE= NS= required)
ifeq ($(PLATFORM),kind)
ifeq ($(HOST_IS_MAC_ARM),true)
	@$(KIND_RUNTIME_CMD) delete-cluster $(KIND_CLUSTER_NAME)
else ifeq ($(PROFILE),dev-full)
	@$(KIND_RUNTIME_CMD) delete-cluster $(KIND_CLUSTER_NAME)
else
	helm uninstall osac-infra --namespace osac-infra --ignore-not-found
	helm uninstall strimzi-cluster-operator --namespace osac-kafka --ignore-not-found
	helm uninstall envoy-gateway --namespace envoy-gateway --ignore-not-found
	helm uninstall trust-manager --namespace cert-manager --ignore-not-found
	helm uninstall cert-manager --namespace cert-manager --ignore-not-found
	kind delete cluster --name $(KIND_CLUSTER_NAME)
endif
else
	helm uninstall osac-infra --namespace osac-infra --ignore-not-found --wait --timeout 10m
	helm uninstall osac-deps --namespace osac-deps --ignore-not-found
endif

##@ Entity: Osac

AAP_LICENSE_FILE ?= values/$(PROFILE)/license.zip
# A caller-supplied path is frozen verbatim (the default stays a Make
# expression, so it is guarded by origin) and reaches the shell as
# environment data rather than as recipe text.
ifneq ($(filter command line environment,$(origin AAP_LICENSE_FILE)),)
override AAP_LICENSE_FILE := $(value AAP_LICENSE_FILE)
endif
export AAP_LICENSE_FILE

.PHONY: validate-osac-chart-oci-ref
validate-osac-chart-oci-ref: ## Validate OSAC_CHART_OCI_REF/OSAC_CHART_OCI_VERSION and the Helm version they require
ifdef OSAC_CHART_OCI_REF
	# A ref pinned by content digest (@sha256:...) already names an exact
	# artifact; Helm rejects --version there too (it's always parsed as a
	# semver constraint, and a digest string is never one), so
	# OSAC_CHART_OCI_VERSION must stay unset in that case instead of being
	# required. Both values arrive through the exported environment and are
	# quoted, so they are matched as data rather than recipe text.
	@case "$${OSAC_CHART_OCI_REF}" in \
		*@sha256:*) \
			[ -z "$${OSAC_CHART_OCI_VERSION}" ] || { echo "ERROR: OSAC_CHART_OCI_VERSION must not be set when OSAC_CHART_OCI_REF already pins a @sha256: digest" >&2; exit 1; }; \
			case "$(HELM_MAJOR)" in \
				4) ;; \
				3) [ -n "$(HELM_MINOR)" ] && [ "$(HELM_MINOR)" -ge 17 ] || { echo "ERROR: installing an OCI chart pinned by @sha256: digest requires Helm 3.17 or later (detected $$(helm version --short 2>/dev/null)); see docs/guides/installation/helm-deployment-guide.md" >&2; exit 1; } ;; \
				*) echo "ERROR: could not detect a supported Helm version; installing an OCI chart pinned by @sha256: digest requires Helm 3.17 or later" >&2; exit 1 ;; \
			esac ;; \
		*) [ -n "$${OSAC_CHART_OCI_VERSION}" ] || { echo "ERROR: OSAC_CHART_OCI_VERSION is required when OSAC_CHART_OCI_REF is set without an @sha256: digest" >&2; exit 1; } ;; \
	esac
else
	@[ -z "$${OSAC_CHART_OCI_VERSION}" ] || { echo "ERROR: OSAC_CHART_OCI_VERSION is set without OSAC_CHART_OCI_REF -- this would silently install the local checkout's chart, ignoring the version" >&2; exit 1; }
endif

# The BMF subchart requires netbox.tokenValue when the named token Secret is
# absent; profiles like bmaas-netbox-ci rely on the infra chart's
# netbox-token-seed hook to create that Secret during a real install. Offline
# rendering cannot see cluster Secrets (helm template's lookup returns nil),
# so the gate's osac-chart renders go through render_osac_chart_offline
# (scripts/lib.sh): only the specific "tokenValue is required" lookup failure
# is retried with this render-only placeholder, which is never passed to an
# installation -- and only when netbox_seed_check (run in the same recipe
# line, right before the render) saw this install's infra values deploy the
# seed hook, or when the gate's read-only cluster lookup
# (netbox_existing_secret_matches in scripts/lib.sh) confirmed the token
# Secret the chart reads already exists with its key; without either, a
# missing token is a real input error. A token supplied by the caller
# through any channel
# (--set, --set-string, or a values file) renders without the placeholder,
# so the gate validates the caller's actual value. The placeholder is
# generated at runtime so no token-shaped literal sits in the tree; every
# invocation uses a fresh value, which also keeps the render-only token
# distinct from anything a caller could supply.
NETBOX_OFFLINE_PLACEHOLDER := offline-validation-placeholder-$(shell date +%s)

# The infra seed hook that creates the NetBox token Secret runs only when
# this make invocation installs the infra chart (install, install-infra, or
# install-multicluster, which runs install-infra). A standalone install-osac
# must not trust it: netbox_seed_check then reports not seeded and the gate falls
# back to its read-only Secret lookup, so a missing token fails before the
# namespace and license Secret are written instead of passing the gate and
# failing later at helm upgrade. The gate recipes export it into their own
# shell before sourcing lib.sh; a recipe line runs in a fresh shell, so the
# value cannot reach lib.sh any other way.
NETBOX_SEED_WILL_RUN := $(if $(filter install install-infra install-multicluster,$(MAKECMDGOALS)),1,0)

.PHONY: validate-inputs
# An OCI-ref install renders the pulled chart, so the local osac chart's
# dependencies are not built for it (mirrors the install-osac guard below).
ifneq ($(OSAC_CHART_OCI_REF),)
validate-inputs: helm-infra-deps validate-osac-chart-oci-ref
else
validate-inputs: helm-osac-deps helm-infra-deps validate-osac-chart-oci-ref ## Render every applicable chart offline, rejecting invalid inputs before any cluster change
endif
# dev-full is the only profile whose gate renders the devstack chart. Its
# dependencies are a prerequisite, not a recipe step, so make shares (and
# deduplicates) the build with install-devstack's own even under make -j.
ifeq ($(PLATFORM),kind)
ifeq ($(PROFILE),dev-full)
validate-inputs: helm-devstack-deps
endif
endif
# The namespace is interpolated into later recipe command text, so every
# target that interpolates it checks it through validate-ns; the gate runs
# dependency preparation before that check, but before provisioning recipes.
# Like the remote-cluster identifiers below, the value reaches the
# validator through the exported environment, never through Make
# expansion into the quoted bash -c string.
.PHONY: validate-ns
validate-ns:
	@bash -c 'source scripts/lib.sh && validate_namespace "$${NS:?NS is required}"' \
	|| { echo "ERROR: invalid NS; no cluster changes were made. NS must be a lowercase DNS label (a-z, 0-9, '-', at most 63 characters)." >&2; exit 1; }
# The remote-cluster Secret identifiers are interpolated into recipe text
# through REMOTE_CLUSTER_HELM_ARGS, which the gate, install-dry-run and
# install-osac expand, so validate them before any recipe that expands that
# line; a literal value such as k$(touch ...) would run as command
# substitution once it reaches the shell. The values reach this validator
# through the exported environment, never through Make expansion into the
# quoted bash -c string, so a value cannot break out of the quoting.
.PHONY: validate-remote-cluster-identifiers
validate-remote-cluster-identifiers:
ifneq ($(strip $(REMOTE_KUBECONFIG)),)
	@bash -c 'source scripts/lib.sh && \
		validate_remote_kubeconfig_secret "$${REMOTE_KUBECONFIG_SECRET_NAME}" "$${REMOTE_KUBECONFIG_SECRET_KEY}"' \
	|| { echo "ERROR: invalid remote-cluster inputs; no cluster changes were made. Fix REMOTE_KUBECONFIG_SECRET_NAME/KEY and retry." >&2; exit 1; }
endif
validate-inputs: validate-ns validate-remote-cluster-identifiers
# Helm reads "--set-file name=-" from stdin, and any single-read path (a
# process substitution, FIFO, or piped /dev/stdin) is drained the same way,
# but the gate and install-infra render the same argument more than once: the
# first render consumes the stream and later ones would see an empty caPem.
# Reject those spellings before any render or cluster change; a regular file
# and a URL are left to the render's own readability check. The value reaches
# the validator through the exported environment, never through Make
# expansion into the quoted bash -c string.
	@bash -c 'source scripts/lib.sh && validate_oidc_idp_ca_file "$${OIDC_IDP_CA_FILE:-}"' \
	|| { echo "ERROR: invalid OIDC IdP CA input; no cluster changes were made." >&2; exit 1; }
# Remote-cluster inputs are static: the gate also rejects an unreadable
# REMOTE_KUBECONFIG before any cluster mutation, and the
# validate-remote-cluster-identifiers prerequisite above checks the Secret
# name/key before the REMOTE_CLUSTER_HELM_ARGS render expands them.
# install-osac re-checks both, but only after install-infra and namespace
# creation have already changed the cluster.
ifneq ($(strip $(REMOTE_KUBECONFIG)),)
	@[ -r "$${REMOTE_KUBECONFIG}" ] || { echo "ERROR: REMOTE_KUBECONFIG is not readable; no cluster changes were made. Fix the path or its permissions and retry." >&2; exit 1; }
endif
ifeq ($(PLATFORM),kind)
	@source scripts/lib.sh && render_chart_offline osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		-f $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		$(INFRA_HELM_ARGS) --set fakeCrds.enabled=$(KIND_FAKE_CRDS) \
		$(MCP_SCOPE_UPGRADE_HELM_ARGS) \
		$(OIDC_IDP_CA_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for osac-infra; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
	@export NETBOX_SEED_WILL_RUN=$(NETBOX_SEED_WILL_RUN); source scripts/lib.sh && split_argv EXTRA_HELM_ARGS "$${EXTRA_HELM_ARGS}" && reject_gatewayapi_object_assign && \
	netbox_seed_check osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		-f $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		$(INFRA_HELM_ARGS) --set fakeCrds.enabled=$(KIND_FAKE_CRDS) $(OIDC_IDP_CA_HELM_ARGS) && \
	render_osac_chart_offline "$(NETBOX_OFFLINE_PLACEHOLDER)" \
		osac "$${OSAC_CHART_OCI_REF:-$(OSAC_CHART)}" $${OSAC_CHART_OCI_VERSION:+--version "$${OSAC_CHART_OCI_VERSION}"} \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--namespace $(NS) \
		--set-string global.osacDeploymentId=$(NS)/osac \
		$(INSTANCE_HELM_ARGS) \
		$(INGRESS_DRIVER_HELM_ARGS) \
		$${ARGV[@]+"$${ARGV[@]}"} \
		$(REMOTE_CLUSTER_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for the osac chart; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
ifeq ($(PROFILE),dev-full)
	@source scripts/lib.sh && render_chart_offline osac-devstack $(CHARTS)/osac-devstack \
		--namespace $(NS) \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set kindClusterName=$(KIND_CLUSTER_NAME) \
		--set ui.enabled=true \
		$(DEVSTACK_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for osac-devstack; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
endif
else
	$(eval OCP_VERSION := $(or $(CLUSTER_OCP_VERSION),$(shell oc get clusterversion version -o jsonpath='{.status.desired.version}' $(OC_QUERY_STDERR) | cut -d. -f1,2 | grep -Eo '^[0-9]+\.[0-9]+' | head -1)))
	$(eval DOMAIN := $(or $(CLUSTER_DOMAIN),$(shell oc get ingresses.config/cluster -o jsonpath='{.spec.domain}' $(OC_QUERY_STDERR) | grep -Eo '^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*' | head -1)))
	@[ -n "$(OCP_VERSION)" ] || { echo "ERROR: could not determine the OpenShift version for input validation. Is oc logged in?" >&2; exit 1; }
	@[ -n "$(DOMAIN)" ] || { echo "ERROR: could not determine cluster domain for input validation. Is oc logged in?" >&2; exit 1; }
	@source scripts/lib.sh && render_chart_offline osac-deps $(DEPS_CHART) \
		--namespace osac-deps \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set lvms.channel=stable-$(OCP_VERSION) \
		$(INFRA_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for osac-deps; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
# Helm applies repeated --set-file values in argument order, so the last one
# wins. install-infra's OpenShift upgrade passes OIDC_IDP_CA_HELM_ARGS first
# and INFRA_HELM_ARGS last; these gate renders keep that order so validation
# checks the CA bundle the upgrade installs.
	@source scripts/lib.sh && render_chart_offline osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set lvms.channel=stable-$(OCP_VERSION) \
		--set keycloak.hostname=https://keycloak-keycloak.$(DOMAIN) \
		--set keycloak.route.hostname=keycloak-keycloak.$(DOMAIN) \
		--set keycloak.uiUrl=https://$(UI_HOSTNAME) \
		--set "bundledVault.keycloakIssuerUrl=https://keycloak-keycloak.$(DOMAIN)/realms/osac" \
		--set gatewayapi.gatewayClassName=$(GATEWAY_CLASS_NAME) \
		$(OIDC_IDP_CA_HELM_ARGS) \
		$(INFRA_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for osac-infra; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
	@export NETBOX_SEED_WILL_RUN=$(NETBOX_SEED_WILL_RUN); source scripts/lib.sh && split_argv EXTRA_HELM_ARGS "$${EXTRA_HELM_ARGS}" && reject_gatewayapi_object_assign && \
	netbox_seed_check osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set lvms.channel=stable-$(OCP_VERSION) \
		--set keycloak.hostname=https://keycloak-keycloak.$(DOMAIN) \
		--set keycloak.route.hostname=keycloak-keycloak.$(DOMAIN) \
		--set keycloak.uiUrl=https://$(UI_HOSTNAME) \
		--set "bundledVault.keycloakIssuerUrl=https://keycloak-keycloak.$(DOMAIN)/realms/osac" \
		$(OIDC_IDP_CA_HELM_ARGS) $(INFRA_HELM_ARGS) && \
	render_osac_chart_offline "$(NETBOX_OFFLINE_PLACEHOLDER)" \
		osac "$${OSAC_CHART_OCI_REF:-$(OSAC_CHART)}" $${OSAC_CHART_OCI_VERSION:+--version "$${OSAC_CHART_OCI_VERSION}"} \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--namespace $(NS) \
		--set-string global.osacDeploymentId=$(NS)/osac \
		--set service.externalHostname=fulfillment-api-$(NS).$(DOMAIN) \
		--set service.internalHostname=fulfillment-internal-api-$(NS).$(DOMAIN) \
		--set global.clusterDomain=$(DOMAIN) \
		--set ui.auth.oidcIssuerURL=https://keycloak-keycloak.$(DOMAIN)/realms/osac \
		--set ui.externalHostname=$(UI_HOSTNAME) \
		$(INSTANCE_HELM_ARGS) \
		$(INGRESS_DRIVER_HELM_ARGS) \
		$${ARGV[@]+"$${ARGV[@]}"} \
		$(REMOTE_CLUSTER_HELM_ARGS) \
	|| { echo "ERROR: invalid installer inputs for the osac chart; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
endif
	@echo "Installer input validation passed."

.PHONY: validate-osac-inputs
# The AAP license and the remote API address are static inputs, but they
# belong to the OSAC install only: `make install` runs install-infra
# first, whose namespace creation and readiness waits must not happen
# before a missing license or a non-https remote address is rejected.
# They are checked here, after the shared gate and before any cluster
# change, so install-infra alone still requires no license. The license is
# checked for readability as well as existence: an unreadable file would
# otherwise pass here and fail only while reading it for the Secret, after
# the namespace exists. install-osac re-checks REMOTE_KUBECONFIG because
# the file's permissions can change between validation and install.
validate-osac-inputs: validate-inputs
ifneq ($(PLATFORM),kind)
	@[ -n "$${AAP_LICENSE_FILE}" ] || { echo "ERROR: AAP_LICENSE_FILE is required for PLATFORM=openshift" >&2; exit 1; }
	@[ -f "$${AAP_LICENSE_FILE}" ] || { echo "ERROR: AAP_LICENSE_FILE not found; check the path you supplied" >&2; exit 1; }
	@[ -r "$${AAP_LICENSE_FILE}" ] || { echo "ERROR: AAP_LICENSE_FILE is not readable; check the permissions on the path you supplied" >&2; exit 1; }
	@if [ -n "$${REMOTE_API_ADDRESS}" ]; then case "$${REMOTE_API_ADDRESS}" in https://*) ;; *) echo "ERROR: REMOTE_API_ADDRESS must use https://" >&2; exit 1 ;; esac; fi
endif

.PHONY: install-osac
install-osac: validate-osac-inputs validate-osac-chart-oci-ref ## Install OSAC instance (PLATFORM= PROFILE= NS= required)
# The gate builds the same dependencies as a prerequisite, and a recursive
# install that skips the gate (VALIDATED_SKIP_GATE) still needs them.
ifndef OSAC_CHART_OCI_REF
install-osac: helm-osac-deps
endif
ifneq ($(PLATFORM),kind)
	oc create namespace $(NS) --dry-run=client -o yaml | oc apply -f -
	if [ -n "$${REMOTE_KUBECONFIG}" ]; then \
		test -r "$${REMOTE_KUBECONFIG}" || { echo "ERROR: REMOTE_KUBECONFIG is not readable; check the path you supplied" >&2; exit 1; }; \
		HUB_KUBECONFIG="$${KUBECONFIG}" \
		REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" \
		REMOTE_API_ADDRESS="$${REMOTE_API_ADDRESS}" \
		INSTALLER_NAMESPACE="$(NS)" \
		bash scripts/stage-remote-cluster-secret.sh; \
	fi
	oc create secret generic config-as-code-manifest-ig \
		--from-file=license.zip="$${AAP_LICENSE_FILE}" \
		-n $(NS) --dry-run=client -o yaml | oc apply --server-side -f -
	oc label secret config-as-code-manifest-ig \
		osac.openshift.io/project=osac-aap \
		-n $(NS) --overwrite
	@bash -c 'source scripts/lib.sh && check_postgres_prerequisites "$(NS)" "$(INFRA_VALUES)"'
	$(eval DOMAIN := $(or $(CLUSTER_DOMAIN),$(shell oc get ingresses.config/cluster -o jsonpath='{.spec.domain}' $(OC_QUERY_STDERR) | grep -Eo '^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*' | head -1)))
	@[ -n "$(DOMAIN)" ] || { echo "ERROR: Could not determine cluster domain. Is oc logged in?" >&2; exit 1; }
endif
# Keep comments above this recipe. Apple's GNU Make 3.81 strips escaped
# newlines, so a shell comment can hide later commands (OSAC-9272).
#
# On the Envoy path, cleanup_bridge_slices runs after Helm even on failure.
# Keep each bridge until the Service has a selector and envoy_endpoint_ready
# finds a ready non-bridge endpoint. This avoids an outage before Envoy is
# ready and split traffic once it is.
#
# The detached watcher checks for readiness after the inline retries. It
# rechecks the selector in sel_now to avoid deleting a bridge recreated
# when the Service switches back to gatewayapi.
#
# The helm_pid loop stops Helm on bridge failure instead of waiting for its
# timeout. A successful bridge exit lets Helm continue. After waiting for
# helm_pid, the bridge_pid check stops discovery early if Helm failed.
#
# After a successful gatewayapi upgrade outside kind, the final
# gateway-bridge.sh refresh restores any bridge slices Helm removed.
	@source scripts/lib.sh; \
	if [[ -n "$${REMOTE_KUBECONFIG:-}" ]]; then \
		validate_remote_kubeconfig_secret "$${REMOTE_KUBECONFIG_SECRET_NAME}" "$${REMOTE_KUBECONFIG_SECRET_KEY}"; \
	fi; \
	split_argv EXTRA_HELM_ARGS "$${EXTRA_HELM_ARGS}"; reject_gatewayapi_object_assign; \
	bridge_pid=""; \
	if [ "$(INGRESS_DRIVER)" != "gatewayapi" ]; then \
		cluster_cli() { \
			if [ "$(PLATFORM)" = "kind" ]; then kubectl $(KIND_KUBECTL_TARGET) "$$@"; else oc "$$@"; fi; \
		}; \
		envoy_endpoint_ready() { \
			listing=$$(cluster_cli get endpointslices -n $(NS) -l "kubernetes.io/service-name=$$1" \
				-o jsonpath='{range .items[*]}{.metadata.name}{","}{.endpoints[*].conditions.ready}{"\n"}{end}' 2>/dev/null || true); \
			printf '%s\n' "$$listing" | awk -F, '$$1 !~ /-gateway$$/ && $$2 ~ /true/ {f=1} END{exit f?0:1}'; \
		}; \
		cleanup_bridge_slices() { \
			for svc in fulfillment-api fulfillment-internal-api; do \
				sel=$$(cluster_cli get service -n $(NS) $$svc -o jsonpath='{.spec.selector}' 2>/dev/null || true); \
				[ -n "$$sel" ] || continue; \
				deleted=""; \
				for attempt in 1 2 3; do \
					if envoy_endpoint_ready "$$svc"; then \
						cluster_cli delete endpointslice -n $(NS) $$svc-gateway --ignore-not-found; \
						deleted=1; \
						break; \
					fi; \
					sleep 5; \
				done; \
				if [ -z "$$deleted" ]; then \
					echo "WARNING: Envoy has no ready endpoint for $$svc yet; keeping its bridge slice (in-cluster callers keep the gateway path) and watching for Envoy readiness; the next install-osac reconciles the slice either way" >&2; \
					( w=0; \
					while [ "$$w" -lt "$${ENVOY_CLEANUP_WATCH_ATTEMPTS:-60}" ]; do \
						w=$$((w + 1)); \
						sleep "$${ENVOY_CLEANUP_WATCH_INTERVAL:-30}"; \
						if envoy_endpoint_ready "$$svc"; then \
							sel_now=$$(cluster_cli get service -n $(NS) $$svc -o jsonpath='{.spec.selector}' 2>/dev/null || true); \
							if [ -n "$$sel_now" ]; then \
								cluster_cli delete endpointslice -n $(NS) $$svc-gateway --ignore-not-found; \
							fi; \
							break; \
						fi; \
					done ) >/dev/null 2>&1 & \
				fi; \
			done; \
		}; \
	fi; \
	if [ "$(INGRESS_DRIVER)" = "gatewayapi" ] && [ "$(PLATFORM)" != "kind" ]; then \
		gw_svc_name="$(GATEWAY_NAME)-$(GATEWAY_CLASS_NAME)"; \
		if [ "$${#gw_svc_name}" -gt 63 ]; then \
			echo "ERROR: the Gateway Service name '$${gw_svc_name}' is $${#gw_svc_name} characters (label values cap at 63). Set a shorter GATEWAY_NAME; the default needs a namespace of at most 32 characters." >&2; \
			exit 1; \
		fi; \
		gwclass_err=$$(oc get gatewayclass "$(GATEWAY_CLASS_NAME)" 2>&1 >/dev/null) || { \
			case "$$gwclass_err" in *"(NotFound)"*) \
				echo "ERROR: GatewayClass $(GATEWAY_CLASS_NAME) not found. The gatewayapi driver needs the CIO-managed Gateway API; run install-infra with gatewayapi.enabled=true first." >&2 ;; \
			*) \
				echo "ERROR: could not check GatewayClass $(GATEWAY_CLASS_NAME) (permissions or connection): $$gwclass_err" >&2 ;; \
			esac; \
			exit 1; }; \
		bash scripts/gateway-bridge.sh "$(NS)" "$(GATEWAY_NAMESPACE)" "$(GATEWAY_NAME)-$(GATEWAY_CLASS_NAME)" & bridge_pid=$$!; \
	fi; \
	rc=0; \
	helm upgrade --install osac "$${OSAC_CHART_OCI_REF:-$(OSAC_CHART)}" $${OSAC_CHART_OCI_VERSION:+--version "$${OSAC_CHART_OCI_VERSION}"} \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--namespace $(NS) --create-namespace \
		--set-string global.osacDeploymentId=$(NS)/osac \
		$(if $(DOMAIN),--set service.externalHostname=fulfillment-api-$(NS).$(DOMAIN) --set service.internalHostname=fulfillment-internal-api-$(NS).$(DOMAIN) --set global.clusterDomain=$(DOMAIN) --set ui.auth.oidcIssuerURL=https://keycloak-keycloak.$(DOMAIN)/realms/osac --set ui.externalHostname=$(UI_HOSTNAME)) \
		$(INSTANCE_HELM_ARGS) \
		$(INGRESS_DRIVER_HELM_ARGS) \
		$${ARGV[@]+"$${ARGV[@]}"} $(OSAC_HELM_FORCE_CONFLICTS) $(REMOTE_CLUSTER_HELM_ARGS) \
		$(INSTALL_HELM_TARGET) --wait --timeout 40m & helm_pid=$$!; \
	while kill -0 $${helm_pid} 2>/dev/null; do \
		if [ -n "$${bridge_pid}" ] && ! kill -0 $${bridge_pid} 2>/dev/null; then \
			if wait $${bridge_pid}; then \
				bridge_pid=""; \
			else \
				echo "ERROR: the gateway bridge failed; in-cluster callers cannot reach the APIs through the selectorless Services" >&2; \
				kill $${helm_pid} 2>/dev/null || true; \
				rc=1; \
				bridge_pid=""; \
			fi; \
		fi; \
		sleep 10; \
	done; \
	wait $${helm_pid} || rc=$$?; \
	if [ -n "$${bridge_pid}" ] && [ "$${rc}" -ne 0 ]; then \
		kill $${bridge_pid} 2>/dev/null || true; \
		echo "ERROR: helm failed; stopping the gateway bridge discovery loop" >&2; \
		wait $${bridge_pid} 2>/dev/null || true; \
		bridge_pid=""; \
	fi; \
	if [ -n "$${bridge_pid}" ]; then \
		wait $${bridge_pid} || { echo "ERROR: the gateway bridge failed; in-cluster callers cannot reach the APIs through the selectorless Services" >&2; rc=1; }; \
	fi; \
	if [ "$(INGRESS_DRIVER)" != "gatewayapi" ]; then \
		cleanup_bridge_slices; \
	fi; \
	if [ "$$rc" -eq 0 ] && [ "$(INGRESS_DRIVER)" = "gatewayapi" ] && [ "$(PLATFORM)" != "kind" ]; then \
		bash scripts/gateway-bridge.sh "$(NS)" "$(GATEWAY_NAMESPACE)" "$(GATEWAY_NAME)-$(GATEWAY_CLASS_NAME)" 300 \
		|| { echo "ERROR: the post-helm bridge refresh failed; the bridge EndpointSlices may be missing" >&2; rc=1; }; \
	fi; \
	exit $$rc
.PHONY: uninstall-osac
uninstall-osac: validate-ns ## Uninstall OSAC instance (PLATFORM= PROFILE= NS= required)
	# The aap subchart's pre-delete deprovision hook (activeDeadlineSeconds
	# 1800) and the db-drop post-delete hook (300s) both run inside this
	# uninstall, and helm blocks on hooks: the timeout must exceed their
	# combined deadlines (2100s) with margin, or the hook is orphaned
	# mid-flight while helm has already given up.
	# The gateway bridge EndpointSlices of a gatewayapi install are applied by
	# scripts/gateway-bridge.sh with the installer's credentials, not by helm, so
	# they survive the release uninstall and must be removed explicitly or a
	# stale bridge breaks the next install. Read the driver from the release
	# BEFORE uninstalling (the release is gone afterwards), keep the default
	# envoy/kind path free of any oc dependency, and fail loudly instead of
	# silently skipping when gatewayapi cleanup is required but oc is missing.
	@values_out=""; values_rc=0; \
	values_out=$$(helm get values osac --namespace $(NS) -o json 2>&1) || values_rc=$$?; \
	if [ $$values_rc -eq 0 ]; then \
		if echo "$$values_out" | grep -q '"driver":"gatewayapi"'; then driver=gatewayapi; else driver=; fi; \
	elif echo "$$values_out" | grep -qi 'no release\|not found'; then \
		driver=; \
	else \
		echo "ERROR: could not read the osac release values; not uninstalling blind: $$values_out" >&2; exit 1; \
	fi; \
	helm uninstall osac --namespace $(NS) --ignore-not-found --timeout 40m; \
	if [ "$$driver" = "gatewayapi" ]; then \
		if command -v oc >/dev/null 2>&1; then \
			oc delete endpointslice -n $(NS) fulfillment-api-gateway fulfillment-internal-api-gateway --ignore-not-found; \
		else \
			echo "ERROR: the release used the gatewayapi driver but oc is not available; remove the bridge EndpointSlices manually:" >&2; \
			echo "  oc delete endpointslice -n $(NS) fulfillment-api-gateway fulfillment-internal-api-gateway" >&2; \
			exit 1; \
		fi; \
	fi

##@ Entity: Dev Stack (kind PROFILE=dev-full only)

.PHONY: kind-prepare-fedora-image
kind-prepare-fedora-image: ## Build/cache the Mac dev-full Fedora disk and load it for CDI
ifneq ($(PLATFORM)/$(PROFILE)/$(HOST_IS_MAC_ARM),kind/dev-full/true)
	@echo "ERROR: kind-prepare-fedora-image requires Mac ARM64 PLATFORM=kind PROFILE=dev-full" >&2; exit 1
else
	$(KIND_RUNTIME_ENV) bash scripts/dev-full/build-fedora-image.sh $(KIND_CLUSTER_NAME) $(KIND_FEDORA_IMAGE)
endif

.PHONY: install-devstack
install-devstack: validate-inputs helm-devstack-deps ## Install dev-full extras: KubeVirt/CDI/Multus + AWX + UI Gateway route + seeded catalog
ifneq ($(PLATFORM)/$(PROFILE),kind/dev-full)
	@echo "ERROR: install-devstack requires PLATFORM=kind PROFILE=dev-full" >&2; exit 1
endif
	@case "$(HELM_MAJOR)" in 3|4) ;; *) echo "ERROR: install-devstack requires Helm 3 or 4; could not detect a supported Helm version" >&2; exit 1;; esac
	$(if $(DEVSTACK_CLUSTER_CHECK),$(DEVSTACK_CLUSTER_CHECK) $(KIND_KUBECTL_TARGET))
ifeq ($(HOST_IS_MAC_ARM),true)
	$(MAKE) kind-prepare-fedora-image
endif
  # Pre-install: node-level CNI setup (requires host container runtime access)
	$(KIND_RUNTIME_ENV) scripts/dev-full/install-virt-node-setup.sh $(KIND_CLUSTER_NAME)
ifeq ($(HELM_MAJOR),4)
	@if helm plugin list | awk '$$1 == "osac-dev-full-awx-image" { found=1 } END { exit !found }'; then \
		helm plugin uninstall osac-dev-full-awx-image; \
	fi
	helm plugin install scripts/dev-full/helm-post-renderer
endif
	# Helm install: operators + AWX + UI Gateway route + seeding
	helm upgrade --install osac-devstack charts/osac-devstack \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--namespace $(NS) --create-namespace \
		--set osacNamespace=$(NS) \
		--set kindClusterName=$(KIND_CLUSTER_NAME) \
		--set ui.enabled=true \
		$(DEVSTACK_HELM_ARGS) \
		--post-renderer $(DEV_FULL_HELM_POST_RENDERER) \
		$(DEVSTACK_HELM_APPLY_ARGS) \
		$(INSTALL_HELM_TARGET) --wait --timeout 30m

##@ Composite

# A composite goal runs the gate in its first phase, then its phase
# sub-makes repeat the same renders and chart-dependency builds for the
# same values. A sub-make that receives these -o flags skips that
# duplicate work. The flags skip only the gate targets themselves: each
# phase keeps its own chart-dependency and OCI-ref prerequisites, and the
# parent gate already made the namespace check for the same NS.
VALIDATED_SKIP_GATE := -o validate-inputs -o validate-osac-inputs

.PHONY: install
ifeq ($(DRY_RUN),1)
install: install-dry-run ## Render full install manifests without cluster changes (DRY_RUN=1)
else ifeq ($(PROFILE),dev-full)
ifeq ($(HOST_IS_MAC_ARM),true)
install: validate-osac-inputs install-infra ## Full ARM64 Mac install: infra + local images + osac + dev stack
	$(MAKE) kind-build-load-images PLATFORM=kind PROFILE=dev-full NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) $(VALIDATED_SKIP_GATE) install-osac PLATFORM=kind PROFILE=dev-full NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
	$(MAKE) $(VALIDATED_SKIP_GATE) install-devstack PLATFORM=kind PROFILE=dev-full NS=$(NS) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) CONTAINER_TOOL=$(CONTAINER_TOOL)
else
install: validate-osac-inputs install-infra install-osac install-devstack ## Full install: infra + osac (+ dev stack for dev-full)
endif
else
install: validate-osac-inputs install-infra install-osac ## Full install: infra + osac (PLATFORM= PROFILE= required)
endif
# Under `make -j install` prerequisites with no dependency edge run in
# parallel, so install-infra's namespace creation and readiness waits could
# start while validate-osac-inputs is still rejecting a missing AAP license
# or a non-https remote address. install-osac has to follow install-infra
# too: its chart looks up the NetBox token Secret, which the infra seed hook
# creates before install-infra's own upgrade returns (--wait-for-jobs), so
# in parallel the osac upgrade could render before the Secret exists and
# fail after the namespace and license Secret were written. install-devstack
# follows install-osac for the same reason the composite recipe runs it
# last: its cluster check and node setup need the Kind cluster, which
# install-infra creates, and its seeded catalog and UI route belong to the
# installed OSAC instance. Order only the composite goal: standalone
# `make install-infra` still needs no license, standalone
# `make install-osac` keeps no edge to install-infra, standalone
# `make install-devstack` keeps no edge to the other targets, and
# DRY_RUN=1 maps install to install-dry-run, which does no cluster change.
ifneq ($(DRY_RUN),1)
ifneq ($(filter install,$(MAKECMDGOALS)),)
install-infra: validate-osac-inputs
install-osac: install-infra
install-devstack: install-osac
endif
endif
# NETBOX_SEED_WILL_RUN trusts the seed hook whenever install-infra is a goal,
# not only when it runs before install-osac. An explicit
# `make install-osac install-infra` (or `make -j install-infra install-osac`)
# would otherwise run install-osac first or beside install-infra, so the gate
# would accept the token the hook has not created yet and the osac upgrade
# would fail after the namespace and license Secret were written. Order
# install-osac after install-infra whenever both are goals; the composite
# `install` goal already has this edge above, and each target alone keeps its
# standalone behavior. DRY_RUN does not change these targets, so the edge
# applies under it too.
#
# The paired goals also need install-infra to wait for validate-osac-inputs:
# under `make -j install-osac install-infra` install-infra's own prerequisite
# is only the shared gate, so it could create its namespaces and run its
# readiness waits while validate-osac-inputs is still rejecting a missing AAP
# license or a non-https remote address. The composite `install` goal has the
# same edge above; a standalone `make install-infra` stays license-free.
ifneq ($(and $(filter install-infra,$(MAKECMDGOALS)),$(filter install-osac,$(MAKECMDGOALS))),)
install-infra: validate-osac-inputs
install-osac: install-infra
endif

.PHONY: install-dry-run
install-dry-run: validate-ns validate-remote-cluster-identifiers helm-deps validate-osac-chart-oci-ref ## Render every release in make install without connecting to a cluster
ifeq ($(PLATFORM),kind)
	helm template cert-manager oci://quay.io/jetstack/charts/cert-manager \
		--version $(CERT_MANAGER_VERSION) --namespace cert-manager \
		--set crds.enabled=true
	helm template trust-manager oci://quay.io/jetstack/charts/trust-manager \
		--version v0.22.0 --namespace cert-manager \
		--set defaultPackage.enabled=false
	helm template envoy-gateway oci://docker.io/envoyproxy/gateway-helm \
		--version v1.6.5 --namespace envoy-gateway
	helm template strimzi-cluster-operator oci://quay.io/strimzi-helm/strimzi-kafka-operator \
		--version 1.1.0 --namespace osac-kafka
	helm template osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		-f $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		$(INFRA_HELM_ARGS) --set fakeCrds.enabled=$(KIND_FAKE_CRDS) \
		$(OIDC_IDP_CA_HELM_ARGS)
else
	helm template osac-deps $(DEPS_CHART) \
		--namespace osac-deps \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set lvms.channel=stable-$(DRY_RUN_OCP_VERSION) \
		$(INFRA_HELM_ARGS)
	helm template osac-infra $(INFRA_CHART) \
		--namespace osac-infra \
		--values $(INFRA_VALUES) $${INFRA_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set lvms.channel=stable-$(DRY_RUN_OCP_VERSION) \
		--set keycloak.hostname=https://keycloak-keycloak.$(DRY_RUN_CLUSTER_DOMAIN) \
		--set keycloak.route.hostname=keycloak-keycloak.$(DRY_RUN_CLUSTER_DOMAIN) \
		--set keycloak.uiUrl=https://osac-ui-$(NS).$(DRY_RUN_CLUSTER_DOMAIN) \
		--set "bundledVault.keycloakIssuerUrl=https://keycloak-keycloak.$(DRY_RUN_CLUSTER_DOMAIN)/realms/osac" \
		--set gatewayapi.gatewayClassName=$(GATEWAY_CLASS_NAME) \
		$(INFRA_HELM_ARGS) \
		$(OIDC_IDP_CA_HELM_ARGS)
endif
	source scripts/lib.sh && split_argv EXTRA_HELM_ARGS "$${EXTRA_HELM_ARGS}" && reject_gatewayapi_object_assign && \
	helm template osac "$${OSAC_CHART_OCI_REF:-$(OSAC_CHART)}" $${OSAC_CHART_OCI_VERSION:+--version "$${OSAC_CHART_OCI_VERSION}"} \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--namespace $(NS) \
		--set-string global.osacDeploymentId=$(NS)/osac \
		$(if $(filter openshift,$(PLATFORM)),--set service.externalHostname=fulfillment-api-$(NS).$(DRY_RUN_CLUSTER_DOMAIN) --set service.internalHostname=fulfillment-internal-api-$(NS).$(DRY_RUN_CLUSTER_DOMAIN) --set global.clusterDomain=$(DRY_RUN_CLUSTER_DOMAIN) --set ui.auth.oidcIssuerURL=https://keycloak-keycloak.$(DRY_RUN_CLUSTER_DOMAIN)/realms/osac --set ui.externalHostname=osac-ui-$(NS).$(DRY_RUN_CLUSTER_DOMAIN)) \
		$(INSTANCE_HELM_ARGS) \
		$(INGRESS_DRIVER_HELM_ARGS) \
		$${ARGV[@]+"$${ARGV[@]}"} \
		$(REMOTE_CLUSTER_HELM_ARGS)
ifeq ($(PROFILE),dev-full)
	helm dependency build charts/osac-devstack
	helm template osac-devstack charts/osac-devstack \
		--namespace $(NS) \
		-f $(INSTANCE_VALUES) $${INSTANCE_VALUES_EXTRA} \
		--set osacNamespace=$(NS) \
		--set kindClusterName=$(KIND_CLUSTER_NAME) \
		--set ui.enabled=true \
		$(DEVSTACK_HELM_ARGS)
endif

# The parse-time guard above pins PLATFORM=openshift PROFILE=vmaas-ci for
# this goal, and the two phase sub-makes pin the same pair. The gate above
# therefore already rendered every chart for the same values, input
# overrides and remote-cluster arguments, so the phases pass
# VALIDATED_SKIP_GATE and skip their own copies instead of repeating those
# renders. The namespace check is covered by the parent gate too (both
# phases receive the same NS it validated), and the phases' other
# prerequisites (chart dependencies, OCI-ref checks) stay in force.

.PHONY: install-multicluster
install-multicluster: validate-inputs validate-remote-cluster-render ## Prepare a VMaaS workload cluster, then install OSAC on management in remote mode
	# Paths stay out of these errors: a local path can carry user or
	# customer names, and this output reaches terminals and CI logs. The
	# readability checks below do not prove a kubeconfig parses, and oc
	# names the file in its own error, so every oc call here discards
	# stderr and leaves a value-free failure message as the diagnostic.
	@test -r "$${KUBECONFIG}" || { echo "ERROR: KUBECONFIG is not readable; check the path you supplied" >&2; exit 1; }
	@test -r "$${REMOTE_KUBECONFIG}" || { echo "ERROR: REMOTE_KUBECONFIG is not readable; check the path you supplied" >&2; exit 1; }
	@test -f "$${AAP_LICENSE_FILE}" || { echo "ERROR: AAP_LICENSE_FILE not found; check the path you supplied" >&2; exit 1; }
	@test -r "$${AAP_LICENSE_FILE}" || { echo "ERROR: AAP_LICENSE_FILE is not readable; check the permissions on the path you supplied" >&2; exit 1; }
	@if [ -n "$${REMOTE_API_ADDRESS}" ]; then case "$${REMOTE_API_ADDRESS}" in https://*) ;; *) echo "ERROR: REMOTE_API_ADDRESS must use https://" >&2; exit 1 ;; esac; fi
	@oc --kubeconfig "$${KUBECONFIG}" get clusterversion version >/dev/null $(OC_QUERY_STDERR) \
		|| { echo "ERROR: could not reach the cluster in KUBECONFIG. Is oc logged in?" >&2; exit 1; }
	@oc --kubeconfig "$${REMOTE_KUBECONFIG}" get clusterversion version >/dev/null $(OC_QUERY_STDERR) \
		|| { echo "ERROR: could not reach the cluster in REMOTE_KUBECONFIG. Is oc logged in?" >&2; exit 1; }
	@for entry in "KUBECONFIG:$${KUBECONFIG}" "REMOTE_KUBECONFIG:$${REMOTE_KUBECONFIG}"; do \
		var="$${entry%%:*}"; kubeconfig="$${entry#*:}"; \
		if [ "$$(oc --kubeconfig "$$kubeconfig" auth can-i '*' '*' $(OC_QUERY_STDERR))" != yes ]; then \
			echo "ERROR: cluster-admin access is required for the cluster in $${var}" >&2; exit 1; \
		fi; \
	done
	@hub_api="$$(oc --kubeconfig "$${KUBECONFIG}" config view --minify -o jsonpath='{.clusters[0].cluster.server}' $(OC_QUERY_STDERR) || true)"; \
	remote_api="$$(oc --kubeconfig "$${REMOTE_KUBECONFIG}" config view --minify -o jsonpath='{.clusters[0].cluster.server}' $(OC_QUERY_STDERR) || true)"; \
	if [ -z "$$hub_api" ] || [ -z "$$remote_api" ]; then \
		echo "ERROR: could not read the API server endpoint from KUBECONFIG or REMOTE_KUBECONFIG. Is oc logged in?" >&2; exit 1; \
	fi; \
	if [ "$$hub_api" = "$$remote_api" ]; then \
		echo "ERROR: KUBECONFIG and REMOTE_KUBECONFIG must specify different API server endpoints" >&2; exit 1; \
	fi
	$(MAKE) prepare-remote-cluster NS=$(NS) \
		REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" \
		REMOTE_STORAGE_CLASS="$(REMOTE_STORAGE_CLASS)" \
		EVPN_VALUES="$(INFRA_VALUES)"
	$(MAKE) $(VALIDATED_SKIP_GATE) install-infra PLATFORM=openshift PROFILE=vmaas-ci NS=$(NS) \
		KUBECONFIG="$${KUBECONFIG}" \
		INFRA_VALUES_EXTRA="$${INFRA_VALUES_EXTRA}"
	$(MAKE) $(VALIDATED_SKIP_GATE) install-osac PLATFORM=openshift PROFILE=vmaas-ci NS=$(NS) \
		KUBECONFIG="$${KUBECONFIG}" \
		REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" \
		REMOTE_API_ADDRESS="$${REMOTE_API_ADDRESS}" \
		EXTRA_HELM_ARGS="$${EXTRA_HELM_ARGS}"

# prepare-remote-cluster renders the workload-cluster charts from the raw
# infra values only: setup-remote-cluster.sh passes -f $(INFRA_VALUES) and
# --set osacNamespace, without INFRA_VALUES_EXTRA or INFRA_HELM_ARGS, and it
# does so after provisioning LVMS/CNV and waiting for readiness. Render the
# same releases with the same inputs first, so a values failure the parent
# gate masks (an override that corrects a base value) still stops the flow
# before any cluster change.
# NS reaches the osac-infra render as recipe text (--set osacNamespace=$(NS)),
# so validate it first, as every other target interpolating NS does; this
# holds when the goal is invoked directly or in parallel as well.
.PHONY: validate-remote-cluster-render
validate-remote-cluster-render: validate-ns helm-infra-deps ## Render the workload-cluster charts as prepare-remote-cluster will
	@source scripts/lib.sh && render_chart_offline osac-deps $(DEPS_CHART) \
		-f $(INFRA_VALUES) \
	|| { echo "ERROR: invalid installer inputs for the workload-cluster osac-deps render; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }
	@source scripts/lib.sh && render_chart_offline osac-infra $(INFRA_CHART) \
		-f $(INFRA_VALUES) \
		--set osacNamespace=$(NS) \
	|| { echo "ERROR: invalid installer inputs for the workload-cluster osac-infra render; no cluster changes were made. Fix the values reported above and retry." >&2; exit 1; }

.PHONY: prepare-remote-cluster
prepare-remote-cluster: validate-ns helm-infra-deps ## Prepare the remote VMaaS workload cluster without changing management
	@test -r "$${REMOTE_KUBECONFIG}" || { echo "ERROR: REMOTE_KUBECONFIG is not readable; check the path you supplied" >&2; exit 1; }
	@oc --kubeconfig "$${REMOTE_KUBECONFIG}" get clusterversion version >/dev/null $(OC_QUERY_STDERR) \
		|| { echo "ERROR: could not reach the cluster in REMOTE_KUBECONFIG. Is oc logged in?" >&2; exit 1; }
	REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" \
	REMOTE_STORAGE_CLASS="$(REMOTE_STORAGE_CLASS)" \
	EVPN_VALUES="$(EVPN_VALUES)" \
	INSTALLER_NAMESPACE="$(NS)" \
	bash scripts/setup-remote-cluster.sh prepare

.PHONY: uninstall
uninstall: uninstall-osac uninstall-infra ## Full uninstall: osac + infra (PLATFORM= PROFILE= required)

##@ vcluster

# The long-lived outer cluster a CI machine runs once: the full-ci
# infrastructure (install-infra) plus the shared AAP instance. The AAP
# instance is the one shared component install-infra does not create (it
# deploys the operator only), and every vcluster run's config-as-code and
# provisioning jobs launch through it, so the outer prep deploys the osac-aap
# component chart with its bootstrap and API-token hooks: release osac-aap in
# the NS the runs expect, creating the osac-aap route and the
# osac-aap-api-token secret the run scripts read. Run once per cluster;
# `make vcluster-up` layers the per-run vclusters on top.
OUTER_AAP_CHART := ../osac-aap/charts/aap

.PHONY: install-outer
install-outer: install-infra ## Prepare the long-lived outer cluster for vcluster runs (PLATFORM=openshift PROFILE=full-ci NS= AAP_LICENSE_FILE= required)
	oc create namespace $(NS) --dry-run=client -o yaml | oc apply -f -
	# The remote-access identity install-osac's stage-remote-cluster-secret
	# mints a token for: setup-remote-cluster.sh creates the ServiceAccount
	# and its cluster access on the outer cluster, once, here. The outer
	# cluster is this target's own target, so its kubeconfig is the ambient
	# KUBECONFIG the caller runs install-outer with. SKIP_PREREQUISITES:
	# install-infra already deployed LVMS and CNV on the outer cluster, and
	# the script's LVMCluster create is rejected as a duplicate.
	REMOTE_KUBECONFIG="$${KUBECONFIG}" \
	REMOTE_STORAGE_CLASS="$(REMOTE_STORAGE_CLASS)" \
	EVPN_VALUES="$(EVPN_VALUES)" \
	INSTALLER_NAMESPACE="$(NS)" \
	SKIP_PREREQUISITES=true \
	bash scripts/setup-remote-cluster.sh prepare
	oc create secret generic config-as-code-manifest-ig \
		--from-file=license.zip="$${AAP_LICENSE_FILE}" \
		-n $(NS) --dry-run=client -o yaml | oc apply --server-side -f -
	oc label secret config-as-code-manifest-ig \
		osac.openshift.io/project=osac-aap \
		-n $(NS) --overwrite
	helm upgrade --install osac-aap $(OUTER_AAP_CHART) \
		--namespace $(NS) --create-namespace \
		--set aap.instance.routeCiCert.enabled=true \
		$(EXTRA_HELM_ARGS) \
		$(INSTALL_HELM_TARGET) --wait --wait-for-jobs --timeout 60m

# Per-run vcluster lifecycle on the shared outer OpenShift cluster. The goals
# delegate to scripts/vcluster/ (the run setup and teardown live there); RUN,
# SUITE, REMOTE_KUBECONFIG, CLUSTER_DOMAIN, AAP_CONTROLLER_URL and
# VCLUSTER_OUT_DIR reach the scripts through the environment, and the
# parse-time gate above has already validated RUN, REMOTE_KUBECONFIG and
# CLUSTER_DOMAIN. SUITE selects the per-suite values layer
# (values/vcluster-ci/<suite>.yaml) the run installs with.
VCLUSTER_RUN_SCRIPT := scripts/vcluster/vcluster-run.sh

.PHONY: vcluster-up
vcluster-up: SUITE ?= vmaas
vcluster-up: ## Create a run's vcluster and its outer-cluster share (RUN= SUITE= REMOTE_KUBECONFIG= CLUSTER_DOMAIN= required)
	RUN="$(RUN)" SUITE="$(SUITE)" \
	REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" CLUSTER_DOMAIN="$${CLUSTER_DOMAIN}" \
	AAP_CONTROLLER_URL="$${AAP_CONTROLLER_URL:-}" VCLUSTER_OUT_DIR="$${VCLUSTER_OUT_DIR:-}" \
	VCLUSTER_EXTRA_VALUES="$${VCLUSTER_EXTRA_VALUES:-}" AAP_INSTANCE="$${AAP_INSTANCE:-osac-aap}" \
	KUBECONFIG= \
	bash $(VCLUSTER_RUN_SCRIPT) up "$(RUN)"

.PHONY: vcluster-down
vcluster-down: ## Tear a run's vcluster and its outer-cluster share down (RUN= REMOTE_KUBECONFIG= CLUSTER_DOMAIN= required)
	RUN="$(RUN)" \
	REMOTE_KUBECONFIG="$${REMOTE_KUBECONFIG}" CLUSTER_DOMAIN="$${CLUSTER_DOMAIN}" \
	VCLUSTER_OUT_DIR="$${VCLUSTER_OUT_DIR:-}" \
	KUBECONFIG= \
	bash $(VCLUSTER_RUN_SCRIPT) down "$(RUN)"

.PHONY: vcluster-test-scripts
vcluster-test-scripts: ## Check the vcluster lifecycle scripts with command stubs
	python3 scripts/vcluster/test-vcluster.py
.PHONY: vcluster-render-test
vcluster-render-test: helm-osac-deps ## Check the vcluster-ci renders: remote KafkaUsers, remote Routes and suite layers
	uv run --project .. python scripts/test-vcluster-render.py

.PHONY: vcluster-test
vcluster-test: vcluster-test-scripts vcluster-render-test ## Run every vcluster check (stubs + renders)

##@ Entity: Test

# The integration installs must run the PR's metering-service image: the
# released one still requires the FULFILLMENT_* environment variables this
# chart no longer sets, so it crash-loops before the tests can run. Metering
# is not under test in these suites; it only has to start.
METERING_IT_IMAGE := localhost/metering-service:it
METERING_IT_IMAGE_ARGS := --set metering.image.repository=localhost/metering-service --set metering.image.tag=it --set metering.image.pullPolicy=Never

.PHONY: test-platform-images
test-platform-images: validate-ns ## Build and load the API, metering and operator images used by integration suites
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/fulfillment-service:it -f ../fulfillment-service/Containerfile ..)
	$(call kind-load-image,localhost/fulfillment-service:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)
	$(call kind-load-image,$(METERING_IT_IMAGE))
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)

BMF_IT_IMAGE := localhost/bmf-operator:it
BMF_TEST_PHASES := $(filter bmf bmf-netbox,$(SUITE))
ifeq ($(SUITE)/$(BMF_NETBOX_TEST),bmf/true)
BMF_TEST_PHASES += bmf-netbox
endif

.PHONY: bmf-test-images
bmf-test-images: ## Build images for the BMF Kind suites (SUITE=bmf|bmf-netbox)
ifeq ($(BMF_TEST_PHASES),)
	$(error bmf-test-images requires SUITE=bmf or SUITE=bmf-netbox)
endif
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(BMF_IT_IMAGE) -f ../bare-metal-fulfillment-operator/Containerfile ..)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)

.PHONY: test
test: validate-ns ## Run integration tests (SUITE= required: all|fulfillment|compute-storage|operator|bmf|bmf-netbox|caas)
ifeq ($(SUITE),caas)
# The suite supplies its defaults when the installer selected the kubeconfig.
ifeq ($(KUBECONFIG_DEFAULTED),true)
	env -u KUBECONFIG $(MAKE) -C ../tests/integration/caas test
else
	kubeconfig="$$(python3 -c 'import os; print(os.pathsep.join(os.path.join(os.getcwd(), p) if p else p for p in os.environ["KUBECONFIG"].split(os.pathsep)))')"; \
	$(MAKE) -C ../tests/integration/caas test KUBECONFIG="$$kubeconfig"
endif
endif
ifeq ($(SUITE),all)
	$(MAKE) test SUITE=fulfillment
	$(MAKE) test SUITE=operator
	$(MAKE) test SUITE=bmf
endif
ifneq ($(filter $(SUITE),fulfillment fulfillment-prepare compute-storage),)
ifneq ($(strip $(FULFILLMENT_IT_REPORT_DIR)),)
# A reused local output directory must not retain old reports for phases a failed run never reaches.
	rm -f $(foreach phase,$(if $(filter fulfillment fulfillment-prepare,$(SUITE)),service-only networking-operator bmaas-disabled) compute-storage,"$(abspath $(FULFILLMENT_IT_REPORT_DIR)/$(phase).json)")
endif
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
# Same contract for the JUnit phase reports CI merges into one junit.xml.
	rm -f $(foreach phase,$(if $(filter fulfillment fulfillment-prepare,$(SUITE)),service-only networking-operator bmaas-disabled) compute-storage,"$(abspath $(JUNIT_REPORT_DIR)/$(phase).xml)")
endif
ifneq ($(filter $(SUITE),fulfillment fulfillment-prepare),)
ifeq ($(MCP_TEST_ENABLED),true)
	KUBECONFIG="$$KIND_KUBECONFIG" MCP_RESOURCE_URL="$(MCP_TEST_URL)/" \
		python3 scripts/prepare-mcp-scope-regression.py $(KIND_CLUSTER_NAME)
	$(MAKE) install-infra PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS)
endif
endif
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
# Same contract for the JUnit phase reports CI merges into one junit.xml.
	rm -f $(foreach phase,$(if $(filter fulfillment,$(SUITE)),service-only networking-operator bmaas-disabled) compute-storage,"$(abspath $(JUNIT_REPORT_DIR)/$(phase).xml)")
endif
# Exercise event-driven reconciliation without full synchronization in every test phase.
	cd ../fulfillment-service && go test -race ./it/testdata/computestorageaap
	$(MAKE) test-platform-images
endif
ifneq ($(filter $(SUITE),fulfillment fulfillment-service-only),)
	$(if $(filter fulfillment-service-only,$(SUITE)),$(call clear-fulfillment-reports,service-only))
# OSAC and BMF CRDs come from the installed charts. Only HostedCluster is external.
# No operator runs in this phase: the specs report networking and tenant status
# through the private API as the operator's feedback controllers would, so a
# running operator would race them. The networking-operator phase covers it.
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(FULFILLMENT_SERVICE_ONLY_VALUES)"
	kubectl apply --server-side --field-manager=helm --force-conflicts \
		-f ../fulfillment-service/it/crds/hostedclusters.hypershift.openshift.io.yaml
	cd ../fulfillment-service && KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT="$(FULFILLMENT_IT_HTTPS_PORT)" IT_MCP_DEPLOYED_URL="$(MCP_TEST_URL)" IT_MCP_SCOPE_UPGRADE=true $(GINKGO) run $(FULFILLMENT_SERVICE_ONLY_ARGS)
endif
ifneq ($(filter $(SUITE),fulfillment fulfillment-networking),)
	$(if $(filter fulfillment-networking,$(SUITE)),$(call clear-fulfillment-reports,networking-operator))
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set service.enabled=true --set service.images.service.repository=localhost/fulfillment-service --set service.images.service.tag=it --set service.images.service.pullPolicy=Never --set service.controller.sync=false --set operator.enabled=true --set operator.image.repository=localhost/osac-operator --set operator.image.tag=it --set operator.image.pullPolicy=Never --set operator.controllers.tenant=false --set operator.controllers.storage=false --set operator.controllers.volume=false --set operator.controllers.networking=true --set operator.controllers.computeInstance=false --set operator.controllers.clusterOrder=false --set operator.networkManagers.enabled=false --set global.services.bmaas.enabled=false --set global.services.maas.enabled=false --set global.networking.provisioningEnabled=false --set global.quota.enabled=true $(METERING_IT_IMAGE_ARGS)"
	cd ../fulfillment-service && KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT="$(FULFILLMENT_IT_HTTPS_PORT)" $(GINKGO) run $(call fulfillment-json-report,networking-operator) $(call junit-report,networking-operator) --timeout $(or $(FULFILLMENT_GINKGO_TIMEOUT),30m) --label-filter 'networking-operator' it
endif
ifneq ($(filter $(SUITE),fulfillment fulfillment-bmaas-disabled),)
	$(if $(filter fulfillment-bmaas-disabled,$(SUITE)),$(call clear-fulfillment-reports,bmaas-disabled))
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set service.images.service.repository=localhost/fulfillment-service --set service.images.service.tag=it --set service.images.service.pullPolicy=Never --set service.controller.sync=false --set global.services.bmaas.enabled=false --set operator.enabled=false --set global.networking.provisioningEnabled=false --set global.quota.enabled=true $(METERING_IT_IMAGE_ARGS)"
	cd ../fulfillment-service && KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT="$(FULFILLMENT_IT_HTTPS_PORT)" IT_TEST_SUITE=bmaas-disabled $(GINKGO) run $(call fulfillment-json-report,bmaas-disabled) $(call junit-report,bmaas-disabled) --timeout $(or $(FULFILLMENT_GINKGO_TIMEOUT),1h) --focus 'Service enablement' it
endif
ifneq ($(filter $(SUITE),fulfillment compute-storage fulfillment-compute-storage),)
	$(if $(filter fulfillment-compute-storage,$(SUITE)),$(call clear-fulfillment-reports,compute-storage))
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set service.enabled=true --set service.images.service.repository=localhost/fulfillment-service --set service.images.service.tag=it --set service.images.service.pullPolicy=Never --set service.controller.sync=false --set operator.enabled=true --set operator.image.repository=localhost/osac-operator --set operator.image.tag=it --set operator.image.pullPolicy=Never --set operator.controllers.tenant=false --set operator.controllers.storage=true --set operator.controllers.volume=false --set operator.controllers.networking=false --set operator.controllers.computeInstance=true --set operator.controllers.clusterOrder=false --set operator.networkManagers.enabled=false --set-string operator.aap.url=http://compute-storage-aap.$(NS).svc.cluster.local:8080/api --set operator.aap.statusPollInterval=1s --set global.services.bmaas.enabled=false --set global.services.maas.enabled=false --set global.networking.provisioningEnabled=false --set global.quota.enabled=true $(METERING_IT_IMAGE_ARGS)"
	cd ../fulfillment-service && KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT="$(FULFILLMENT_IT_HTTPS_PORT)" IT_TEST_SUITE=compute-storage $(GINKGO) run $(call fulfillment-json-report,compute-storage) $(call junit-report,compute-storage) --timeout $(or $(FULFILLMENT_GINKGO_TIMEOUT),30m) --label-filter 'compute-storage' it
endif
ifeq ($(SUITE),operator)
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
# A reused local output directory must not retain old reports for phases a failed run never reaches.
	rm -f "$(abspath $(JUNIT_REPORT_DIR)/operator.xml)" "$(abspath $(JUNIT_REPORT_DIR)/networkclass.xml)"
endif
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)
	$(call kind-load-image,$(METERING_IT_IMAGE))
	# The AAP base URL is test configuration, not a credential: the bearer
	# token is never logged. It is set inline, like the compute-storage phase
	# above, so the operator phase needs no extra values file.
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set global.ingressDriver= --set operator.image.repository=localhost/osac-operator --set operator.image.tag=it --set operator.image.pullPolicy=Never --set operator.fulfillment.serverAddress= --set service.enabled=false --set hubAccess.enabled=false --set validation.enabled=false --set global.fulfillmentTrust.enabled=false --set global.networking.provisioningEnabled=false --set-string operator.aap.url=http://osac-aap-recorder.$(NS).svc.cluster.local:8080/api --set operator.aap.statusPollInterval=1s $(METERING_IT_IMAGE_ARGS)"
	cd ../osac-operator && IT_TEST_SUITE=operator $(GINKGO) run $(call junit-report,operator) --timeout 30m -v test/integration
ifeq ($(PLATFORM),kind)
	cd ../osac-operator && KUBECONFIG="$$KIND_KUBECONFIG" \
		OSAC_TEST_KIND_CONTEXT="kind-$(KIND_CLUSTER_NAME)" OSAC_TEST_VENDOR_CSI_TLS=1 \
		OSAC_TEST_OPERATOR_IMAGE=localhost/osac-operator:it \
		go test -v ./test/integration -run '^TestVASTNFSCSI(Operator|Transport)$$' -count=1
endif
	# Provisioning-enabled phase: the operator resolves NetworkClass manager
	# registrations (chart-rendered netris and cudn_evpn), which
	# it skips when provider networking is disabled. No AAP is needed.
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set global.ingressDriver= --set operator.image.repository=localhost/osac-operator --set operator.image.tag=it --set operator.image.pullPolicy=Never --set operator.fulfillment.serverAddress= --set service.enabled=false --set hubAccess.enabled=false --set validation.enabled=false --set global.fulfillmentTrust.enabled=false --set global.networking.provisioningEnabled=true --set global.networking.fabricManager=netris --set global.networking.k8sManager=cudn_evpn $(METERING_IT_IMAGE_ARGS)"
	cd ../osac-operator && $(GINKGO) run $(call junit-report,networkclass) --timeout 15m -v --label-filter 'networkclass' test/integration
endif
ifneq ($(BMF_TEST_PHASES),)
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
	rm -f $(foreach phase,$(BMF_TEST_PHASES),"$(abspath $(JUNIT_REPORT_DIR)/$(phase).xml)")
endif
# Parallel CI jobs have already loaded the build job's images into Kind.
ifneq ($(BMF_TEST_IMAGES_PRELOADED),true)
	$(MAKE) bmf-test-images
	$(call kind-load-image,$(BMF_IT_IMAGE))
	$(call kind-load-image,$(METERING_IT_IMAGE))
endif
	kubectl apply --server-side --force-conflicts -f ../bare-metal-fulfillment-operator/test/crds/
endif
ifeq ($(SUITE),bmf)
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
	rm -f "$(abspath $(JUNIT_REPORT_DIR)/bmaas-networking-enabled.xml)" \
		"$(abspath $(JUNIT_REPORT_DIR)/bmaas-networking-disabled.xml)"
endif
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="--set global.ingressDriver= --set global.services.bmaas.enabled=true --set bmf.replicaCount=1 --set bmf.image.repository=localhost/bmf-operator --set bmf.image.tag=it --set bmf.image.pullPolicy=Never --set bmf.secretAPI.url= --set operator.enabled=false --set operator.networkManagers.enabled=true --set service.enabled=false --set hubAccess.enabled=false --set validation.enabled=false --set global.networking.provisioningEnabled=true $(METERING_IT_IMAGE_ARGS)"
	cd ../bare-metal-fulfillment-operator && $(GINKGO) run $(call junit-report,bmf) --timeout 30m -v --label-filter '!bmf-netbox' test/integration
	# Keep the cluster-mutating phases in a script so dry-run never executes the block.
	METERING_IT_IMAGE_ARGS='$(METERING_IT_IMAGE_ARGS)' \
	JUNIT_REPORT_DIR="$(if $(strip $(JUNIT_REPORT_DIR)),$(abspath $(JUNIT_REPORT_DIR)))" \
		./scripts/test-bmf-handoff.sh
endif
ifneq ($(filter bmf-netbox,$(BMF_TEST_PHASES)),)
	./scripts/test-bmf-netbox-fixtures.sh
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		INSTANCE_VALUES_EXTRA="$${INSTANCE_VALUES_EXTRA} -f ../bare-metal-fulfillment-operator/test/integration/testdata/netbox-values.yaml" \
		EXTRA_HELM_ARGS="--set bmf.netbox.bmhNamespace=$(NS) \
			--set bmf.netbox.url=http://bmf-netbox-fixture.$(NS).svc.cluster.local:8080 \
			--set bmf.secretAPI.url=https://bmf-secret-api-fixture.$(NS).svc.cluster.local:8443 \
			--set service.auth.issuerUrl=https://bmf-secret-api-fixture.$(NS).svc.cluster.local:8443/realms/osac \
			--set bmf.secretAPI.issuerUrl=https://bmf-secret-api-fixture.$(NS).svc.cluster.local:8443/realms/osac \
			$(METERING_IT_IMAGE_ARGS)"
	cd ../bare-metal-fulfillment-operator && BMF_NETBOX_IT_NAMESPACE="$(NS)" $(GINKGO) run $(call junit-report,bmf-netbox) --timeout 30m -v --label-filter bmf-netbox test/integration
endif

##@ Charts

.PHONY: sync-charts
sync-charts: helm-deps ## Rebuild chart dependencies (alias for helm-deps)

.PHONY: helm-osac-deps
helm-osac-deps: ## Build just charts/osac's own dependencies (no devstack)
ifeq ($(SKIP_CHART_DEPS),1)
	@ls $(OSAC_CHART)/charts/*.tgz >/dev/null 2>&1 || { echo "ERROR: SKIP_CHART_DEPS=1 but $(OSAC_CHART)/charts has no pre-built tarballs; run without the skip or build them first" >&2; exit 1; }
	@echo "SKIP_CHART_DEPS=1: chart dependencies are pre-built; skipping the rebuild"
else
	rm -rf $(OSAC_CHART)/charts
	helm --repository-config $(LOCAL_HELM_REPOSITORY_CONFIG) dependency build $(OSAC_CHART)
endif

.PHONY: helm-deps
helm-deps: helm-osac-deps ## Build OSAC and devstack Helm chart dependencies
	$(MAKE) helm-devstack-deps

.PHONY: helm-infra-deps
helm-infra-deps: $(INFRA_DEP_ARCHIVES) ## Vendor the osac-infra chart dependencies

# One rule for every archive: `helm dependency build` vendors all declared
# dependencies in a single pass, so any missing archive triggers a full build.
# Repositories are registered from Chart.yaml so helm's lock-based resolution
# can find them on rebuilds.
ifneq ($(INFRA_DEP_ARCHIVES),)
$(INFRA_DEP_ARCHIVES):
	@for repo in $(INFRA_DEP_REPOS); do \
		helm repo add "$${repo%%=*}" "$${repo#*=}" --force-update || exit 1; \
	done
	helm dependency build $(INFRA_CHART)
endif

.PHONY: helm-devstack-deps
helm-devstack-deps: $(DEVSTACK_DEP_ARCHIVES) ## Build osac-devstack Helm dependencies
	rm -f $(CHARTS)/osac-devstack/charts/osac-ui-*.tgz
	helm package ../osac-ui/charts/ui --destination $(CHARTS)/osac-devstack/charts

$(DEVSTACK_DEP_ARCHIVES):
	@for repo in $(DEVSTACK_DEP_REPOS); do \
		helm repo add "$${repo%%=*}" "$${repo#*=}" --force-update || exit 1; \
	done
	helm dependency build $(CHARTS)/osac-devstack

.PHONY: helm-lint
helm-lint: helm-deps helm-infra-deps ## Lint all charts
	helm lint $(DEPS_CHART)
	helm lint $(INFRA_CHART)
	helm lint $(OSAC_CHART) --values $(HELM_VALIDATION_VALUES)

.PHONY: helm-template
helm-template: helm-infra-deps ## Dry-run render all templates
	helm template osac-deps $(DEPS_CHART)
	helm template osac-infra $(INFRA_CHART)
	helm template osac $(OSAC_CHART) --values $(HELM_VALIDATION_VALUES)

# Schema-error patterns accept Helm 3 dotted paths and Helm 4 JSON pointers.
.PHONY: csi-render-test
csi-render-test: helm-deps helm-infra-deps vendor-csi-tls-render-test ## Verify CSI and storage-provider chart rendering
	@set -euo pipefail; \
		caas_render="$$(mktemp)"; \
		vmaas_render="$$(mktemp)"; \
		default_operator_render="$$(mktemp)"; \
		full_render="$$(mktemp)"; \
		custom_render="$$(mktemp)"; \
		controller_render="$$(mktemp)"; \
		node_render="$$(mktemp)"; \
		infra_render="$$(mktemp)"; \
		error_render="$$(mktemp)"; \
		trap 'rm -f "$$caas_render" "$$vmaas_render" "$$default_operator_render" "$$full_render" "$$custom_render" "$$controller_render" "$$node_render" "$$infra_render" "$$error_render"' EXIT; \
		assert_helm_failure() { \
			expected="$$1"; shift; \
			if "$$@" >/dev/null 2>"$$error_render"; then \
				printf 'Helm unexpectedly accepted invalid values; expected error pattern: %s\n' "$$expected" >&2; \
				exit 1; \
			fi; \
			if ! rg -q -- "$$expected" "$$error_render"; then \
				printf 'Helm failed without the expected error pattern: %s\n' "$$expected" >&2; \
				cat "$$error_render" >&2; \
				exit 1; \
			fi; \
		}; \
		helm template osac $(OSAC_CHART) \
			--values values/caas-ci/instance.yaml \
			--set service.externalHostname=fulfillment-api.example.com \
			--set service.internalHostname=fulfillment-internal-api.example.com \
			--set global.clusterDomain=example.com \
			--set-string global.osacDeploymentId=ci/osac \
			--set ui.auth.oidcIssuerURL=https://keycloak-keycloak.example.com/realms/osac > "$$caas_render"; \
		test "$$(rg -c '^  OSAC_FULFILLMENT_ENDPOINT:' "$$caas_render")" -eq 1; \
		helm template osac $(OSAC_CHART) \
			--values values/vmaas-ci/instance.yaml \
			--set service.externalHostname=fulfillment-api.example.com \
			--set service.internalHostname=fulfillment-internal-api.example.com \
			--set global.clusterDomain=example.com \
			--set-string global.osacDeploymentId=ci/osac \
			--set ui.auth.oidcIssuerURL=https://keycloak-keycloak.example.com/realms/osac > "$$vmaas_render"; \
		rg -Uq 'name: OSAC_VENDOR_CONTROLLERS\n[[:blank:]]+value: "lvms=none"' "$$vmaas_render"; \
		test "$$(rg -c '^  OSAC_FULFILLMENT_ENDPOINT:' "$$vmaas_render")" -eq 1; \
		helm template osac $(OSAC_CHART) \
			--values $(OSAC_CHART)/ci/default-values.yaml > "$$default_operator_render"; \
		! rg -q 'name: OSAC_VENDOR_CONTROLLERS' "$$default_operator_render"; \
		assert_vendor_routes() { \
			expected="$$1"; shift; \
			helm template osac $(OSAC_CHART) --values $(OSAC_CHART)/ci/default-values.yaml \
				--show-only charts/operator/templates/deployment.yaml "$$@" > "$$custom_render"; \
			actual="$$(uv run --project .. python -c 'import sys, yaml; \
				pod = yaml.safe_load(sys.stdin)["spec"]["template"]["spec"]; \
				env = [e for c in pod["containers"] for e in c.get("env") or []]; \
				print(next((e["value"] for e in env \
					if e["name"] == "OSAC_VENDOR_CONTROLLERS"), ""))' < "$$custom_render")"; \
			if [ "$$actual" != "$$expected" ]; then \
				printf 'Expected vendor routes "%s", got "%s"\n' "$$expected" "$$actual" >&2; exit 1; \
			fi; \
		}; \
		assert_vendor_routes 'lvms=none' --set operator.vendorControllers.lvms=none; \
		assert_vendor_routes 'vast/nfs=vast-csi-controller-nfs.osac-csi-backends.svc:50051' \
			--set operator.csiInstall.enabled=true; \
		assert_vendor_routes 'lvms=none,vast/nfs=vast-csi-controller-nfs.osac-csi-backends.svc:50051' \
			--set operator.csiInstall.enabled=true --set operator.vendorControllers.lvms=none; \
		assert_vendor_routes 'vast/nfs=nfs.example.svc:1' \
			--set operator.csiInstall.enabled=true --set operator.vendorControllers.vast/nfs=nfs.example.svc:1; \
		assert_vendor_routes '' \
			--set operator.csiInstall.enabled=true --set operator.vendorControllers.vast/nfs=null; \
		test "$$(rg -c '^  OSAC_FULFILLMENT_ENDPOINT:' "$$default_operator_render")" -eq 1; \
		assert_helm_failure 'operator[./]vendorControllers[./]lvms' \
			helm template osac $(OSAC_CHART) \
			--values $(OSAC_CHART)/ci/default-values.yaml \
			--set-string operator.vendorControllers.lvms=; \
		assert_helm_failure 'operator[./]vendorControllers[./]lvms' \
			helm template osac $(OSAC_CHART) \
			--values $(OSAC_CHART)/ci/default-values.yaml \
			--set operator.vendorControllers.lvms=42; \
		helm template osac $(OSAC_CHART) \
			--values charts/osac/ci/full-values.yaml > "$$full_render"; \
		test "$$(rg -c '^  OSAC_FULFILLMENT_ENDPOINT:' "$$full_render")" -eq 1; \
		! rg -q '# Source: osac/charts/(csiDriver|csiBackends)/' "$$full_render"; \
		helm template osac $(OSAC_CHART) \
			--values charts/osac/ci/full-values.yaml \
			--set operator.fulfillment.configMap.name=osac-custom-fulfillment-config > "$$custom_render"; \
		rg -q '^  name: "?osac-custom-fulfillment-config"?$$' "$$custom_render"; \
		helm template csi-driver ../osac-csi-driver/charts/csi-driver \
			--show-only templates/controller-deployment.yaml \
			--set namespace=osac-csi \
			--set global.fulfillmentTrust.enabled=true \
			--set global.fulfillmentTrust.clusterOrderUID=test-order-1 \
			--set global.fulfillmentTrust.tenant=test-tenant \
			--set global.fulfillmentTrust.admission.image.tag=v0.0.1 \
			--set controller.fulfillment.configMap.name=osac-csi-fulfillment-config \
			--set controller.fulfillment.credentials.secretName=osac-csi-driver-credentials \
			--set controller.fulfillment.allowStub=false > "$$controller_render"; \
		rg -Fq -- '--fulfillment-endpoint=$$(OSAC_FULFILLMENT_ENDPOINT)' "$$controller_render"; \
		rg -Fq -- '--fulfillment-issuer-url=$$(OSAC_FULFILLMENT_ISSUER_URL)' "$$controller_render"; \
		rg -Fq -- '--fulfillment-client-id=$$(FULFILLMENT_CLIENT_ID)' "$$controller_render"; \
		rg -Fq -- '--fulfillment-ca-file=/etc/osac-csi/fulfillment-ca/bundle.pem' "$$controller_render"; \
		rg -q 'name: osac-csi-fulfillment-config' "$$controller_render"; \
		rg -q 'secretName: osac-csi-driver-credentials' "$$controller_render"; \
		rg -q 'name: fulfillment-ca' "$$controller_render"; \
		helm template csi-driver ../osac-csi-driver/charts/csi-driver \
			--show-only templates/node-daemonset.yaml \
			--set namespace=osac-csi \
			--set global.fulfillmentTrust.enabled=true \
			--set global.fulfillmentTrust.clusterOrderUID=test-order-1 \
			--set global.fulfillmentTrust.tenant=test-tenant \
			--set global.fulfillmentTrust.admission.image.tag=v0.0.1 \
			--set controller.fulfillment.configMap.name=osac-csi-fulfillment-config \
			--set controller.fulfillment.credentials.secretName=osac-csi-driver-credentials \
			--set controller.fulfillment.allowStub=false > "$$node_render"; \
		rg -Fq -- '--node-only' "$$node_render"; \
		rg -Fq -- '--node-state-dir=/csi/osac/volumes' "$$node_render"; \
		rc=0; rg -q -- '--fulfillment-|osac-csi-fulfillment-config|OSAC_FULFILLMENT_|FULFILLMENT_CLIENT_ID|osac-csi-driver-credentials|fulfillment-credentials|fulfillment-ca' "$$node_render" || rc=$$?; \
		if [ "$$rc" -ne 1 ]; then \
			printf 'Unexpected fulfillment reference or rg error (rc=%s) in node-daemonset render\n' "$$rc" >&2; \
			exit 1; \
		fi; \
		helm template osac-infra $(INFRA_CHART) \
			--values values/caas-ci/infra.yaml > "$$infra_render"; \
		! rg -q 'osac-infra-create-csi-creds|osac-csi-driver-credentials' "$$infra_render"; \
		assert_helm_failure 'namespace.*must be one of' \
			helm template csi-driver ../osac-csi-driver/charts/csi-driver \
			--set namespace=not-osac-csi; \
		hub_values="--set namespace=osac-csi --set mode=hubController \
			--set controller.tenant=ci-tenant \
			--set controller.guestKubeconfigSecret=ci-guest-kubeconfig \
			--set controller.fulfillment.configMap.name=osac-csi-fulfillment-config \
			--set controller.fulfillment.credentials.secretName=osac-csi-driver-credentials \
			--set controller.fulfillment.allowStub=false"; \
		assert_helm_failure 'controller.clusterID is required when mode is hubController' \
			helm template csi-driver ../osac-csi-driver/charts/csi-driver $$hub_values; \
		hub_render="$$(helm template csi-driver ../osac-csi-driver/charts/csi-driver $$hub_values \
			--show-only templates/controller-deployment.yaml \
			--set controller.clusterID=ci-cluster-id)"; \
		rg -Fq -- '--cluster-id=ci-cluster-id' <<< "$$hub_render"; \
		rg -Fq -- '--tenant=ci-tenant' <<< "$$hub_render"; \
		nfs_values="--set namespace=osac-csi --set mode=guestNode \
			--set vendors.vast.enabled=true \
			--set vendors.vast.protocols.nfs.enabled=true \
			--api-versions security.openshift.io/v1"; \
		assert_helm_failure 'credentialsSecret must be empty when mode is guestNode' \
			helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values \
			--set vendors.vast.config.credentialsSecret=ci-vast-creds; \
		for scc_mode in all guestNode; do \
			helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values --set mode=$$scc_mode \
				--set vendors.trident.enabled=true --set vendors.pure.enabled=true \
				| uv run --project .. python scripts/test-csi-scc-render.py; \
		done; \
		nfs_scc="$$(helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values \
			--show-only templates/node-scc.yaml)"; \
		rg -q '^allowHostNetwork: false$$' <<< "$$nfs_scc"; \
		nfs_access="$$(helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values \
			--show-only templates/vast-node-nfs-access.yaml)"; \
		rg -q '^allowHostNetwork: true$$' <<< "$$nfs_access"; \
		rg -Fq 'system:serviceaccount:osac-csi:csi-driver-vast-node-nfs' <<< "$$nfs_access"; \
		nfs_node="$$(helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values \
			--show-only templates/vast-node.yaml)"; \
		rg -q 'serviceAccountName: csi-driver-vast-node-nfs' <<< "$$nfs_node"; \
		test "$$(rg -c '^          resources:$$' <<< "$$nfs_node")" -eq 2; \
		rg -Uq 'name: csi-nfs-services(\n {10,}.*)*?\n {10}resources:\n {12}limits:\n {14}cpu: 100m\n {14}memory: 128Mi' <<< "$$nfs_node"; \
		rg -Uq 'name: vast-csi-node(\n {10,}.*)*?\n {10}resources:\n {12}limits:\n {14}cpu: 500m\n {14}memory: 500Mi' <<< "$$nfs_node"; \
		nfs_sockets="$$(helm template csi-driver ../osac-csi-driver/charts/csi-driver $$nfs_values \
			--show-only templates/node-daemonset.yaml \
			--set node.vendorSockets=vast/NFS=/var/lib/kubelet/custom/csi.sock)"; \
		rg -Fq -- '"--vendor-sockets=vast/NFS=/var/lib/kubelet/custom/csi.sock"' <<< "$$nfs_sockets"; \
		echo 'CSI render checks passed.'

.PHONY: vendor-csi-tls-render-test
vendor-csi-tls-render-test: ## Check the hub VAST NFS Service and operator trust templates
	uv run --frozen --project .. python scripts/test-vendor-csi-tls-render.py

.PHONY: fulfillment-trust-render-test
fulfillment-trust-render-test: helm-deps ## Check verified fulfillment transport renders
	python3 scripts/test-fulfillment-trust-render.py

.PHONY: service-account-idp-render-test
service-account-idp-render-test: helm-infra-deps helm-osac-deps ## Check service-account management credentials and realm permissions
	python3 scripts/test-service-account-idp-render.py

.PHONY: metering-auth-render-test
metering-auth-render-test: helm-deps ## Check metering service-account auth renders in supported profiles
	python3 scripts/test-metering-auth-render.py

.PHONY: event-publisher-render-test
event-publisher-render-test: helm-deps ## Check the event publisher and metering topic wiring renders
	python3 scripts/test-event-publisher-render.py

.PHONY: billing-render-test
billing-render-test: helm-osac-deps ## Check billing provider config renders and validates
	uv run --project .. python scripts/test-billing-render.py

.PHONY: mce-render-test
mce-render-test: helm-infra-deps ## Check disabled MCE defaults, explicit enablement, and CaaS inheritance
	uv run --project .. python scripts/test-mce-render.py

.PHONY: mcp-keycloak-test
mcp-keycloak-test: helm-infra-deps ## Test MCP Keycloak scope and mapper reconciliation
	@command -v helm >/dev/null 2>&1 || { printf '%s\n' 'ERROR: helm is required for the MCP Keycloak chart-render test' >&2; exit 1; }
	@python3 -c 'import yaml' >/dev/null 2>&1 || { printf '%s\n' 'ERROR: PyYAML is required for the MCP Keycloak chart-render test' >&2; exit 1; }
	python3 scripts/test-mcp-keycloak-reconciliation.py

.PHONY: lvms-optional-path-render-test
lvms-optional-path-render-test: ## Check the OSAC-managed LVMS worker allowlist renders
	uv run --project .. python scripts/test-lvms-optional-path-render.py

.PHONY: evpn-render-test
evpn-render-test: helm-infra-deps ## Check EVPN host networking renders
	uv run --project .. python scripts/test-evpn-render.py

.PHONY: fulfillment-auth-test
fulfillment-auth-test: ## Check Fulfillment service-account token exchange behavior
	./scripts/test-fulfillment-auth.sh

.PHONY: dev-full-render-test
dev-full-render-test: helm-deps helm-infra-deps ## Check dev-full TLS and Helm post-rendering
	./scripts/test-dev-full-render.sh

.PHONY: openbao-security-context-test
openbao-security-context-test: helm-infra-deps ## Check OpenBao securityContext renders numeric UID on Kind, omits on OpenShift
	./scripts/test-openbao-security-context.sh

.PHONY: ensure-inotify
# Make 3.81 cannot combine target-specific override and export. Export the
# variable separately; only this target assigns its resolved provider value.
export _INOTIFY_PROVIDER
ensure-inotify: override _INOTIFY_PROVIDER := $(KIND_RUNTIME_PROVIDER)
ensure-inotify: ## Opt in to native Linux host inotify preparation (floor 512)
	@source scripts/lib.sh && ensure_inotify_instances

.PHONY: infra-ready-wait-test
infra-ready-wait-test: ## Check install-infra waits for the issuer, PostgreSQL and Kafka when the profile creates them (stub kubectl)
	bash scripts/test-infra-ready-wait.sh

.PHONY: kind-runtime-test
kind-runtime-test: ## Check Kind runtime, sudo, image loading, and cluster cleanup with command stubs
	python3 scripts/test-kind-runtime.py

.PHONY: dev-full-fedora-test
dev-full-fedora-test: ## Check Mac Fedora image build/load and catalog create/upgrade contracts
	python3 scripts/test-dev-full-fedora.py

.PHONY: bmf-render-test bmf-netbox-render-test
bmf-render-test: helm-deps ## Check BMF backend and Secret API Helm wiring
	uv run --project .. python scripts/test-bmf-render.py

bmf-netbox-render-test: bmf-render-test

.PHONY: netris-ca-lifecycle-test
netris-ca-lifecycle-test: helm-deps ## Check Netris CA validation and protection
	uv run --project .. python scripts/test-netris-ca-lifecycle.py

.PHONY: chart-name-independence-render-test
chart-name-independence-render-test: helm-osac-deps ## Check cross-chart secret/cert names survive repackaging under a different Chart.yaml name
	uv run --project .. python scripts/test-chart-name-independence-render.py

.PHONY: helm-validate
helm-validate: helm-lint service-account-idp-render-test csi-render-test helm-networking-test netris-ca-lifecycle-test network-class-step-test input-validation-test fulfillment-trust-render-test fulfillment-auth-test metering-auth-render-test event-publisher-render-test billing-render-test mce-render-test mcp-keycloak-test lvms-optional-path-render-test evpn-render-test dev-full-render-test openbao-security-context-test bmf-render-test chart-name-independence-render-test ## Validate all charts (lint + template)
	@# bmaas-netbox-ci layers bmaas-ci as its base (see the profile-selection
	@# block); validate the same combination the installer deploys.
	@for d in values/*/; do \
		infra="$${d}infra.yaml"; \
		extra=""; \
		case "$${d%/}" in \
			values/bmaas-netbox-ci) extra="--values values/bmaas-ci/infra.yaml";; \
		esac; \
		if [ -f "$$infra" ] && grep -q 'keycloakIssuerUrl: ""' "$$infra" 2>/dev/null; then \
			extra="$$extra --set bundledVault.keycloakIssuerUrl=https://keycloak.example.com/realms/osac"; \
		fi; \
		[ -f "$$infra" ] && echo "Validating $$infra..." && \
			helm template osac-deps $(DEPS_CHART) $$extra --values "$$infra" && \
			helm template osac-infra $(INFRA_CHART) $$extra --values "$$infra"; \
	done
	@echo "Validating values/dev/kind-infra.yaml..."
	helm template osac-infra $(INFRA_CHART) --values values/dev/kind-infra.yaml
	./scripts/validate-keycloak-credentials.sh
	./scripts/validate-hub-access-rbac.sh
	./scripts/validate-keycloak-ui-redirect-uris.py
	@echo "Validation passed."

.PHONY: helm-networking-test
helm-networking-test: helm-deps ## Test global.networking values, validation, and networking manifests
	uv run --project .. python scripts/test-networking-values.py
	uv run --project .. python -m pytest -q scripts/test-caas-dns-settings.py
	python3 scripts/test_it_networking_checks.py
	uv run --with ansible-core --project .. python scripts/test-networking-provisioning-overlay.py

.PHONY: network-class-step-test
network-class-step-test: ## Test the installer NetworkClass step against a fake fulfillment API
	python3 scripts/test-network-class-step.py

.PHONY: input-validation-test
input-validation-test: helm-deps helm-infra-deps ## Test the upfront input-validation gate wiring and schema rejections
	./scripts/test-input-validation.sh
