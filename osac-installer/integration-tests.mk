##@ Entity: Test

METERING_IT_IMAGE := localhost/metering-service:it
METERING_IT_IMAGE_ARGS := --set metering.image.repository=localhost/metering-service --set metering.image.tag=it --set metering.image.pullPolicy=Never

# Helm override arguments
FULFILLMENT_IMAGE_ARGS := \
	--set service.images.service.repository=localhost/fulfillment-service \
	--set service.images.service.tag=it \
	--set service.images.service.pullPolicy=Never
OPERATOR_IMAGE_ARGS := \
	--set operator.image.repository=localhost/osac-operator \
	--set operator.image.tag=it \
	--set operator.image.pullPolicy=Never
FULFILLMENT_SYNC_ARGS := --set service.controller.sync=false
NETWORKING_DISABLED_ARGS := --set global.networking.provisioningEnabled=false
BMAAS_DISABLED_ARGS := --set global.services.bmaas.enabled=false --set global.services.maas.enabled=false
OPERATOR_DISABLED_ARGS := --set operator.enabled=false
SERVICE_DISABLED_ARGS := --set service.enabled=false
OPERATOR_CONTROLLER_BASE_ARGS := \
	--set operator.controllers.tenant=false \
	--set operator.controllers.clusterOrder=false \
	--set operator.networkManagers.enabled=false

FULFILLMENT_SERVICE_ARGS := \
	$(FULFILLMENT_IMAGE_ARGS) \
	$(FULFILLMENT_SYNC_ARGS) \
	$(OPERATOR_DISABLED_ARGS) \
	$(NETWORKING_DISABLED_ARGS) \
	$(MCP_TEST_HELM_ARGS) \
	$(METERING_IT_IMAGE_ARGS)
FULFILLMENT_NETWORKING_ARGS := \
	--set service.enabled=true \
	$(FULFILLMENT_IMAGE_ARGS) \
	$(FULFILLMENT_SYNC_ARGS) \
	--set operator.enabled=true \
	$(OPERATOR_IMAGE_ARGS) \
	$(OPERATOR_CONTROLLER_BASE_ARGS) \
	--set operator.controllers.storage=false \
	--set operator.controllers.volume=false \
	--set operator.controllers.networking=true \
	--set operator.controllers.computeInstance=false \
	$(BMAAS_DISABLED_ARGS) \
	$(NETWORKING_DISABLED_ARGS) \
	$(METERING_IT_IMAGE_ARGS)
COMPUTE_STORAGE_ARGS := \
	--set service.enabled=true \
	$(FULFILLMENT_IMAGE_ARGS) \
	$(FULFILLMENT_SYNC_ARGS) \
	--set operator.enabled=true \
	$(OPERATOR_IMAGE_ARGS) \
	--set operator.controllers.tenant=false \
	--set operator.controllers.storage=true \
	--set operator.controllers.volume=false \
	--set operator.controllers.networking=false \
	--set operator.controllers.computeInstance=true \
	--set operator.controllers.clusterOrder=false \
	--set operator.networkManagers.enabled=false \
	--set-string operator.aap.url=http://compute-storage-aap.$(NS).svc.cluster.local:8080/api \
	--set operator.aap.statusPollInterval=1s \
	$(BMAAS_DISABLED_ARGS) \
	$(NETWORKING_DISABLED_ARGS) \
	$(METERING_IT_IMAGE_ARGS)
OPERATOR_COMMON_ARGS := \
	$(OPERATOR_IMAGE_ARGS) \
	--set operator.fulfillment.serverAddress= \
	$(SERVICE_DISABLED_ARGS) \
	--set hubAccess.enabled=false \
	--set validation.enabled=false \
	--set global.fulfillmentTrust.enabled=false \
	--set-string operator.aap.url=http://osac-aap-recorder.$(NS).svc.cluster.local:8080/api \
	--set operator.aap.statusPollInterval=1s \
	$(METERING_IT_IMAGE_ARGS)
