"""Shared inputs for tests that render AAP tasks in isolation."""

from pathlib import Path

import yaml

_COMMON_LABELS = Path(__file__).resolve().parents[2] / "group_vars/all/osac_common_labels.yaml"
CLUSTER_ORDER_LABEL = yaml.safe_load(_COMMON_LABELS.read_text(encoding="utf-8"))["cluster_order_label"]
