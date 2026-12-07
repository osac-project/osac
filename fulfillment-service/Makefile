# Image URL to use for building/pushing image targets
IMG ?= ghcr.io/osac-project/fulfillment-service:latest
# Name of Containerfile
CONTAINERFILE ?= Containerfile
# CONTAINER_TOOL defines the container tool to be used for building images.
CONTAINER_TOOL ?= podman
# Embedded into the binary via ldflags (see Containerfile's VERSION build
# arg); falls back to `git describe` inside the build if left empty.
VERSION ?=

# The Containerfile copies go.work plus every workspace module's go.mod/go.sum
# (see the Containerfile's own header comment), so the build context must be
# the mono-repo root, not fulfillment-service/ alone -- matches
# publish-image.yaml's `context: .`, `file: fulfillment-service/Containerfile`.
.PHONY: image-build
image-build: ## Build container image.
	$(CONTAINER_TOOL) build -t ${IMG} -f ${CONTAINERFILE} --build-arg VERSION=$(VERSION) ..

.PHONY: image-push
image-push: ## Push container image.
	$(CONTAINER_TOOL) push ${IMG}

.PHONY: kind-load-image
kind-load-image: ## Load the built image into the dev-full Kind cluster.
	$(call kind-load-image,$(IMG))

include $(shell git rev-parse --show-toplevel)/osac-installer/scripts/dev-full/kind-load-image.mk

# Deployed integration phases. The installer owns cluster and Helm setup; the
# fulfillment service owns which Ginkgo specs run and how their reports are
# named.
FULFILLMENT_IT_REPORT_DIR ?=
JUNIT_REPORT_DIR ?=
IT_JSON_REPORT = $(if $(strip $(FULFILLMENT_IT_REPORT_DIR)),--json-report="$(abspath $(FULFILLMENT_IT_REPORT_DIR)/$(1).json)")
IT_JUNIT_REPORT = $(if $(strip $(JUNIT_REPORT_DIR)),--junit-report="$(abspath $(JUNIT_REPORT_DIR)/$(1).xml)")

.PHONY: it-service-only
it-service-only:
	KIND_CLUSTER="$(KIND_CLUSTER)" IT_HTTPS_PORT="$(IT_HTTPS_PORT)" \
	IT_MCP_DEPLOYED_URL="$(IT_MCP_DEPLOYED_URL)" \
	ginkgo run $(call IT_JSON_REPORT,service-only) $(call IT_JUNIT_REPORT,service-only) \
		--timeout 1h30m --skip 'Networking with operator|ComputeInstance storage handoff' \
		$(FULFILLMENT_GINKGO_ARGS) it

.PHONY: it-networking-operator
it-networking-operator:
	KIND_CLUSTER="$(KIND_CLUSTER)" IT_HTTPS_PORT="$(IT_HTTPS_PORT)" \
	ginkgo run $(call IT_JSON_REPORT,networking-operator) $(call IT_JUNIT_REPORT,networking-operator) \
		--timeout 30m --label-filter 'networking-operator' it

.PHONY: it-bmaas-disabled
it-bmaas-disabled:
	KIND_CLUSTER="$(KIND_CLUSTER)" IT_HTTPS_PORT="$(IT_HTTPS_PORT)" \
	IT_TEST_SUITE=bmaas-disabled \
	ginkgo run $(call IT_JSON_REPORT,bmaas-disabled) $(call IT_JUNIT_REPORT,bmaas-disabled) \
		--timeout 1h --focus 'Service enablement' it

.PHONY: it-compute-storage
it-compute-storage:
	KIND_CLUSTER="$(KIND_CLUSTER)" IT_HTTPS_PORT="$(IT_HTTPS_PORT)" \
	IT_TEST_SUITE=compute-storage \
	ginkgo run $(call IT_JSON_REPORT,compute-storage) $(call IT_JUNIT_REPORT,compute-storage) \
		--timeout 30m --label-filter 'compute-storage' it