BMF_ARGS := \
	--set global.services.bmaas.enabled=true \
	--set bmf.replicaCount=1 \
	--set bmf.image.repository=localhost/bmf-operator \
	--set bmf.image.tag=it \
	--set bmf.image.pullPolicy=Never \
	--set bmf.secretAPI.url= \
	--set operator.enabled=false \
	--set operator.networkManagers.enabled=true \
	$(SERVICE_DISABLED_ARGS) \
	--set hubAccess.enabled=false \
	--set validation.enabled=false \
	--set global.networking.provisioningEnabled=true \
	$(METERING_IT_IMAGE_ARGS)

FULFILLMENT_IT_MAKE_ARGS := \
	KIND_CLUSTER="$(KIND_CLUSTER_NAME)" \
	IT_HTTPS_PORT="$(FULFILLMENT_IT_HTTPS_PORT)" \
	FULFILLMENT_IT_REPORT_DIR="$(if $(strip $(FULFILLMENT_IT_REPORT_DIR)),$(abspath $(FULFILLMENT_IT_REPORT_DIR)))" \
	JUNIT_REPORT_DIR="$(if $(strip $(JUNIT_REPORT_DIR)),$(abspath $(JUNIT_REPORT_DIR)))" \
	FULFILLMENT_GINKGO_ARGS="$(FULFILLMENT_GINKGO_ARGS)"

.PHONY: test-platform-images
test-platform-images: validate-ns ## Build and load images used by integration suites
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/fulfillment-service:it -f ../fulfillment-service/Containerfile ..)
	$(call kind-load-image,localhost/fulfillment-service:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)
	$(call kind-load-image,$(METERING_IT_IMAGE))
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)

.PHONY: test
test: validate-ns test-$(SUITE) ## Run integration tests (SUITE= required: all|fulfillment|compute-storage|operator|bmf|caas)

# Suite phases mutate the same release and namespace; preserve their declared
# order even when the caller uses make -j.
.NOTPARALLEL: test test-all test-fulfillment test-compute-storage test-operator test-bmf

.PHONY: test-all
test-all:
	$(MAKE) test SUITE=fulfillment
	$(MAKE) test SUITE=operator
	$(MAKE) test SUITE=bmf

.PHONY: test-caas
test-caas:
	@if [ "$(KUBECONFIG_DEFAULTED)" = true ]; then \
		env -u KUBECONFIG $(MAKE) -C ../tests/integration/caas test; \
	else \
		kubeconfig="$$(python3 -c 'import os; print(os.pathsep.join(os.path.join(os.getcwd(), p) if p else p for p in os.environ["KUBECONFIG"].split(os.pathsep)))')"; \
		$(MAKE) -C ../tests/integration/caas test KUBECONFIG="$$kubeconfig"; \
	fi

.PHONY: test-fulfillment
test-fulfillment: test-fulfillment-reports test-platform-images test-fulfillment-service test-fulfillment-networking test-fulfillment-bmaas-disabled test-compute-storage

.PHONY: test-fulfillment-reports
test-fulfillment-reports:
	$(if $(strip $(FULFILLMENT_IT_REPORT_DIR)),rm -f $(foreach phase,service-only networking-operator bmaas-disabled compute-storage,"$(abspath $(FULFILLMENT_IT_REPORT_DIR)/$(phase).json)"))
	$(if $(strip $(JUNIT_REPORT_DIR)),rm -f $(foreach phase,service-only networking-operator bmaas-disabled compute-storage,"$(abspath $(JUNIT_REPORT_DIR)/$(phase).xml)"))

.PHONY: test-fulfillment-service
test-fulfillment-service:
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(FULFILLMENT_SERVICE_ARGS)"
	kubectl apply --server-side --field-manager=helm --force-conflicts -f ../fulfillment-service/it/crds/hostedclusters.hypershift.openshift.io.yaml
	$(MAKE) -C ../fulfillment-service it-service-only $(FULFILLMENT_IT_MAKE_ARGS) IT_MCP_DEPLOYED_URL="$(MCP_TEST_URL)"

.PHONY: test-fulfillment-networking
test-fulfillment-networking:
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(FULFILLMENT_NETWORKING_ARGS)"
	$(MAKE) -C ../fulfillment-service it-networking-operator $(FULFILLMENT_IT_MAKE_ARGS)

