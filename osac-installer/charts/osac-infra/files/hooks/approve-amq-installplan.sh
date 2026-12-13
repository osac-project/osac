#!/usr/bin/env bash
set -euo pipefail

namespace=osac-kafka
# Take one look. If OLM is still resolving, configure-kafka will check again
# while waiting for the installed CSV, alongside the other operand Jobs.
sub_fields='{.spec.name}{"|"}{.metadata.uid}{"|"}{.status.installedCSV}{"|"}{.status.currentCSV}{"|"}{.status.installPlanRef.name}{"|"}{.status.installPlanRef.uid}'
state=$(oc get subscriptions.operators.coreos.com amq-streams -n "${namespace}" \
  --ignore-not-found -o "jsonpath=${sub_fields}")
IFS='|' read -r package sub_uid installed target plan plan_uid <<<"${state}"
if [[ "${package}" != amq-streams || -n "${installed}" || -z "${target}" || -z "${plan}" || -z "${plan_uid}" ]]; then
  exit 0
fi

# OLM resolves all Subscriptions in a namespace together. Only approve a
# pending manual plan for this Subscription alone and its exact target CSV.
plan_fields='{.metadata.uid}{"|"}{.metadata.resourceVersion}{"|"}{.metadata.ownerReferences[*].uid}{"|"}{.spec.clusterServiceVersionNames[*]}'
plan_fields+='{"|"}{.spec.approval}{"|"}{.spec.approved}{"|"}{.status.phase}'
state=$(oc get installplan "${plan}" -n "${namespace}" --ignore-not-found -o "jsonpath=${plan_fields}")
IFS='|' read -r uid version owners csvs approval approved phase <<<"${state}"
if [[ "${uid}" != "${plan_uid}" || "${owners}" != "${sub_uid}" || "${csvs}" != "${target}" ||
      "${approval}" != Manual || "${approved}" != false || "${phase}" != RequiresApproval ]]; then
  exit 0
fi

# A recreated Subscription can lack installedCSV while its old CSV remains.
# Ignore CSVs copied into this dedicated operator namespace by OLM.
csv=$(oc get clusterserviceversions.operators.coreos.com -n "${namespace}" \
  -l '!olm.copiedFrom' -o name)
if [[ -n "${csv}" ]]; then
  echo "Leaving InstallPlans manual because the namespace already has an operator CSV."
  exit 0
fi

# An existing broker may also use an externally managed operator.
kafka_resources=$(oc api-resources --api-group=kafka.strimzi.io -o name)
if grep -Fxq kafkas.kafka.strimzi.io <<<"${kafka_resources}"; then
  broker=$(oc get kafkas.kafka.strimzi.io osac-kafka -n "${namespace}" --ignore-not-found -o name)
  if [[ -n "${broker}" ]]; then
    echo "Leaving InstallPlans manual because Kafka already exists."
    exit 0
  fi
fi

echo "Approving initial AMQ Streams InstallPlan ${plan}."
oc patch installplan "${plan}" -n "${namespace}" --type merge \
  -p "{\"metadata\":{\"resourceVersion\":\"${version}\"},\"spec\":{\"approved\":true}}"
