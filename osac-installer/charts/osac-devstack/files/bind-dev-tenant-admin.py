"""Create the sample administrator's User and tenant-scoped RoleBinding."""

import json
import os
import subprocess
import sys
from urllib.parse import urlencode


def main():
    host, port, ca, tenant, username, subject, *forwarded = sys.argv[1:]
    token = sys.stdin.read().strip()
    curl = [
        "curl",
        "--silent",
        "--show-error",
        "--config",
        "-",
        "--cacert",
        ca,
        "--noproxy",
        host,
        "--connect-timeout",
        "10",
        "--max-time",
        "30",
    ]
    if forwarded:
        curl.extend(["--connect-to", f"{host}:{port}:127.0.0.1:{forwarded[0]}"])
    connect_to = os.environ.get("CONNECT_TO", "")
    if connect_to:
        # The Gateway serves the internal hostname; the TCP connection
        # goes to its Service, TLS presents the internal hostname.
        curl.extend(["--connect-to", f"{host}:{port}:{connect_to}"])

    def request(path, body=None):
        args = [*curl, "--write-out", "\n%{http_code}", f"https://{host}:{port}/api/private/v1/{path}"]
        if body is not None:
            args.extend(["-H", "Content-Type: application/json", "--data", json.dumps(body)])
        response = subprocess.run(
            args, input=f'header = "Authorization: Bearer {token}"\n', text=True, capture_output=True, check=True
        )
        data, code = response.stdout.rsplit("\n", 1)
        return int(code), data

    def ensure(resource, name, spec, **fields):
        metadata = {"name": name, "tenant": tenant}
        code, data = request(resource, {"metadata": metadata, "spec": spec, **fields})
        if code in (200, 201):
            return json.loads(data)
        if code == 409:
            query = urlencode(
                {
                    "filter": f"this.metadata.name == {json.dumps(name)} && "
                    f"this.metadata.tenant == {json.dumps(tenant)} && "
                    "this.metadata.deletion_timestamp == null"
                }
            )
            code, data = request(f"{resource}?{query}")
            if code == 200:
                items = json.loads(data).get("items", [])
                if len(items) == 1:
                    return items[0]
        raise SystemExit(f"Unable to provision {resource}/{name} in {tenant} (HTTP {code})")

    name = username.replace("_", "-")
    user = ensure("users", name, {"username": username, "enabled": True}, status={"keycloak_user_id": subject})
    if user["spec"]["username"] != username or not user["spec"].get("enabled"):
        raise SystemExit(f"Existing User {name} does not match the sample administrator")
    if user.get("status", {}).get("keycloak_user_id", subject) != subject:
        raise SystemExit(f"Existing User {name} belongs to another Keycloak identity")

    binding = ensure(
        "role_bindings",
        f"{tenant}-{name}",
        {"role": {"name": "tenant-admin", "tenant": "shared"}, "users": [{"id": user["id"]}]},
    )
    spec = binding["spec"]
    if (
        spec["role"].get("name") != "tenant-admin"
        or spec["role"].get("tenant") != "shared"
        or [ref["id"] for ref in spec["users"]] != [user["id"]]
    ):
        raise SystemExit(f"Existing RoleBinding for {name} does not match the sample administrator")


if __name__ == "__main__":
    main()
