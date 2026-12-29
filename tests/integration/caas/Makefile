# Fixed-purpose CaaS integration environment: Kind, dev infrastructure, namespace osac.
SHELL := /usr/bin/env bash -o pipefail
.SHELLFLAGS := -ec
.DEFAULT_GOAL := check

KIND_CLUSTER_NAME ?= osac-dev-caas
ifeq ($(strip $(value KUBECONFIG)),)
override KUBECONFIG := $(HOME)/.kube/$(KIND_CLUSTER_NAME)-kind.kubeconfig
else
override KUBECONFIG := $(value KUBECONFIG)
endif
export KUBECONFIG

# Keep caller-supplied project inputs literal when Make exports them to shells.
ifneq ($(origin PROJECT_URL),undefined)
override PROJECT_URL := $(value PROJECT_URL)
endif
ifneq ($(origin PROJECT_COMMIT),undefined)
override PROJECT_COMMIT := $(value PROJECT_COMMIT)
endif

# Configuration
ROOT_DIR := $(shell git rev-parse --show-toplevel)
INSTALLER_DIR := $(ROOT_DIR)/osac-installer
NS ?= osac
CONTAINER_TOOL ?= podman
override KIND_EXPERIMENTAL_PROVIDER := $(notdir $(CONTAINER_TOOL))
LOG_LEVEL ?= info
PROCS ?= 4
CRD_ESTABLISHED_TIMEOUT ?= 60
IT_AWX_PORT ?= 8080
GINKGO_TIMEOUT ?= 45m
GINKGO_LABEL_FILTER ?= caas-it && !managed-endpoint
TEST_SUITES ?= cluster networking shared bmaas
export GINKGO_LABEL_FILTER TEST_SUITES
# Optional JUnit output: one file per Ginkgo suite. CI passes the directory
# and merges suite files into the run's single junit.xml log bundle.
JUNIT_REPORT_DIR ?=
# The ginkgo command for CaaS suites. CI wraps it in .github/scripts/quarantine_gate.py
# so a quarantined spec does not fail the run. Needs the JUnit report above.
GINKGO ?= ginkgo
junit-report = $(if $(strip $(JUNIT_REPORT_DIR)),--junit-report="$(abspath $(JUNIT_REPORT_DIR)/$(1).xml)")
ifeq ($(origin PROJECT_URL),undefined)
PROJECT_URL := $(or $(shell git -C "$(ROOT_DIR)" remote get-url origin 2>/dev/null),https://github.com/osac-project/osac.git)
endif
ifeq ($(origin PROJECT_COMMIT),undefined)
PROJECT_COMMIT := $(shell git -C "$(ROOT_DIR)" rev-parse HEAD)
endif
export PROJECT_URL PROJECT_COMMIT
FULFILLMENT_PROJECT_DIR := $(ROOT_DIR)/fulfillment-service
export CONTAINER_TOOL KIND_CLUSTER_NAME KIND_EXPERIMENTAL_PROVIDER FULFILLMENT_PROJECT_DIR

# Shared tooling and fixed deployment inputs
KIND_RUNTIME_REQUIRED := false
include $(ROOT_DIR)/tools/golangci-lint.mk
include $(INSTALLER_DIR)/scripts/kind-images.mk

SIMULATOR_IMAGE := localhost/osac-caas-simulator:it
EE_IMAGE := localhost/osac-aap:it
ifeq ($(origin KIND_CONFIG),undefined)
BASE_KIND_CONFIG := $(INSTALLER_DIR)/kind-config-dev-caas.yaml
else
BASE_KIND_CONFIG := $(value KIND_CONFIG)
endif
AGENTLESS_FIXTURE_ROOT := $(CURDIR)/.tmp/$(KIND_CLUSTER_NAME)/agentless-net
AGENTLESS_FIXTURE_NODE_PATH := /osac-agentless-fixture
NETRIS_SECRET_VALUES_FILE := $(AGENTLESS_FIXTURE_ROOT)/netris-secret-values.yaml
NETRIS_SECRET_VALUES_ARG := -f "$(NETRIS_SECRET_VALUES_FILE)"
NETRIS_SECRET_VALUES_DEP := _netris-secret-values
DNS_SECRET_VALUES_FILE := $(AGENTLESS_FIXTURE_ROOT)/dns-secret-values.yaml
DNS_SECRET_VALUES_ARG := -f "$(DNS_SECRET_VALUES_FILE)"
DNS_SECRET_VALUES_DEP := _dns-secret-values
IGNITION_TLS_ROOT := $(AGENTLESS_FIXTURE_ROOT)/ignition-tls
IGNITION_TLS_CERT_FILE := $(IGNITION_TLS_ROOT)/tls.crt
IGNITION_TLS_KEY_FILE := $(IGNITION_TLS_ROOT)/tls.key
IGNITION_TLS_CA_FILE := $(IGNITION_TLS_ROOT)/ca.crt
export AGENTLESS_FIXTURE_NODE_PATH
INSTALLER_ARGS = PLATFORM=kind PROFILE=dev NS=$(NS) KIND_CLUSTER_NAME="$(KIND_CLUSTER_NAME)" KUBECONFIG="$$KUBECONFIG"
BOOTSTRAP_IMAGE_ARGS := --set-string images.ee=$(EE_IMAGE) --set images.eePullPolicy=Never

# Extra OSAC Helm values are a space-separated list of ordinary values files.
EXTRA_VALUES ?=
EXTRA_VALUE_FILES := $(strip $(EXTRA_VALUES))
$(foreach values_file,$(EXTRA_VALUE_FILES),$(if $(wildcard $(values_file)),,$(error EXTRA_VALUES file does not exist: $(values_file))))
ifneq ($(filter %agentless-net.yaml,$(EXTRA_VALUE_FILES)),)
ifneq ($(shell test "$(PROCS)" -ge 1 -a "$(PROCS)" -le 4 2>/dev/null && echo valid),valid)
$(error AgentlessNet maps fixture inventory for PROCS=1 through 4; set PROCS to at most 4)
endif
endif
EXTRA_VALUE_ARGS = $(foreach values_file,$(EXTRA_VALUE_FILES),-f "$(values_file)")

BOOTSTRAP_ARGS = $(BOOTSTRAP_IMAGE_ARGS) \
  --set-string networking.agentlessFixtureNodePath=$(AGENTLESS_FIXTURE_NODE_PATH) \
  --set-string "project.url=$$PROJECT_URL" --set-string "project.commit=$$PROJECT_COMMIT"
OSAC_VALUES := -f $(INSTALLER_DIR)/values/dev/kind-instance.yaml -f values/instance.yaml $(EXTRA_VALUE_ARGS) $(NETRIS_SECRET_VALUES_ARG) $(DNS_SECRET_VALUES_ARG) \
  --set-string global.osacDeploymentId=$(NS)/osac
OSAC_APPLY = helm upgrade --install osac $(INSTALLER_DIR)/charts/osac $(OSAC_VALUES) \
  --namespace $(NS) --create-namespace --wait --timeout 40m

ifneq ($(filter prepare test _deploy,$(MAKECMDGOALS)),)
ifneq ($(strip $(OSAC_CHART_OCI_REF) $(OSAC_CHART_OCI_VERSION)),)
$(error CaaS integration deploys the local OSAC chart; unset OSAC_CHART_OCI_REF and OSAC_CHART_OCI_VERSION)
endif
endif

.PHONY: help
help:
	@printf '%s\n' \
	  'Workflow:' \
	  '  prepare       Create infrastructure, build/load images, deploy and prepare fixtures' \
	  '  test          Prepare the installation, then run the default CaaS suites' \
	  '  fixtures      Prepare persistent users, tenants and hub on an existing deployment' \
	  '  run           Run selected cluster, networking, shared, BMaaS, or VMaaS suites against the prepared installation' \
	  '' \
	  'Host CLI (replaces the current login and prints whoami):' \
	  '  Requires /etc/hosts entries from fulfillment-service/README.md (Running integration tests).' \
	  '  login-admin   Log in as the test administrator' \
	  '  login-user    Log in as the regular test user' \
	  '' \
	  'Checks and maintenance:' \
	  '  check         Check modules, Go code, pinned CRDs and charts (default)' \
	  '  EXTRA_VALUES=<file...> Supply one or more OSAC Helm values overrides' \
	  '  IT_AWX_PORT=<port> Select this Kind cluster's loopback AWX port' \
	  '  unit          Run internal unit suites without a cluster' \
	  '  lint          Check Go code' \
	  '  lint-fix      Apply formatting and automatic lint fixes' \
	  '  prepare-crds  Download and verify the pinned CRDs' \
	  '  destroy       Delete the selected Kind cluster and all its contents' \
	  '  help          Show these commands' \
	  '' \
	  'Internal steps (advanced use; stop tests before deployment/image operations):' \
	  '  _infrastructure         Create Kind and install infrastructure/AWX' \
	  '  _images                 Build and load all required test images' \
	  '  _deploy                 Deploy services and providers using loaded images' \
	  '  _simulator-image-build  Build only the simulator image' \
	  '  _simulator-image-load   Load the simulator image and restart its deployment if present' \
	  '  _mod-check              Check module tidiness and integrity' \
	  '  _chart-check            Verify pinned CRDs and lint/render charts' \
	  '  _helm-check             Require Helm 3'

# Lifecycle: persistent preparation completes before integration suites start.
.PHONY: prepare test fixtures run

prepare: _namespace-check _prepare-check _kubeconfig-check
	@printf 'AWX commit: %s\n' "$$PROJECT_COMMIT"
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	  if ! GIT_TERMINAL_PROMPT=0 git clone --quiet --bare --filter=tree:0 -- "$$PROJECT_URL" "$$tmp/repo"; then \
	    echo 'ERROR: Cannot read PROJECT_URL. Check the URL, network access and repository permissions.' >&2; \
	    exit 1; \
	  fi; \
	  if [[ $$(GIT_NO_LAZY_FETCH=1 git -C "$$tmp/repo" cat-file -t "$$PROJECT_COMMIT" 2>/dev/null) != commit ]]; then \
	    printf 'ERROR: Commit %s is unavailable from PROJECT_URL.\n' "$$PROJECT_COMMIT" >&2; \
	    echo 'Check PROJECT_COMMIT, or push your feature branch to your contributor fork and set PROJECT_URL to that fork.' >&2; \
	    exit 1; \
	  fi; \
	  echo 'AWX Git revision verified.'
	$(MAKE) -j2 _prepare-platform _ee-image-build
	$(MAKE) _ee-image-load
	$(MAKE) _deploy
	$(MAKE) fixtures

test:
	$(MAKE) prepare
	$(MAKE) run

fixtures: _namespace-check _kubeconfig-check
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
	rm -f "$(abspath $(JUNIT_REPORT_DIR)/prepare.xml)"
endif
	NS=$(NS) KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT=8443 IT_AWX_PORT=$(IT_AWX_PORT) \
	  ginkgo run --procs=1 --fail-on-empty --timeout=25m -v $(call junit-report,prepare) ./suites/prepare -- --log-level=$(LOG_LEVEL)

run: _namespace-check _kubeconfig-check
ifneq ($(strip $(JUNIT_REPORT_DIR)),)
	rm -f "$(abspath $(JUNIT_REPORT_DIR)/cluster.xml)" "$(abspath $(JUNIT_REPORT_DIR)/networking.xml)" \
	  "$(abspath $(JUNIT_REPORT_DIR)/shared.xml)" "$(abspath $(JUNIT_REPORT_DIR)/bmaas.xml)" \
	  "$(abspath $(JUNIT_REPORT_DIR)/vmaas.xml)"
endif
	@set -euo pipefail; \
	  provider="$$(kubectl --namespace $(NS) get networkclasses.osac.openshift.io -o json | jq -er '.items | if length == 1 then .[0].spec.fabricManager else error("expected exactly one NetworkClass") end')"; \
	  if [[ "$$provider" == agentless_net ]] && ! [[ "$(PROCS)" =~ ^[1-4]$$ ]]; then \
	    echo 'ERROR: AgentlessNet maps fixture inventory for PROCS=1 through 4; set PROCS to at most 4.' >&2; exit 2; \
	  fi; \
	  read -r -a suites <<<"$$TEST_SUITES"; \
	if (( $${#suites[@]} == 0 )); then echo 'ERROR: TEST_SUITES must select at least one suite.' >&2; exit 2; fi; \
	for suite in "$${suites[@]}"; do \
	    case "$$suite" in cluster|networking|shared|bmaas|vmaas) ;; *) echo "ERROR: unsupported CaaS suite '$$suite'" >&2; exit 2 ;; esac; \
	  report_args=(); \
	  if [[ -n "$(JUNIT_REPORT_DIR)" ]]; then report_args+=(--junit-report="$(abspath $(JUNIT_REPORT_DIR))/$$suite.xml"); fi; \
	    label_args=(); \
	    if [[ -n "$$GINKGO_LABEL_FILTER" ]]; then label_args+=(--label-filter="$$GINKGO_LABEL_FILTER"); fi; \
	    NS=$(NS) KIND_CLUSTER="$(KIND_CLUSTER_NAME)" IT_HTTPS_PORT=8443 IT_AWX_PORT=$(IT_AWX_PORT) \
	      $(GINKGO) run --procs=$(PROCS) --fail-on-empty --timeout=$(GINKGO_TIMEOUT) -v "$${report_args[@]}" "$${label_args[@]}" \
	        ./suites/$$suite -- --log-level=$(LOG_LEVEL); \
	done

# Log the host CLI into the prepared test installation as either seeded user.
.PHONY: login-admin login-user
login-admin login-user: _namespace-check _kubeconfig-check
	@umask 077; \
	  config_dir="$${OSAC_CONFIG:-$(HOME)/.config/osac}"; \
	  mkdir -p "$$config_dir"; \
	  kubectl --namespace $(NS) get configmap ca-bundle \
	    -o jsonpath='{.data.bundle\.pem}' > "$$config_dir/caas-it-ca.pem"; \
	  password_file="$$(mktemp)"; trap 'rm -f "$$password_file"' EXIT; \
	  printf '%s' password > "$$password_file"; \
	  osac login --ca-file "$$config_dir/caas-it-ca.pem" \
	    --flow password --user "$(@:login-%=%)" --password-file "$$password_file" \
	    --scopes openid,organization \
	    https://fulfillment-api.$(NS).svc.cluster.local:8443
	@osac whoami

# Public development checks and maintenance.
.PHONY: check unit lint lint-fix prepare-crds destroy
check: _mod-check lint _chart-check

unit:
	ginkgo run -r internal suites/fixtures

lint: golangci-lint
	$(GOLANGCI_LINT) run ./...

lint-fix: golangci-lint
	$(GOLANGCI_LINT) fmt ./...
	$(GOLANGCI_LINT) run ./... --fix

prepare-crds:
	bash charts/prepare-crds.sh

destroy:
	kind delete cluster --name "$(KIND_CLUSTER_NAME)"
	rm -rf -- "$(AGENTLESS_FIXTURE_ROOT)"

# Internal preparation and deployment steps.
.PHONY: _infrastructure _images _deploy
.PHONY: _prepare-platform _go-images _ee-image-build _ee-image-load

# Create the cluster before building and loading Go images.
_prepare-platform:
	$(MAKE) _infrastructure
	$(MAKE) _go-images

_infrastructure: _namespace-check _helm-check
	@$(select-kind-kubeconfig); \
	$(MAKE) -C $(INSTALLER_DIR) install-infra $(INSTALLER_ARGS) KIND_KUBECONFIG="$$kind_kubeconfig" \
	  KIND_CONFIG="$(BASE_KIND_CONFIG)" KIND_FAKE_CRDS=false
	$(MAKE) _agentless-fixture-prepare
	$(MAKE) -C $(INSTALLER_DIR) helm-devstack-deps
	helm upgrade --install osac-devstack $(INSTALLER_DIR)/charts/osac-devstack \
	  --namespace $(NS) --create-namespace -f values/awx.yaml --set osacNamespace=$(NS) \
	  --post-renderer $(INSTALLER_DIR)/scripts/dev-full/helm-post-renderer/helm-post-render.sh --wait --timeout 15m

# Standalone image build and loading.
_images:
	$(MAKE) _go-images
	$(MAKE) _ee-image-build
	$(call kind-load-image,$(EE_IMAGE))

_go-images:
	$(MAKE) -C $(INSTALLER_DIR) test-platform-images $(INSTALLER_ARGS)
	$(MAKE) -C $(ROOT_DIR)/bare-metal-fulfillment-operator image-build IMG=localhost/bmf-operator:it
	$(call kind-load-image,localhost/bmf-operator:it)
	$(MAKE) _simulator-image-build
	$(MAKE) _simulator-image-load

_ee-image-build:
	$(call kind-container-build,-t $(EE_IMAGE) -f $(ROOT_DIR)/osac-aap/Containerfile $(ROOT_DIR))

_ee-image-load: _kubeconfig-check
	$(call kind-load-image,$(EE_IMAGE))

# Native APIs, AWX inputs and provider infrastructure precede application controller startup.
_deploy: _namespace-check _prepare-check _helm-check _kubeconfig-check _agentless-fixture-prepare $(NETRIS_SECRET_VALUES_DEP) $(DNS_SECRET_VALUES_DEP) _ignition-tls-fixture
	$(MAKE) _networking-fixture-apis
	kubectl --namespace $(NS) create configmap caas-it-netris-fake \
	  --from-file=fake_netris.py=$(ROOT_DIR)/osac-aap/tests/integration/fixtures/netris/fake_netris.py \
	  --dry-run=client -o yaml | kubectl apply -f -
	helm upgrade --install caas-it charts/bootstrap --namespace $(NS) --create-namespace $(BOOTSTRAP_ARGS) --set bootstrap.enabled=false --wait --timeout 5m
	$(MAKE) -C $(INSTALLER_DIR) helm-osac-deps OSAC_CHART="$(INSTALLER_DIR)/charts/osac"
	$(OSAC_APPLY) --set operator.enabled=false,bmf.replicaCount=0
	@deployments="$$(kubectl --namespace $(NS) --request-timeout=20s get deployments -o json | \
	  jq -r '.items[] | select(any(.spec.template.spec.containers[]; .image == "localhost/fulfillment-service:it")) | .metadata.name')"; \
	for deployment in $$deployments; do \
	  kubectl --namespace $(NS) rollout restart "deployment/$$deployment"; \
	  kubectl --namespace $(NS) rollout status "deployment/$$deployment" --timeout=180s; \
	done
	kubectl --namespace $(NS) wait awx/awx --for=condition=Successful --timeout=900s
	kubectl --namespace $(NS) rollout status deployment/awx-task --timeout=180s
	helm upgrade caas-it charts/bootstrap --namespace $(NS) $(BOOTSTRAP_ARGS) --set bootstrap.enabled=true --wait --timeout 21m || { \
	  status=$$?; \
	  kubectl --namespace $(NS) --request-timeout=20s logs job/caas-it-configure-awx --all-containers=true || true; \
	  exit "$$status"; \
	}
	helm upgrade --install osac-providers charts/providers --namespace $(NS) \
	  --set-string images.simulator=$(SIMULATOR_IMAGE) --set images.simulatorPullPolicy=Never \
	  --set-string images.ignition=$(EE_IMAGE) --set images.ignitionPullPolicy=Never \
	  --set-string dns.image=$(EE_IMAGE) --set dns.imagePullPolicy=Never \
	  --set-string logLevel=$(LOG_LEVEL) --wait --timeout 10m
	kubectl --namespace $(NS) delete pods -l app=caas-it-netris-fake --ignore-not-found=true --wait=true
	kubectl --namespace $(NS) rollout status deployment/caas-it-netris-fake --timeout=180s
	kubectl --namespace $(NS) rollout status deployment/caas-it-rfc2136-fake --timeout=180s
	$(OSAC_APPLY) --set operator.enabled=true,operator.replicaCount=1

# The local CDI, CUDN, VTEP and VM API schemas are installed before OSAC starts.
.PHONY: _networking-fixture-apis
_networking-fixture-apis: prepare-crds
	# The API server may publish CRD status.conditions after create; treat absence as pending.
	@wait_for_crd_established() { \
	  local crd_name="$$1" deadline=$$((SECONDS + $(CRD_ESTABLISHED_TIMEOUT))) crd_json conditions='[]' established; \
	  while (( SECONDS < deadline )); do \
	    if ! crd_json=$$(kubectl get crd "$$crd_name" -o json); then \
	      printf 'ERROR: failed to read CRD %s while waiting for establishment\n' "$$crd_name" >&2; \
	      return 1; \
	    fi; \
	    conditions=$$(jq -c '.status.conditions // []' <<<"$$crd_json"); \
	    established=$$(jq -r '[.[] | select(.type == "Established") | .status][0] // empty' <<<"$$conditions"); \
	    if [[ "$$established" == True ]]; then \
	      printf 'customresourcedefinition.apiextensions.k8s.io/%s condition met\n' "$$crd_name"; \
	      return 0; \
	    fi; \
	    if jq -e 'any(.[]; .type == "NamesAccepted" and .status == "False")' <<<"$$conditions" >/dev/null; then \
	      printf 'ERROR: CRD %s was rejected; status.conditions: %s\n' "$$crd_name" "$$conditions" >&2; \
	      return 1; \
	    fi; \
	    sleep 1; \
	  done; \
	  printf 'ERROR: timed out waiting for CRD %s to become Established after %ss; last status.conditions: %s\n' \
	    "$$crd_name" "$(CRD_ESTABLISHED_TIMEOUT)" "$$conditions" >&2; \
	  return 1; \
	}; \
	kubectl apply -f charts/bootstrap/crds/datavolumes.yaml; \
	wait_for_crd_established datavolumes.cdi.kubevirt.io; \
	kubectl apply -f charts/bootstrap/crds/clusteruserdefinednetworks.yaml; \
	wait_for_crd_established clusteruserdefinednetworks.k8s.ovn.org; \
	kubectl apply -f fixtures/ovn/vtep-crd.yaml; \
	wait_for_crd_established vteps.k8s.ovn.org; \
	kubectl apply -f charts/crds-sources/kubevirt-virtualmachines.yaml; \
	wait_for_crd_established virtualmachines.kubevirt.io; \
	kubectl apply -f charts/crds-sources/kubevirt-virtualmachineinstances.yaml; \
	wait_for_crd_established virtualmachineinstances.kubevirt.io; \
	kubectl apply -f fixtures/ovn/vtep.yaml

# Simulator-only rebuild/load operations use the common Kind loader.
.PHONY: _simulator-image-build _simulator-image-load
_simulator-image-build:
	$(call kind-container-build,$(if $(filter podman,$(notdir $(CONTAINER_TOOL))),--format=docker) \
	  -f Containerfile -t $(SIMULATOR_IMAGE) $(ROOT_DIR))

_simulator-image-load: _kubeconfig-check
	$(call kind-load-image,$(SIMULATOR_IMAGE))
	@image="$$(kubectl --namespace $(NS) --request-timeout=20s get deployment/osac-provider-simulator --ignore-not-found -o jsonpath='{.spec.template.spec.containers[0].image}')" || exit $$?; \
	if [[ "$$image" == "$(SIMULATOR_IMAGE)" ]]; then \
	  kubectl --namespace $(NS) rollout restart deployment/osac-provider-simulator; \
	  kubectl --namespace $(NS) rollout status deployment/osac-provider-simulator --timeout=180s; \
	fi

# Internal check helpers; unit execution stays separate from static/chart checks.
.PHONY: _agentless-fixture-prepare _netris-secret-values _dns-secret-values _ignition-tls-fixture _mod-check _chart-check _helm-check _prepare-check _kubeconfig-check _namespace-check

# Initialize the Kind-node provider workspace once and preserve it on reruns.
# AgentlessNet's read-only lease query requires its fixture directory to be private.
_agentless-fixture-prepare:
	@set -euo pipefail; \
  mkdir -p "$(AGENTLESS_FIXTURE_ROOT)"; \
  staging_root=$$(mktemp -d "$(AGENTLESS_FIXTURE_ROOT)/prepare.XXXXXX"); \
  trap 'rm -rf -- "$$staging_root"' EXIT; \
  node="$(KIND_CLUSTER_NAME)-control-plane"; \
  node_path="$(AGENTLESS_FIXTURE_NODE_PATH)"; \
  marker="$$node_path/caas/.agentless-net-awx-fixture"; \
  if $(CONTAINER_TOOL) exec --user 0 "$$node" test -f "$$marker"; then \
    echo 'Upgrading the existing AgentlessNet fixture switch ports.'; \
    $(CONTAINER_TOOL) cp "$$node:$$node_path/caas/switch.json" "$$staging_root/switch.json"; \
    python3 "$(ROOT_DIR)/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
      --upgrade-switch-state "$$staging_root/switch.json"; \
    $(CONTAINER_TOOL) cp "$$staging_root/switch.json" "$$node:$$node_path/caas/switch.json"; \
  elif $(CONTAINER_TOOL) exec --user 0 "$$node" test -e "$$node_path/caas"; then \
    echo 'ERROR: AgentlessNet workspace exists without its fixture ownership marker.' >&2; \
    exit 1; \
  else \
    staging_dir="$$staging_root/seed"; \
    mkdir -p "$$staging_dir"; \
    python3 "$(ROOT_DIR)/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
      --workspace "$$staging_dir" --job-workspace "$$node_path" \
      --project-root-in-job /runner/project/osac-aap --tenant caas-it --fixture-name caas >/dev/null; \
    mkdir "$$staging_dir/netris"; \
    $(CONTAINER_TOOL) exec --user 0 "$$node" mkdir -p "$$node_path"; \
    $(CONTAINER_TOOL) cp "$$staging_dir/caas" "$$node:$$node_path/"; \
    $(CONTAINER_TOOL) cp "$$staging_dir/netris" "$$node:$$node_path/"; \
  fi; \
  $(CONTAINER_TOOL) exec --user 0 "$$node" sh -ceu '\
    root="$$1"; \
    mkdir -p "$$root/netris" "$$root/caas/dhcp"; \
    chown -R 1000:1000 "$$root"; \
    chmod 0750 "$$root/netris"; \
    chmod 0700 "$$root/caas"; \
    chmod 0600 "$$root/caas/network.sqlite3"; \
    chmod 0640 "$$root/caas/switch.json"; \
    chmod 0700 "$$root/caas/dhcp" \
  ' _ "$$node_path"

# Keep one generated, private test credential per cluster across reruns.
_netris-secret-values:
	@set -euo pipefail; \
	  umask 077; \
	  mkdir -p "$(AGENTLESS_FIXTURE_ROOT)"; \
	  chmod 0700 "$(AGENTLESS_FIXTURE_ROOT)"; \
	  if [[ ! -f "$(NETRIS_SECRET_VALUES_FILE)" ]]; then \
	    secret_file=$$(mktemp "$(AGENTLESS_FIXTURE_ROOT)/.netris-secret-values.XXXXXX"); \
	    trap 'rm -f -- "$$secret_file"' EXIT; \
	    python3 -c 'import json,pathlib,secrets,sys; p=pathlib.Path(sys.argv[1]); data={"aap":{"instanceGroups":{"networkFulfillment":{"secret":{"NETRIS_PASSWORD":secrets.token_urlsafe(32)}}}}}; p.write_text(json.dumps(data) + chr(10), encoding="utf-8")' \
	      "$$secret_file"; \
	    chmod 0600 "$$secret_file"; \
	    mv -n "$$secret_file" "$(NETRIS_SECRET_VALUES_FILE)"; \
	  fi; \
	  chmod 0600 "$(NETRIS_SECRET_VALUES_FILE)"

# Keep DNS fixture credentials private and stable across local reruns.
_dns-secret-values:
	@set -euo pipefail; \
	  umask 077; \
	  mkdir -p "$(AGENTLESS_FIXTURE_ROOT)"; \
	  chmod 0700 "$(AGENTLESS_FIXTURE_ROOT)"; \
	  if [[ ! -f "$(DNS_SECRET_VALUES_FILE)" ]]; then \
	    secret_file=$$(mktemp "$(AGENTLESS_FIXTURE_ROOT)/.dns-secret-values.XXXXXX"); \
	    trap 'rm -f -- "$$secret_file"' EXIT; \
	    python3 -c 'import base64,json,pathlib,secrets,sys; p=pathlib.Path(sys.argv[1]); data={"aap":{"instanceGroups":{"clusterFulfillment":{"secret":{"DNS_RFC2136_KEY_SECRET":base64.b64encode(secrets.token_bytes(32)).decode(),"AWS_ACCESS_KEY_ID":secrets.token_urlsafe(20),"AWS_SECRET_ACCESS_KEY":secrets.token_urlsafe(40)}}}}}; p.write_text(json.dumps(data) + chr(10), encoding="utf-8")' \
	      "$$secret_file"; \
	    chmod 0600 "$$secret_file"; \
	    mv -n "$$secret_file" "$(DNS_SECRET_VALUES_FILE)"; \
	  fi; \
	  chmod 0600 "$(DNS_SECRET_VALUES_FILE)"

# Create a private HTTPS fixture and its trusted CaaS ingress CA outside the repository.
_ignition-tls-fixture: _namespace-check _kubeconfig-check
	@set -euo pipefail; \
	  umask 077; \
	  root="$(IGNITION_TLS_ROOT)"; \
	  mkdir -p "$$root"; \
	  chmod 0700 "$(AGENTLESS_FIXTURE_ROOT)" "$$root"; \
	  if [[ ! -s "$(IGNITION_TLS_CA_FILE)" || ! -s "$(IGNITION_TLS_CERT_FILE)" || ! -s "$(IGNITION_TLS_KEY_FILE)" ]]; then \
	    staging=$$(mktemp -d "$$root/.tls.XXXXXX"); \
	    trap 'rm -rf -- "$$staging"' EXIT; \
	    openssl req -x509 -newkey rsa:2048 -nodes -keyout "$$staging/ca.key" \
	      -out "$$staging/ca.crt" -days 30 -subj "/CN=OSAC CaaS test ingress CA" \
	      -addext "basicConstraints=critical,CA:TRUE" \
	      -addext "keyUsage=critical,keyCertSign,cRLSign" >/dev/null 2>&1; \
	    openssl req -new -newkey rsa:2048 -nodes -keyout "$$staging/tls.key" \
	      -out "$$staging/tls.csr" -subj "/CN=caas-it-ignition.$(NS).svc" \
	      -addext "subjectAltName=DNS:caas-it-ignition.$(NS).svc" \
	      -addext "extendedKeyUsage=serverAuth" >/dev/null 2>&1; \
	    openssl x509 -req -in "$$staging/tls.csr" -CA "$$staging/ca.crt" \
	      -CAkey "$$staging/ca.key" -CAcreateserial -out "$$staging/tls.crt" \
	      -days 30 -sha256 -copy_extensions copy >/dev/null 2>&1; \
	    chmod 0644 "$$staging/ca.crt" "$$staging/tls.crt"; \
	    chmod 0600 "$$staging/tls.key"; \
	    mv "$$staging/ca.crt" "$(IGNITION_TLS_CA_FILE)"; \
	    mv "$$staging/tls.crt" "$(IGNITION_TLS_CERT_FILE)"; \
	    mv "$$staging/tls.key" "$(IGNITION_TLS_KEY_FILE)"; \
	  fi; \
	  kubectl create namespace openshift-config-managed --dry-run=client -o yaml | kubectl apply -f -; \
	  kubectl create configmap default-ingress-cert --namespace openshift-config-managed \
	    --from-file=ca-bundle.crt="$(IGNITION_TLS_CA_FILE)" --dry-run=client -o yaml | kubectl apply -f -; \
	  kubectl --namespace "$(NS)" create secret tls caas-it-ignition-tls \
	    --cert="$(IGNITION_TLS_CERT_FILE)" --key="$(IGNITION_TLS_KEY_FILE)" \
	    --dry-run=client -o yaml | kubectl apply -f -
_namespace-check:
	@if [[ "$(NS)" != "osac" ]]; then \
	  echo 'ERROR: CaaS integration requires NS=osac; Fulfillment IT and AWX setup use the fixed osac namespace.' >&2; \
	  exit 2; \
	fi

_mod-check:
	go mod tidy -diff
	go mod verify

_chart-check: BOOTSTRAP_CHECK_ARGS := $(BOOTSTRAP_IMAGE_ARGS) \
  --set-string project.commit=0000000000000000000000000000000000000000 --set bootstrap.enabled=true
_chart-check: _helm-check prepare-crds $(NETRIS_SECRET_VALUES_DEP) $(DNS_SECRET_VALUES_DEP)
	helm lint charts/bootstrap --strict $(BOOTSTRAP_CHECK_ARGS)
	helm template caas-it charts/bootstrap --namespace $(NS) --include-crds $(BOOTSTRAP_CHECK_ARGS) >/dev/null
	helm lint charts/providers --strict
	helm template osac-providers charts/providers --namespace $(NS) --include-crds >/dev/null
	$(MAKE) -C $(INSTALLER_DIR) helm-osac-deps OSAC_CHART="$(INSTALLER_DIR)/charts/osac"
	helm template osac $(INSTALLER_DIR)/charts/osac $(OSAC_VALUES) --namespace $(NS) \
	  --set operator.enabled=false,bmf.replicaCount=0 >/dev/null
	helm template osac $(INSTALLER_DIR)/charts/osac $(OSAC_VALUES) --namespace $(NS) \
	  --set operator.enabled=true,operator.replicaCount=1,bmf.replicaCount=1 >/dev/null

_helm-check:
	@case "$$(helm version --short 2>/dev/null)" in v3.*) ;; *) echo 'ERROR: CaaS integration requires Helm 3' >&2; exit 1;; esac

