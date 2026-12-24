#!/usr/bin/env python3
"""JSON helpers used by the Keycloak hook scripts."""

import json
import sys


def main() -> None:
    action, *args = sys.argv[1:]

    if action == "access-token":
        print(json.load(sys.stdin)["access_token"])
    elif action == "client-definition":
        path, client_id = args
        with open(path, encoding="utf-8") as source:
            client = next(c for c in json.load(source)["clients"] if c["clientId"] == client_id)
        json.dump(client, sys.stdout, separators=(",", ":"))
    elif action == "client-id":
        client_id = args[0]
        clients = json.load(sys.stdin)
        print(next((c["id"] for c in clients if c["clientId"] == client_id), ""))
    elif action == "set-secret":
        client = json.loads(args[0])
        client["secret"] = sys.stdin.read()
        json.dump(client, sys.stdout, separators=(",", ":"))
    elif action == "scope-changes":
        client, realm, defaults, optional = map(json.loads, args)
        scope_ids = {scope["name"]: scope["id"] for scope in realm}
        removals, additions = [], []
        for kind, desired, scopes in (
            ("default", client["defaultClientScopes"], defaults),
            ("optional", client["optionalClientScopes"], optional),
        ):
            current = {scope["name"]: scope["id"] for scope in scopes}
            for name in sorted(current.keys() - set(desired)):
                removals.append(f"DELETE {kind} {current[name]}")
            for name in sorted(set(desired) - current.keys()):
                if name not in scope_ids:
                    sys.exit(f"Required client scope {name} is missing from the realm.")
                additions.append(f"PUT {kind} {scope_ids[name]}")
        print("\n".join(removals + additions))
    elif action == "role-definition":
        path, role_name = args
        with open(path, encoding="utf-8") as source:
            role = next(r for r in json.load(source)["roles"]["realm"] if r["name"] == role_name)
        json.dump(role, sys.stdout, separators=(",", ":"))
    elif action == "user-id":
        print(json.load(sys.stdin)["id"])
    elif action == "has-realm-role":
        role_name = args[0]
        names = {role["name"] for role in json.load(sys.stdin)}
        sys.exit(0 if role_name in names else 1)
    elif action == "escape-string":
        print(json.dumps(args[0])[1:-1])
    else:
        sys.exit(f"Unknown Keycloak JSON helper action: {action}")


if __name__ == "__main__":
    main()
