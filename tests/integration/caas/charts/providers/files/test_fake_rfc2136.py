"""Route 53 protocol checks for the CaaS authoritative DNS fixture."""

from __future__ import annotations

import base64
import json
import os
import secrets
import subprocess
import sys
import threading
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer

import pytest

pytest.importorskip("dns")
boto3 = pytest.importorskip("boto3")
botocore = pytest.importorskip("botocore")
import dns.rcode  # noqa: E402
import dns.update  # noqa: E402

from fake_rfc2136 import AdminHandler, Route53Handler, State  # noqa: E402


@pytest.fixture
def route53(monkeypatch: pytest.MonkeyPatch):
    """Serve an isolated Route 53 API backed by the DNS fixture's record state."""
    monkeypatch.setenv("DNS_ZONE", "caas-it.test")
    monkeypatch.setenv("DNS_RFC2136_KEY_NAME", "caas-it-update.")
    monkeypatch.setenv("DNS_RFC2136_KEY_SECRET", base64.b64encode(secrets.token_bytes(32)).decode())
    server = ThreadingHTTPServer(("127.0.0.1", 0), Route53Handler)
    server.state = State()
    admin = ThreadingHTTPServer(("127.0.0.1", 0), AdminHandler)
    admin.state = server.state
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    admin_thread = threading.Thread(target=admin.serve_forever, daemon=True)
    thread.start()
    admin_thread.start()
    endpoint = f"http://127.0.0.1:{server.server_port}"
    monkeypatch.setenv("AWS_ENDPOINT_URL", endpoint)
    client = boto3.client(
        "route53",
        region_name="us-east-1",
        aws_access_key_id=secrets.token_urlsafe(16),
        aws_secret_access_key=secrets.token_urlsafe(32),
    )
    assert client.meta.endpoint_url == endpoint
    try:
        yield client, server.state, f"http://127.0.0.1:{admin.server_port}"
    finally:
        server.shutdown()
        server.server_close()
        admin.shutdown()
        admin.server_close()
        thread.join(timeout=3)
        admin_thread.join(timeout=3)


def test_route53_create_wait_query_and_delete(route53) -> None:
    """Accept the production AWS client's endpoint lifecycle operations."""
    client, state, _ = route53
    zones = client.list_hosted_zones()["HostedZones"]
    assert len(zones) == 1
    zone_id = zones[0]["Id"]
    assert zones[0]["Name"] == "caas-it.test."
    assert client.list_resource_record_sets(HostedZoneId=zone_id)["ResourceRecordSets"] == []

    record = {
        "Name": "api.cluster.caas-it.test.",
        "Type": "A",
        "TTL": 1800,
        "ResourceRecords": [{"Value": "192.0.2.10"}],
    }
    change = client.change_resource_record_sets(
        HostedZoneId=zone_id,
        ChangeBatch={"Changes": [{"Action": "UPSERT", "ResourceRecordSet": record}]},
    )
    client.get_waiter("resource_record_sets_changed").wait(
        Id=change["ChangeInfo"]["Id"], WaiterConfig={"Delay": 1, "MaxAttempts": 2}
    )
    assert client.list_resource_record_sets(HostedZoneId=zone_id)["ResourceRecordSets"] == [record]
    assert state.snapshot()["records"] == [
        {"name": record["Name"], "type": "A", "ttl": 1800, "values": ["192.0.2.10"]}
    ]

    client.change_resource_record_sets(
        HostedZoneId=zone_id,
        ChangeBatch={"Changes": [{"Action": "DELETE", "ResourceRecordSet": record}]},
    )
    assert client.list_resource_record_sets(HostedZoneId=zone_id)["ResourceRecordSets"] == []
    assert state.snapshot()["records"] == []


def test_route53_rejects_doctype(route53) -> None:
    """Reject entity declarations before they reach the Route 53 record store."""
    _, state, _ = route53
    endpoint = os.environ["AWS_ENDPOINT_URL"]
    request = urllib.request.Request(
        endpoint + "/2013-04-01/hostedzone/ZCAASITFIXTURE/rrset",
        data=b'<!DOCTYPE ChangeResourceRecordSetsRequest [<!ENTITY x "expanded">]>'
        b'<ChangeResourceRecordSetsRequest>&x;</ChangeResourceRecordSetsRequest>',
        headers={"Content-Type": "application/xml"},
        method="POST",
    )

    with pytest.raises(urllib.error.HTTPError) as failure:
        urllib.request.urlopen(request, timeout=5)

    assert failure.value.code == 400
    assert state.snapshot()["records"] == []