# Validate the client search list and select the first filename for Kind writes.
define select-kind-kubeconfig
  remaining="$$KUBECONFIG:"; kind_kubeconfig=; \
  while [[ -n "$$remaining" ]]; do \
    path="$${remaining%%:*}"; remaining="$${remaining#*:}"; \
    case "$$path" in \
      '') ;; \
      /*) kind_kubeconfig="$${kind_kubeconfig:-$$path}" ;; \
      *) kind_kubeconfig=; break ;; \
    esac; \
  done; \
  [[ -n "$$kind_kubeconfig" ]] || { \
    echo 'ERROR: KUBECONFIG must contain an absolute filename and every nonempty entry must be absolute.' >&2; exit 1; \
  }
endef

_kubeconfig-check:
	@$(select-kind-kubeconfig)

_prepare-check:
	@https_repo='^https://([[:alnum:]_.-]+|\[[[:xdigit:].]*:[[:xdigit:]:.]*\])(:[0-9]+)?(/[^[:space:][:cntrl:]?#,\\]*)?$$'; \
	  [[ "$$PROJECT_URL" =~ $$https_repo ]] || { \
	    echo 'ERROR: Set PROJECT_URL to a credential-free HTTPS repository URL accessible from the bootstrap Job.' >&2; exit 1; \
	  }
	@[[ "$$PROJECT_COMMIT" =~ ^[0-9a-f]{40}$$ ]] || { \
	  echo 'ERROR: PROJECT_COMMIT must be a full 40-character lowercase commit ID.' >&2; exit 1; \
	}
	@command -v jq >/dev/null || { echo 'ERROR: CaaS preparation requires jq.' >&2; exit 1; }
