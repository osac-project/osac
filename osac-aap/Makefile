# Integration tests for osac.workflows collection
# Note: Must be run from repository root directory

.PHONY: test test-unit test-integration _run-integration lint role-coverage role-coverage-report vendor-collections execution-environment-build execution-environment-push kind-load-image

# Task and Python coverage of the network manager roles (netris, cudn_evpn,
# k8s_only, openperouter_evpn).
# `make test` measures it on every run and fails on a gap; see
# docs/INTEGRATION-TESTING.md and tests/coverage/role_coverage.py.
ROLE_COVERAGE_DIR ?= $(CURDIR)/tests/coverage/.runs
ROLE_COVERAGE_ENV = OSAC_TASK_COVERAGE_DIR=$(ROLE_COVERAGE_DIR) \
	ANSIBLE_CALLBACK_PLUGINS=$(CURDIR)/tests/coverage/callback_plugins \
	ANSIBLE_CALLBACKS_ENABLED=osac_task_coverage
# The unit tests of these roles and plugins. The coverage check fails when one it needs is missing here.
ROLE_COVERAGE_UNIT_TESTS = $(wildcard $(addprefix tests/unit/,test_netris*.py test_cudn_evpn*.py \
	test_k8s_only*.py test_openperouter_evpn*.py test_network_task*.py test_role_coverage.py))
ROLE_COVERAGE_PYTEST = --cov --cov-config=tests/coverage/coveragerc --cov-report=json:$(ROLE_COVERAGE_DIR)/python.json

test:
	rm -rf "$(ROLE_COVERAGE_DIR)" && mkdir -p "$(ROLE_COVERAGE_DIR)"
	$(ROLE_COVERAGE_ENV) uv run --group development pytest tests/unit $(ROLE_COVERAGE_PYTEST)
	$(ROLE_COVERAGE_ENV) $(MAKE) _run-integration
	$(MAKE) role-coverage-report

# CI runs test-unit, test-integration and role-coverage in parallel. Together
# they run the same tests as `make test`.
test-unit:
	uv run --group development pytest tests/unit

# The integration tests that `make role-coverage` does not run.
test-integration:
	SKIP_ROLE_COVERAGE_TARGETS=true $(MAKE) _run-integration

_run-integration:
	@cd tests/integration && { \
		set -e; \
		trap './teardown_test_env.sh' EXIT; \
		echo "=== Setting up test environment ==="; \
		./setup_test_env.sh; \
		echo ""; \
		echo "=== Running integration tests ==="; \
		./run_tests.sh; \
	}

# Only what measures these roles: their unit tests, then their targets on a
# small Kind cluster of its own, without the setup of the whole of `make test`.
role-coverage:
	rm -rf "$(ROLE_COVERAGE_DIR)" && mkdir -p "$(ROLE_COVERAGE_DIR)"
	$(ROLE_COVERAGE_ENV) uv run --group development pytest $(ROLE_COVERAGE_UNIT_TESTS) $(ROLE_COVERAGE_PYTEST)
	$(ROLE_COVERAGE_ENV) tests/coverage/run_role_targets.sh
	$(MAKE) role-coverage-report

role-coverage-report:
	uv run --group development python tests/coverage/role_coverage.py --dir "$(ROLE_COVERAGE_DIR)" \
		--python-coverage "$(ROLE_COVERAGE_DIR)/python.json"

lint:
	uv run ansible-lint

# Reinstall pinned third-party collections and apply OSAC's maintained
# dependency floors, test-only dependency exclusions, targeted test/example
# corrections, and credential-example sanitization. Do not edit vendor/
# directly; the overlay source is scripts/patch_vendor_requirements.py.
vendor-collections:
	rm -rf vendor
	ansible-galaxy collection install --no-deps --pre -r collections/requirements.yml
	python3 scripts/patch_vendor_requirements.py

# Not a generic docker/Containerfile build like the other components --
# ansible-builder assembles the execution environment image from
# execution-environment.yaml, producing a local EE_LOCAL_TAG, which is
# then aliased to the real registry-qualified IMG (mirrors
# execution-environment.yml's own build+tag+push steps).
EE_LOCAL_TAG ?= osac-ee
IMG ?= ghcr.io/osac-project/osac-aap:latest
CONTAINER_TOOL ?= podman
EE_CONTAINER_PLATFORM ?=

# Match the curated vendor tree: infra.aap_configuration declares ansible.eda,
# but OSAC intentionally omits that unused collection and its Python deps.
EE_GALAXY_ARGS = --build-arg=ANSIBLE_GALAXY_CLI_COLLECTION_OPTS=--no-deps
EE_PLATFORM_ARGS = --extra-build-cli-args="$(if $(EE_CONTAINER_PLATFORM),--platform=$(EE_CONTAINER_PLATFORM) )$(EE_GALAXY_ARGS)"

# ansible-builder accepts a runtime name and resolves its executable via PATH.
execution-environment-build:
	uv sync --locked --all-extras --group development
	@case "$(EE_CONTAINER_PLATFORM)" in \
		*,*) \
			uv tool run ansible-builder create -vvv \
				-f "./execution-environment/execution-environment.yaml"; \
			$(CONTAINER_TOOL) build \
				--platform "$(EE_CONTAINER_PLATFORM)" \
				--manifest "$(EE_LOCAL_TAG)" \
				$(EE_GALAXY_ARGS) \
				-f context/Containerfile context; \
			;; \
		*) \
			PATH="$$(dirname "$$(command -v "$(CONTAINER_TOOL)")"):$$PATH" \
			uv tool run ansible-builder build -vvv \
				--container-runtime $(notdir $(CONTAINER_TOOL)) \
				--tag "$(EE_LOCAL_TAG)" \
				$(EE_PLATFORM_ARGS) \
				-f "./execution-environment/execution-environment.yaml"; \
			;; \
	esac
	$(CONTAINER_TOOL) tag "$(EE_LOCAL_TAG)" "$(IMG)"

execution-environment-push:
	$(CONTAINER_TOOL) push "$(IMG)"

kind-load-image: ## Load the built execution-environment image into dev-full Kind.
	$(call kind-load-image,$(IMG))

include $(shell git rev-parse --show-toplevel)/osac-installer/scripts/dev-full/kind-load-image.mk