.PHONY: test-fulfillment-bmaas-disabled
test-fulfillment-bmaas-disabled:
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(FULFILLMENT_IMAGE_ARGS) $(OPERATOR_DISABLED_ARGS) $(BMAAS_DISABLED_ARGS) $(NETWORKING_DISABLED_ARGS) $(METERING_IT_IMAGE_ARGS)"
	$(MAKE) -C ../fulfillment-service it-bmaas-disabled $(FULFILLMENT_IT_MAKE_ARGS)

.PHONY: test-compute-storage
test-compute-storage: test-compute-storage-setup test-compute-storage-run

.PHONY: test-compute-storage-setup
test-compute-storage-setup:
	@if [ -n "$(FULFILLMENT_IT_REPORT_DIR)" ]; then rm -f "$(abspath $(FULFILLMENT_IT_REPORT_DIR)/compute-storage.json)"; fi
	@if [ -n "$(JUNIT_REPORT_DIR)" ]; then rm -f "$(abspath $(JUNIT_REPORT_DIR)/compute-storage.xml)"; fi
	python3 -m unittest discover -s ../fulfillment-service/it/testdata -p test_compute_storage_aap.py
	$(MAKE) test-platform-images

.PHONY: test-compute-storage-run
test-compute-storage-run:
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(COMPUTE_STORAGE_ARGS)"
	$(MAKE) -C ../fulfillment-service it-compute-storage $(FULFILLMENT_IT_MAKE_ARGS)

.PHONY: test-operator
test-operator: test-operator-reports
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)
	$(call kind-load-image,$(METERING_IT_IMAGE))
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(OPERATOR_COMMON_ARGS) $(NETWORKING_DISABLED_ARGS)"
	cd ../osac-operator && IT_TEST_SUITE=operator ginkgo run $(call junit-report,operator) --timeout 30m -v test/integration
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(OPERATOR_COMMON_ARGS) --set global.networking.provisioningEnabled=true --set global.networking.fabricManager=netris --set global.networking.k8sManager=cudn_evpn"
	cd ../osac-operator && ginkgo run $(call junit-report,networkclass) --timeout 15m -v --label-filter 'networkclass' test/integration

.PHONY: test-operator-reports
test-operator-reports:
	@if [ -n "$(JUNIT_REPORT_DIR)" ]; then rm -f "$(abspath $(JUNIT_REPORT_DIR)/operator.xml)" "$(abspath $(JUNIT_REPORT_DIR)/networkclass.xml)"; fi

.PHONY: test-bmf
test-bmf: test-bmf-reports
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/bmf-operator:it -f ../bare-metal-fulfillment-operator/Containerfile ..)
	$(call kind-load-image,localhost/bmf-operator:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t localhost/osac-operator:it -f ../osac-operator/Containerfile ..)
	$(call kind-load-image,localhost/osac-operator:it)
	$(call kind-container-build,--build-arg GODEBUG=$(GODEBUG) -t $(METERING_IT_IMAGE) -f ../osac-metering/metering-service/Containerfile ..)
	$(call kind-load-image,$(METERING_IT_IMAGE))
	kubectl apply --server-side --force-conflicts -f ../bare-metal-fulfillment-operator/test/crds/
	$(MAKE) install-osac PLATFORM=$(PLATFORM) PROFILE=$(PROFILE) NS=$(NS) \
		EXTRA_HELM_ARGS="$(BMF_ARGS)"
	cd ../bare-metal-fulfillment-operator && ginkgo run $(call junit-report,bmf) --timeout 30m -v test/integration
	METERING_IT_IMAGE_ARGS='$(METERING_IT_IMAGE_ARGS)' \
	JUNIT_REPORT_DIR="$(if $(strip $(JUNIT_REPORT_DIR)),$(abspath $(JUNIT_REPORT_DIR)))" \
		./scripts/test-bmf-handoff.sh

.PHONY: test-bmf-reports
test-bmf-reports:
	@if [ -n "$(JUNIT_REPORT_DIR)" ]; then rm -f "$(abspath $(JUNIT_REPORT_DIR)/bmf.xml)" "$(abspath $(JUNIT_REPORT_DIR)/bmaas-networking-enabled.xml)" "$(abspath $(JUNIT_REPORT_DIR)/bmaas-networking-disabled.xml)"; fi
