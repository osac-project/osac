import json
import sys
from collections import Counter
from pathlib import Path
from typing import TypedDict

FIELDS = {
    "organizations": {"id", "ownerRef"},
    "tenants": {"id", "ownerRef"},
    "subscriptions": {"id", "organizationId"},
    "mappings": {"organizationId", "tenantId"},
}


class Issue(TypedDict):
    collection: str
    row: int | None
    code: str


def unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("Duplicate JSON field")
        result[key] = value
    return result


def load_manifest(path: Path) -> dict[str, list[dict[str, str]]]:
    document: object = json.loads(
        path.read_text(encoding="utf-8"), object_pairs_hook=unique_object
    )
    if not isinstance(document, dict) or document.keys() != FIELDS.keys():
        raise ValueError("Invalid inventory collections")

    manifest: dict[str, list[dict[str, str]]] = {}
    for collection, fields in FIELDS.items():
        rows = document[collection]
        if not isinstance(rows, list):
            raise ValueError("Inventory collection must be an array")
        manifest[collection] = []
        for row in rows:
            if not isinstance(row, dict) or row.keys() != fields:
                raise ValueError("Invalid inventory row fields")
            parsed: dict[str, str] = {}
            for key in fields:
                value = row[key]
                if not isinstance(value, str) or not value or value != value.strip():
                    raise ValueError(
                        "Inventory values must be nonempty strings without outer whitespace"
                    )
                parsed[key] = value
            manifest[collection].append(parsed)
    return manifest


def verify(manifest: dict[str, list[dict[str, str]]]) -> list[Issue]:
    issues: list[Issue] = []
    id_counts: dict[str, Counter[str]] = {}
    for collection in ("organizations", "tenants", "subscriptions"):
        records = manifest[collection]
        counts = Counter(record["id"] for record in records)
        id_counts[collection] = counts
        if not records:
            issues.append(Issue(collection=collection, row=None, code="empty_inventory"))
        for index, record in enumerate(records, start=1):
            if counts[record["id"]] > 1:
                issues.append(Issue(collection=collection, row=index, code="duplicate_id"))

    organization_owners = {row["id"]: row["ownerRef"] for row in manifest["organizations"]}
    tenant_owners = {row["id"]: row["ownerRef"] for row in manifest["tenants"]}
    organizations_by_owner = Counter(organization_owners.values())
    tenants_by_owner = Counter(tenant_owners.values())
    mappings = manifest["mappings"]
    mappings_by_organization = Counter(row["organizationId"] for row in mappings)
    mappings_by_tenant = Counter(row["tenantId"] for row in mappings)
    verified_organizations: set[str] = set()
    for index, mapping in enumerate(mappings, start=1):
        organization_id, tenant_id = mapping["organizationId"], mapping["tenantId"]
        if mappings_by_organization[organization_id] > 1 or mappings_by_tenant[tenant_id] > 1:
            issues.append(Issue(collection="mappings", row=index, code="ambiguous_mapping"))
        elif id_counts["organizations"][organization_id] != 1:
            issues.append(Issue(collection="mappings", row=index, code="organization_not_verified"))
        elif id_counts["tenants"][tenant_id] != 1:
            issues.append(Issue(collection="mappings", row=index, code="tenant_not_verified"))
        else:
            owner = organization_owners[organization_id]
            if owner != tenant_owners[tenant_id]:
                issues.append(Issue(collection="mappings", row=index, code="ownership_mismatch"))
            elif organizations_by_owner[owner] > 1 or tenants_by_owner[owner] > 1:
                issues.append(Issue(collection="mappings", row=index, code="ambiguous_ownership"))
            else:
                verified_organizations.add(organization_id)

    for index, organization in enumerate(manifest["organizations"], start=1):
        if not mappings_by_organization[organization["id"]]:
            issues.append(Issue(collection="organizations", row=index, code="missing_mapping"))
    for index, subscription in enumerate(manifest["subscriptions"], start=1):
        if subscription["organizationId"] not in verified_organizations:
            issues.append(
                Issue(collection="subscriptions", row=index, code="hold_on_original_source")
            )
    return issues


def main(args: list[str]) -> int:
    if len(args) != 1:
        print("Usage: verify_mapping.py MANIFEST.json", file=sys.stderr)
        return 2

    try:
        manifest = load_manifest(Path(args[0]))
    except (OSError, ValueError):
        print(
            "Unable to read the manifest. Check the file and the documented JSON schema.",
            file=sys.stderr,
        )
        return 2

    issues = verify(manifest)
    # Report row numbers and fixed codes only. Input IDs and ownership references stay local.
    report = {
        "mappingCheck": "hold" if issues else "passed",
        "activation": "hold_group" if issues else "pending_live_verification",
        "counts": {collection: len(records) for collection, records in manifest.items()},
        "issues": issues,
    }
    print(json.dumps(report, indent=2))
    return 1 if issues else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
