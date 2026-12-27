#!/bin/bash
# Read by setup_test_env.sh and the prepare-aap-manifests action.
# shellcheck disable=SC2034

KUBEVIRT_OPERATOR_URL=https://github.com/kubevirt/kubevirt/releases/download/v1.1.0/kubevirt-operator.yaml
KUBEVIRT_CR_URL=https://github.com/kubevirt/kubevirt/releases/download/v1.1.0/kubevirt-cr.yaml
CDI_OPERATOR_URL=https://github.com/kubevirt/containerized-data-importer/releases/download/v1.58.0/cdi-operator.yaml
CDI_CR_URL=https://github.com/kubevirt/containerized-data-importer/releases/download/v1.58.0/cdi-cr.yaml
