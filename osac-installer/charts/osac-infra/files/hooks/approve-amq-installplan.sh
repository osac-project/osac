#!/usr/bin/env bash
set -euo pipefail

namespace=osac-kafka

echo "Checking for the initial AMQ Streams InstallPlan..."
while true; do
  # Read both fields from one Subscription version. Once OLM records an
  # installed CSV, its plan reference may point at a pending upgrade.
  state=$(oc get subscriptions.operators.coreos.com amq-streams -n "${namespace}" \
    --ignore-not-found -o jsonpath='{.status.installedCSV}{"|"}{.status.installPlanRef.name}')
  IFS='|' read -r installed plan <<<"${state}"
  if [[ -z "${state}" || -n "${installed}" ]]; then
    echo "No AMQ Streams installation to bootstrap."
    exit 0
  fi

  # A recreated Subscription can lack installedCSV while its old CSV remains.
  csv=$(oc get clusterserviceversions.operators.coreos.com -n "${namespace}" \
    -l "operators.coreos.com/amq-streams.${namespace}" -o name)
  if [[ -n "${csv}" ]]; then
    echo "Leaving InstallPlans manual because AMQ Streams already has a CSV."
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

  if [[ -n "${plan}" ]]; then
    echo "Approving initial AMQ Streams InstallPlan ${plan}."
    oc patch installplan "${plan}" -n "${namespace}" --type merge -p '{"spec":{"approved":true}}'
    exit 0
  fi
  sleep 10
done