def test_production_route53_module_uses_fixture(route53, monkeypatch, tmp_path) -> None:
    """Run the shipped Amazon module against the fixture's AWS API boundary."""
    _, state, _ = route53
    monkeypatch.setenv("AWS_ACCESS_KEY_ID", secrets.token_urlsafe(16))
    monkeypatch.setenv("AWS_SECRET_ACCESS_KEY", secrets.token_urlsafe(32))
    monkeypatch.setenv("AWS_DEFAULT_REGION", "us-east-1")
    playbook = tmp_path / "route53.yaml"
    playbook.write_text(
        """---
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Publish the managed API record
      amazon.aws.route53:
        state: present
        zone: caas-it.test
        record: api.cluster.caas-it.test
        type: A
        ttl: 1800
        value: 192.0.2.10
        wait: true
        overwrite: true
        access_key: "{{ lookup('env', 'AWS_ACCESS_KEY_ID') }}"
        secret_key: "{{ lookup('env', 'AWS_SECRET_ACCESS_KEY') }}"
      no_log: true
    - name: Remove the managed API record
      amazon.aws.route53:
        state: absent
        zone: caas-it.test
        record: api.cluster.caas-it.test
        type: A
        wait: true
        access_key: "{{ lookup('env', 'AWS_ACCESS_KEY_ID') }}"
        secret_key: "{{ lookup('env', 'AWS_SECRET_ACCESS_KEY') }}"
      no_log: true
    - name: Publish the managed ingress wildcard
      amazon.aws.route53:
        state: present
        zone: caas-it.test
        record: "*.apps.cluster.caas-it.test"
        type: A
        ttl: 1800
        value: 192.0.2.11
        wait: true
        overwrite: true
        access_key: "{{ lookup('env', 'AWS_ACCESS_KEY_ID') }}"
        secret_key: "{{ lookup('env', 'AWS_SECRET_ACCESS_KEY') }}"
      no_log: true
    - name: Remove the managed ingress wildcard
      amazon.aws.route53:
        state: absent
        zone: caas-it.test
        record: "*.apps.cluster.caas-it.test"
        type: A
        wait: true
        access_key: "{{ lookup('env', 'AWS_ACCESS_KEY_ID') }}"
        secret_key: "{{ lookup('env', 'AWS_SECRET_ACCESS_KEY') }}"
      no_log: true
"""
    )

    result = subprocess.run(
        [
            "ansible-playbook",
            "-i",
            "localhost,",
            "-c",
            "local",
            "-e",
            json.dumps({"ansible_python_interpreter": sys.executable}),
            str(playbook),
        ],
        check=False,
        capture_output=True,
        text=True,
        env=os.environ.copy(),
    )
    assert result.returncode == 0, result.stdout + result.stderr + repr(state.snapshot())
    assert state.snapshot()["updates"] == 4
    assert state.snapshot()["records"] == []


def test_scoped_dns_write_failure_and_recovery(route53) -> None:
    """Fail one owner through the admin control and recover both DNS protocols."""
    client, state, admin_url = route53
    name = "api.cluster.caas-it.test."
    record = {
        "Name": name,
        "Type": "A",
        "TTL": 1800,
        "ResourceRecords": [{"Value": "192.0.2.10"}],
    }

    def set_failure(enabled: bool) -> None:
        request = urllib.request.Request(
            f"{admin_url}/__admin/write-failure",
            data=json.dumps({"name": name, "enabled": enabled}).encode(),
            headers={"Content-Type": "application/json"},
            method="PUT",
        )
        with urllib.request.urlopen(request, timeout=5) as response:
            assert response.status == 204

    set_failure(True)
    assert state.snapshot()["failedWrites"] == [name]

    update = dns.update.Update("caas-it.test.")
    update.add(name, 1800, "A", "192.0.2.10")
    assert state.update(update) == dns.rcode.SERVFAIL

    with pytest.raises(botocore.exceptions.ClientError) as failure:
        client.change_resource_record_sets(
            HostedZoneId="ZCAASITFIXTURE",
            ChangeBatch={"Changes": [{"Action": "CREATE", "ResourceRecordSet": record}]},
        )
    assert failure.value.response["ResponseMetadata"]["HTTPStatusCode"] == 503
    assert state.snapshot()["records"] == []

    set_failure(False)
    assert state.update(update) == dns.rcode.NOERROR
    assert state.snapshot()["failedWrites"] == []
    assert state.snapshot()["records"] == [
        {"name": name, "type": "A", "ttl": 1800, "values": ["192.0.2.10"]}
    ]
