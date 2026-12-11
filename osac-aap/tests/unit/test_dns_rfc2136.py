"""Run the real Ansible DNS role against a loopback DNS protocol double."""

import json
import os
import socket
import subprocess
import sys
from pathlib import Path

import dns.flags
import dns.name
import dns.rdataclass
import dns.rdatatype
import dns.rcode
import dns.rrset
import pytest

from .rfc2136_fake_server import FakeRFC2136Server

ROOT = Path(__file__).resolve().parents[2]
ZONE = "clusters.example.test."
CLUSTER = "test-cluster"
KEY = "test-update."
MARKER = f"_osac-publish-api.{CLUSTER}.{ZONE}"
API_OWNERS = (f"api.{CLUSTER}.{ZONE}", f"api-int.{CLUSTER}.{ZONE}")
ADDRESS = "192.0.2.21"
PLAYBOOK = """\
- name: Exercise the RFC 2136 role
  hosts: localhost
  gather_facts: false
  tasks:
    - name: Call the driver
      ansible.builtin.include_role:
        name: "{{ test_role }}"
        tasks_from: "{{ test_operation }}"
    - name: Check the verified execution result
      when: test_verified is defined
      ansible.builtin.assert:
        that:
          - _dns_rfc2136_result.operation_verified is sameas test_verified
"""


@pytest.fixture
def server():
    with FakeRFC2136Server(ZONE, KEY) as fixture:
        yield fixture


def invoke(
    tmp_path, server, operation, *, success=True, protocol="tcp", algorithm=None, check=False, settings=None,
    verbose=False, **overrides
):
    playbook = tmp_path / "dns.yml"
    playbook.write_text(PLAYBOOK)
    variables = {
        "test_role": "dns.rfc2136.dns",
        "test_operation": operation,
        "dns_cluster_name": CLUSTER,
        "dns_base_domain": ZONE,
        "dns_endpoint_kind": "api",
        "dns_generation": 1,
        **overrides,
    }
    env = {key: value for key, value in os.environ.items() if not key.startswith("DNS_RFC2136_")}
    env.update(
        ANSIBLE_COLLECTIONS_PATH=str(ROOT / "collections"),
        ANSIBLE_NOCOLOR="1",
        DNS_RFC2136_SERVER="127.0.0.1",
        DNS_RFC2136_PORT=str(server.ports[protocol]),
        DNS_RFC2136_PROTOCOL=protocol,
        DNS_RFC2136_KEY_NAME=KEY,
        DNS_RFC2136_KEY_ALGORITHM=algorithm or server.state.key.algorithm.to_text().removesuffix("."),
        DNS_RFC2136_KEY_SECRET=server.secret,
    )
    env.update(settings or {})
    result = subprocess.run(
        [
            str(Path(sys.executable).with_name("ansible-playbook")),
            "-i", "localhost,", "-c", "local",
            "-e", json.dumps({"ansible_python_interpreter": sys.executable, **variables}),
            *(["--check"] if check else []), *(["-vvv"] if verbose else []), str(playbook),
        ],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    output = result.stdout + result.stderr
    for hidden in (server.secret, CLUSTER, MARKER, ADDRESS):
        assert hidden not in output, "DNS role leaked sensitive input"
    assert (result.returncode == 0) is success, output
    if not success:
        assert "RFC 2136" in output, output
    return output


def shape(rrset):
    return (
        rrset.name.to_text(), rrset.rdtype, rrset.deleting, rrset.ttl,
        {item.to_text() for item in rrset},
    )


def test_verified_execution_distinguishes_idempotent_success_from_check_mode(tmp_path, server):
    invoke(tmp_path, server, "initialize", check=True, test_verified=False)
    assert not server.state.requests
    invoke(tmp_path, server, "initialize", test_verified=True)
    invoke(tmp_path, server, "initialize", test_verified=True)
    assert len(server.state.applied_updates) == 1


@pytest.mark.parametrize(("role", "operation"), [
    ("dns.api.dns", "create"),
    ("dns.api.dns", "delete"),
    ("dns.rfc2136.dns", "main"),
    ("dns.rfc2136.dns", "create"),
    ("dns.rfc2136.dns", "delete"),
    ("nico.steps.external_access", "create"),
    ("nico.steps.external_access", "delete"),
    ("ci.steps.external_access", "create"),
    ("ci.steps.external_access", "delete"),
    ("osac.service.external_access", "caas_dns_publish"),
    ("osac.service.external_access", "caas_dns_delete"),
    ("osac.service.cluster_endpoints", "publish_public_dns_api"),
    ("osac.service.cluster_endpoints", "publish_public_dns_ingress"),
    ("osac.service.cluster_endpoints", "remove_public_dns_api"),
    ("osac.service.cluster_endpoints", "remove_public_dns_ingress"),
])
def test_legacy_entry_points_reject_bind_before_any_backend_io(tmp_path, server, role, operation):
    output = invoke(
        tmp_path, server, operation, success=False, verbose=True,
        test_role=role, dns_class="dns.rfc2136.dns",
        dns_zone=ZONE, dns_record_name=API_OWNERS[0], dns_record_value=ADDRESS,
        hosted_cluster_name=CLUSTER, hosted_cluster_base_domain=ZONE,
        external_access_base_domain=ZONE, external_access_supported_base_domains=[],
    )
    assert "RFC 2136 requires" in output
    assert API_OWNERS[0] not in output
    assert not server.state.requests


@pytest.mark.parametrize("operation", ["create", "delete"])
def test_legacy_dns_dispatch_preserves_noop(tmp_path, server, operation):
    output = invoke(
        tmp_path, server, operation, test_role="dns.api.dns", dns_class="dns.noop.dns",
        dns_zone=ZONE, dns_record_name=API_OWNERS[0], dns_record_value=ADDRESS,
    )
    assert "noop backend" in output
    assert not server.state.requests


@pytest.mark.parametrize(("operation", "state"), [("create", "present"), ("delete", "absent")])
def test_legacy_dns_dispatch_preserves_route53(tmp_path, server, operation, state):
    modules = tmp_path / "collections/ansible_collections/amazon/aws/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "route53.py").write_text(
        "import os\n"
        "from pathlib import Path\n"
        "from ansible.module_utils.basic import AnsibleModule\n"
        "module = AnsibleModule(argument_spec={name: {'type': 'raw'} for name in "
        "'state zone record type ttl value wait overwrite access_key secret_key'.split()})\n"
        "Path(os.environ['OSAC_TEST_ROUTE53_CAPTURE']).write_text(module.params['state'])\n"
        "module.exit_json(changed=True)\n"
    )
    capture = tmp_path / "route53-state"
    invoke(
        tmp_path, server, operation, test_role="dns.api.dns", dns_class="dns.route53.dns",
        dns_zone=ZONE, dns_record_name=API_OWNERS[0], dns_record_value=ADDRESS,
        dns_record_type="A", dns_record_ttl=1800, dns_record_overwrite=True,
        settings={
            "ANSIBLE_COLLECTIONS_PATH": os.pathsep.join((str(tmp_path / "collections"), str(ROOT / "collections"))),
            "ANSIBLE_COLLECTIONS_SCAN_SYS_PATH": "false",
            "OSAC_TEST_ROUTE53_CAPTURE": str(capture),
        },
    )
    assert capture.read_text() == state
    assert not server.state.requests


def test_initialize_requires_owner_absence_and_exact_readback(tmp_path, server):
    invoke(tmp_path, server, "initialize", dns_base_domain=ZONE.upper(), dns_cluster_name=CLUSTER.upper())
    update, = server.state.applied_updates
    prereq, = update.prerequisite
    assert shape(prereq) == (MARKER, dns.rdatatype.ANY, dns.rdataclass.NONE, 0, set())
    assert len(update.update) == 1
    assert shape(update.update[0])[:3] == (MARKER, dns.rdatatype.TXT, None)
    assert shape(update.update[0])[-1] == {'"active:1"'}
    query, = server.state.queries
    assert query.had_tsig and not query.flags & dns.flags.RD
    invoke(tmp_path, server, "initialize")
    assert len(server.state.applied_updates) == 1
    assert not server.state.updates[-1].update


@pytest.mark.parametrize("rdtype,values", [
    ("A", (ADDRESS,)),
    ("TXT", ('"revoked:1"',)),
    ("TXT", ('"active:1"', '"extra"')),
    ("TXT", ('"active:1" "extra"',)),
])
def test_initialize_cannot_overwrite_an_existing_owner(tmp_path, server, rdtype, values):
    server.state.seed(MARKER, rdtype, *values)
    previous = server.state.records.copy()
    invoke(tmp_path, server, "initialize", success=False)
    assert server.state.records == previous
    assert not server.state.applied_updates


@pytest.mark.parametrize("operation,old,new,params", [
    ("initialize", None, 1, {}),
    ("activate_replacement", '"revoked:1"', 2, {"dns_generation": 2, "dns_predecessor_generation": 1}),
])
def test_retry_after_lost_acknowledgment(tmp_path, server, operation, old, new, params):
    if old:
        server.state.seed(MARKER, "TXT", old)
    server.state.drop_ack = True
    invoke(tmp_path, server, operation, protocol="udp", success=False, **params)
    invoke(tmp_path, server, operation, protocol="udp", **params)
    assert server.state.records[(dns.name.from_text(MARKER), dns.rdatatype.TXT)][1] == {f'"active:{new}"'}
    assert len(server.state.applied_updates) == 1
    assert set(server.state.transports) == {"udp"}


def test_fake_server_does_not_count_malformed_tcp_as_dns_traffic(server):
    # A complete TCP frame containing a DNS question with an invalid label type.
    wire = bytes.fromhex("0000 0000 0001 0000 0000 0000 80")
    with socket.create_connection(("127.0.0.1", server.ports["tcp"]), timeout=5) as connection:
        connection.sendall(len(wire).to_bytes(2, "big") + wire)
        assert connection.recv(1) == b""
    assert server.state.requests == 0
    assert not server.state.transports


def test_activate_requires_the_exact_revoked_predecessor(tmp_path, server):
    params = {"dns_generation": 2, "dns_predecessor_generation": 1}
    for values in [('"active:1"',), ('"revoked:2"',), ('"revoked:1"', '"extra"')]:
        server.state.seed(MARKER, "TXT", *values)
        invoke(tmp_path, server, "activate_replacement", success=False, **params)
    server.state.seed(MARKER, "TXT", '"revoked:1"')
    invoke(tmp_path, server, "activate_replacement", **params)
    update, = server.state.applied_updates
    assert [shape(rr) for rr in update.prerequisite] == [
        (MARKER, dns.rdatatype.TXT, None, 0, {'"revoked:1"'}),
    ]
    assert [shape(rr)[-1] for rr in update.update] == [set(), {'"active:2"'}]


@pytest.mark.parametrize("fault", ["unsigned_update", "unsigned_query", "nonauthoritative", "alias", "synthesized", "refused"])
def test_retry_requires_authenticated_literal_marker_evidence(tmp_path, server, fault):
    server.state.seed(MARKER, "A", ADDRESS)
    if fault == "synthesized":
        server.state.answer = [dns.rrset.from_text(MARKER, 1800, "IN", "TXT", '"active:1"')]
    elif fault == "alias":
        server.state.answer = [dns.rrset.from_text(MARKER, 1800, "IN", "CNAME", ZONE)]
    else:
        server.state.seed(MARKER, "TXT", '"active:1"')
        if fault == "nonauthoritative":
            server.state.authoritative = False
        else:
            setattr(server.state, "refuse_updates" if fault == "refused" else fault, True)
    invoke(tmp_path, server, "initialize", success=False)
    assert not server.state.applied_updates
    if fault in {"unsigned_update", "refused"}:
        assert not server.state.queries


@pytest.mark.parametrize("operation,overrides", [
    ("main", {}), ("create", {}), ("delete", {}),
    ("initialize", {"dns_generation": None}),
    ("initialize", {"dns_generation": True}),
    ("initialize", {"dns_generation": 1.5}),
    ("initialize", {"dns_generation": 2}),
    ("initialize", {"dns_predecessor_generation": 1}),
    ("activate_replacement", {"dns_generation": 3, "dns_predecessor_generation": 1}),
    ("initialize", {"dns_base_domain": "notclusters.example.test.", "dns_zone": ZONE}),
    ("initialize", {"dns_base_domain": r"evil\.clusters.example.test."}),
    ("initialize", {"dns_base_domain": ".".join(["a" * 62] * 4)}),
    ("initialize", {"dns_cluster_name": "bad_name"}),
    ("initialize", {"dns_cluster_name": True}),
    ("initialize", {"dns_cluster_name": 123}),
    ("initialize", {"dns_base_domain": False}),
    ("initialize", {"dns_zone": False}),
    ("initialize", {"dns_zone": ""}),
    ("initialize", {"dns_endpoint_kind": "*"}),
    ("initialize", {"algorithm": "hmac-sha1"}),
    ("initialize", {"algorithm": "hmac-md5"}),
])
def test_invalid_and_markerless_requests_never_reach_dns(tmp_path, server, operation, overrides):
    invoke(tmp_path, server, operation, success=False, **overrides)
    assert server.state.requests == 0


def test_check_mode_validates_without_dns(tmp_path, server):
    invoke(tmp_path, server, "initialize", check=True)
    invoke(tmp_path, server, "initialize", check=True, success=False, dns_generation=0)
    assert server.state.requests == 0


@pytest.mark.parametrize("settings", [
    {"DNS_RFC2136_SERVER": "dns.example.test"},
    {"DNS_RFC2136_SERVER": "fe80::1%eth0"},
    {"DNS_RFC2136_PORT": "65536"},
    {"DNS_RFC2136_PORT": "5.3"},
    {"DNS_RFC2136_PORT": ""},
    {"DNS_RFC2136_PROTOCOL": "http"},
    {"DNS_RFC2136_PROTOCOL": ""},
    {"DNS_RFC2136_KEY_ALGORITHM": ""},
    {"DNS_RFC2136_KEY_NAME": ""},
    {"DNS_RFC2136_KEY_SECRET": ""},
    {"DNS_RFC2136_KEY_SECRET": "not*base64"},
])
def test_invalid_connection_settings_do_not_contact_dns(tmp_path, server, settings):
    invoke(tmp_path, server, "initialize", success=False, settings=settings)
    assert server.state.requests == 0


@pytest.mark.parametrize("credential", ["DNS_RFC2136_KEY_NAME", "DNS_RFC2136_KEY_ALGORITHM", "DNS_RFC2136_KEY_SECRET"])
def test_bad_tsig_never_falls_back(tmp_path, server, credential):
    bad_settings = {
        "DNS_RFC2136_KEY_NAME": "different-key",
        "DNS_RFC2136_KEY_ALGORITHM": "hmac-sha384",
        "DNS_RFC2136_KEY_SECRET": "ZGlmZmVyZW50",
    }
    output = invoke(tmp_path, server, "initialize", success=False, settings={credential: bad_settings[credential]})
    assert "Check DNS_RFC2136_KEY_NAME, DNS_RFC2136_KEY_ALGORITHM" in output
    assert server.state.requests == 1
    assert not server.state.updates and not server.state.queries and not server.state.records


def test_explicit_parent_zone_owns_nested_hosted_cluster_domain(tmp_path, server):
    base = f"hosted.{ZONE}"
    invoke(tmp_path, server, "initialize", dns_base_domain=base, dns_zone=ZONE)
    update, = server.state.applied_updates
    assert update.zone[0].name.to_text() == ZONE
    assert update.update[0].name.to_text() == f"_osac-publish-api.{CLUSTER}.{base}"


@pytest.mark.parametrize("protocol,algorithm", [("tcp", "hmac-sha256"), ("udp", "hmac-sha512")])
def test_publish_exact_rrsets_in_one_signed_update_per_endpoint(tmp_path, protocol, algorithm):
    api = f"api.{CLUSTER}.{ZONE}"
    internal = f"api-int.{CLUSTER}.{ZONE}"
    wildcard = f"*.apps.{CLUSTER}.{ZONE}"
    unrelated = f"other.{CLUSTER}.{ZONE}"
    ingress_marker = f"_osac-publish-ingress.{CLUSTER}.{ZONE}"
    with FakeRFC2136Server(ZONE, KEY, algorithm) as server:
        state = server.state
        state.seed(api, "TXT", '"keep"')
        state.seed(unrelated, "A", "192.0.2.90")
        state.seed(api, "A", "192.0.2.98", "192.0.2.99")
        preserved = {key: value for key, value in state.records.items() if value[1] in ({'"keep"'}, {"192.0.2.90"})}
        invoke(tmp_path, server, "initialize", protocol=protocol)
        invoke(tmp_path, server, "initialize", protocol=protocol, dns_endpoint_kind="ingress")
        for address, ttl in [(ADDRESS, None), (ADDRESS, None), ("192.0.2.22", None), ("192.0.2.22", 42)]:
            start = len(state.applied_updates)
            invoke(tmp_path, server, "publish", protocol=protocol, dns_address=address, dns_ttl=ttl)
            update, = state.applied_updates[start:]
            assert update.had_tsig and update.keyalgorithm.to_text() == algorithm + "."
            assert shape(update.prerequisite[0]) == (MARKER, dns.rdatatype.TXT, None, 0, {'"active:1"'})
            assert {shape(rr)[0] for rr in update.prerequisite[1:]} == {api, internal}
            expected = [
                (owner, dns.rdatatype.A, deletion, record_ttl, values)
                for owner in (api, internal)
                for deletion, record_ttl, values in (
                    (dns.rdataclass.ANY, 0, set()), (None, ttl or 1800, {address})
                )
            ]
            assert [shape(rr) for rr in update.update] == expected
            for owner in (api, internal):
                assert state.records[(dns.name.from_text(owner), dns.rdatatype.A)] == (ttl or 1800, {address})
        start = len(state.applied_updates)
        invoke(tmp_path, server, "publish", protocol=protocol, dns_endpoint_kind="ingress", dns_address=ADDRESS)
        update, = state.applied_updates[start:]
        assert shape(update.prerequisite[0]) == (ingress_marker, dns.rdatatype.TXT, None, 0, {'"active:1"'})
        assert [shape(rr)[0] for rr in update.update] == [wildcard, wildcard]
        assert state.records[(dns.name.from_text(wildcard), dns.rdatatype.A)] == (1800, {ADDRESS})
        assert all(state.records[key] == value for key, value in preserved.items())
        expected_queries = [
            (MARKER, dns.rdatatype.TXT),
            (ingress_marker, dns.rdatatype.TXT),
            *[(owner, dns.rdatatype.A) for owner in (api, internal) * 4],
            (wildcard, dns.rdatatype.A),
        ]
        assert [(query.question[0].name.to_text(), query.question[0].rdtype) for query in state.queries] == (
            expected_queries
        )
        assert all(query.had_tsig and not query.flags & dns.flags.RD for query in state.queries)
        assert set(state.transports) == {protocol}


def test_publish_fails_when_primary_acknowledges_but_caps_ttl(tmp_path, server):
    state = server.state
    state.seed(MARKER, "TXT", '"active:1"')
    state.max_zone_ttl = 300
    output = invoke(tmp_path, server, "publish", dns_address=ADDRESS, dns_ttl=600, success=False)
    update, = state.applied_updates
    assert shape(update.prerequisite[0]) == (MARKER, dns.rdatatype.TXT, None, 0, {'"active:1"'})
    for prefix in ("api", "api-int"):
        owner = dns.name.from_text(f"{prefix}.{CLUSTER}.{ZONE}")
        assert state.records[(owner, dns.rdatatype.A)] == (300, {ADDRESS})
    assert "Check the endpoint address and the primary's TTL policy" in output


@pytest.mark.parametrize("fault", ["wrong_address", "extra_address", "missing", "unsigned", "nonauthoritative"])
def test_publish_requires_exact_authoritative_readback(tmp_path, server, fault):
    state = server.state
    marker = f"_osac-publish-ingress.{CLUSTER}.{ZONE}"
    owner = f"*.apps.{CLUSTER}.{ZONE}"
    state.seed(marker, "TXT", '"active:1"')
    if fault == "unsigned":
        state.unsigned_query = True
    elif fault == "nonauthoritative":
        state.authoritative = False
    elif fault == "missing":
        state.answer = []
    else:
        values = ["192.0.2.200"]
        if fault == "extra_address":
            values.append(ADDRESS)
        state.answer = [dns.rrset.from_text(owner, 1800, "IN", "A", *values)]
    invoke(tmp_path, server, "publish", dns_endpoint_kind="ingress", dns_address=ADDRESS, success=False)
    assert len(state.applied_updates) == 1
    query, = state.queries
    assert query.question[0].name.to_text() == owner


@pytest.mark.parametrize("values", [(), ('"revoked:1"',), ('"active:2"',), ('"active:1"', '"other"')])
def test_stale_or_inexact_marker_cannot_publish(tmp_path, server, values):
    if values:
        server.state.seed(MARKER, "TXT", *values)
    server.state.seed(f"api.{CLUSTER}.{ZONE}", "A", "192.0.2.91")
    previous = server.state.records.copy()
    invoke(tmp_path, server, "publish", dns_address=ADDRESS, success=False)
    assert server.state.records == previous
    update, = server.state.updates
    assert shape(update.prerequisite[0]) == (MARKER, dns.rdatatype.TXT, None, 0, {'"active:1"'})
    assert not server.state.queries


def test_cname_conflict_rejects_the_entire_publication(tmp_path, server):
    server.state.seed(MARKER, "TXT", '"active:1"')
    server.state.seed(f"api-int.{CLUSTER}.{ZONE}", "CNAME", ZONE)
    previous = server.state.records.copy()
    invoke(tmp_path, server, "publish", dns_address=ADDRESS, success=False)
    assert server.state.records == previous
    assert not server.state.applied_updates


def test_unsigned_publication_response_cannot_confirm_success(tmp_path, server):
    server.state.seed(MARKER, "TXT", '"active:1"')
    server.state.unsigned_update = True
    invoke(tmp_path, server, "publish", dns_address=ADDRESS, success=False)
    assert len(server.state.applied_updates) == 1
    assert server.state.requests == 1


@pytest.mark.parametrize("overrides", [
    {"dns_address": None},
    {"dns_address": "2001:db8::1"},
    {"dns_address": "192.0.2.22/32"},
    {"dns_ttl": -1},
    {"dns_ttl": 2**31},
    {"dns_predecessor_generation": 1},
])
def test_invalid_publication_does_not_contact_dns(tmp_path, server, overrides):
    invoke(tmp_path, server, "publish", success=False, **({"dns_address": ADDRESS} | overrides))
    assert server.state.requests == 0


def seed_api_records(state):
    for owner in API_OWNERS:
        state.seed(owner, "A", ADDRESS)


def assert_cleanup_update(update, marker, owners, generation, expected):
    assert update.had_tsig
    prerequisite, = update.prerequisite
    if expected is None:
        assert shape(prerequisite) == (marker, dns.rdatatype.ANY, dns.rdataclass.NONE, 0, set())
    else:
        assert shape(prerequisite) == (marker, dns.rdatatype.TXT, None, 0, {f'"{expected}"'})

    revoked = f"revoked:{generation}"
    changes = []
    if expected is not None and expected != revoked:
        changes.append((marker, dns.rdatatype.TXT, dns.rdataclass.ANY, 0, set()))
    if expected != revoked:
        changes.append((marker, dns.rdatatype.TXT, None, 1800, {f'"{revoked}"'}))
    changes.extend((owner, dns.rdatatype.A, dns.rdataclass.ANY, 0, set()) for owner in owners)
    assert [shape(rrset) for rrset in update.update] == changes


@pytest.mark.parametrize("protocol", ["tcp", "udp"])
def test_revoke_each_endpoint_and_retry_preserving_other_data(tmp_path, server, protocol):
    state = server.state
    ingress_marker = f"_osac-publish-ingress.{CLUSTER}.{ZONE}"
    wildcard = f"*.apps.{CLUSTER}.{ZONE}"
    state.seed(API_OWNERS[0], "TXT", '"keep"')
    state.seed(f"other.{CLUSTER}.{ZONE}", "A", ADDRESS)
    preserved = state.records.copy()
    for kind in ("api", "ingress"):
        invoke(tmp_path, server, "initialize", protocol=protocol, dns_endpoint_kind=kind)
        invoke(tmp_path, server, "publish", protocol=protocol, dns_endpoint_kind=kind, dns_address=ADDRESS)

    for kind, marker, owners in (("api", MARKER, API_OWNERS), ("ingress", ingress_marker, (wildcard,))):
        for expected in ("active:1", "revoked:1"):
            start = len(state.queries)
            invoke(tmp_path, server, "revoke_and_remove", protocol=protocol, dns_endpoint_kind=kind)
            assert_cleanup_update(state.applied_updates[-1], marker, owners, 1, expected)
            assert all(query.had_tsig and not query.flags & dns.flags.RD for query in state.queries[start:])
            assert [(q.question[0].name.to_text(), q.question[0].rdtype) for q in state.queries[start:]] == [
                (marker, dns.rdatatype.TXT),
                *((owner, dns.rdatatype.A) for owner in owners),
                (marker, dns.rdatatype.TXT),
            ]
        if kind == "api":
            assert (dns.name.from_text(wildcard), dns.rdatatype.A) in state.records
    for marker in (MARKER, ingress_marker):
        preserved[(dns.name.from_text(marker), dns.rdatatype.TXT)] = (1800, {'"revoked:1"'})
    assert state.records == preserved
    assert set(state.transports) == {protocol}


@pytest.mark.parametrize("generation", [1, 2])
def test_cleanup_wins_before_initialize_or_activation(tmp_path, server, generation):
    state = server.state
    params = {"dns_generation": generation}
    if generation == 2:
        state.seed(MARKER, "TXT", '"revoked:1"')
        params["dns_predecessor_generation"] = 1
    seed_api_records(state)
    invoke(tmp_path, server, "revoke_and_remove", **params)
    assert_cleanup_update(
        state.applied_updates[-1], MARKER, API_OWNERS, generation, "revoked:1" if generation == 2 else None
    )
    revoked = state.records.copy()
    assert revoked == {(dns.name.from_text(MARKER), dns.rdatatype.TXT): (1800, {f'"revoked:{generation}"'})}
    activate = "activate_replacement" if generation == 2 else "initialize"
    invoke(tmp_path, server, activate, success=False, **params)
    invoke(tmp_path, server, "publish", success=False, dns_generation=generation, dns_address=ADDRESS)
    assert state.records == revoked
    assert len(state.applied_updates) == 1


@pytest.mark.parametrize("generation", [1, 2])
def test_initialize_or_activation_wins_after_cleanup_selects_prerequisite(tmp_path, server, generation):
    state = server.state
    params = {"dns_generation": generation}
    if generation == 2:
        state.seed(MARKER, "TXT", '"revoked:1"')
        params["dns_predecessor_generation"] = 1

    def win_race(_):
        state.before_update = None
        state.seed(MARKER, "TXT", f'"active:{generation}"')
        seed_api_records(state)

    state.before_update = win_race
    output = invoke(tmp_path, server, "revoke_and_remove", success=False, **params)
    assert "DNS prerequisite failed" in output
    assert not state.applied_updates
    assert all((dns.name.from_text(owner), dns.rdatatype.A) in state.records for owner in API_OWNERS)
    invoke(tmp_path, server, "revoke_and_remove", **params)
    update, = state.applied_updates
    assert_cleanup_update(update, MARKER, API_OWNERS, generation, f"active:{generation}")


def test_stale_cleanup_and_publication_cannot_touch_replacement(tmp_path, server):
    state = server.state
    state.seed(MARKER, "TXT", '"active:1"')
    seed_api_records(state)
    invoke(tmp_path, server, "revoke_and_remove")
    invoke(tmp_path, server, "activate_replacement", dns_generation=2, dns_predecessor_generation=1)
    invoke(tmp_path, server, "publish", dns_generation=2, dns_address="192.0.2.22")
    replacement = state.records.copy()
    start = len(state.updates)
    invoke(tmp_path, server, "revoke_and_remove", success=False)
    assert len(state.updates) == start
    assert state.records == replacement

    applied_before = len(state.applied_updates)
    output = invoke(tmp_path, server, "publish", success=False, dns_address=ADDRESS)
    assert "DNS prerequisite failed" in output
    replay, = state.updates[start:]
    assert replay.had_tsig
    assert shape(replay.prerequisite[0]) == (MARKER, dns.rdatatype.TXT, None, 0, {'"active:1"'})
    assert len(state.applied_updates) == applied_before
    assert state.records == replacement


def test_in_flight_cleanup_retry_cannot_touch_replacement(tmp_path, server):
    state = server.state
    state.seed(MARKER, "TXT", '"revoked:1"')
    replacement_address = "192.0.2.22"

    def publish_replacement(_):
        state.before_update = None
        state.seed(MARKER, "TXT", '"active:2"')
        for owner in API_OWNERS:
            state.seed(owner, "A", replacement_address)

    # The retry reads revoked:1, but generation 2 wins before the primary
    # evaluates the retry's signed prerequisite.
    state.before_update = publish_replacement
    output = invoke(tmp_path, server, "revoke_and_remove", success=False)
    assert "DNS prerequisite failed" in output
    update, = state.updates
    assert_cleanup_update(update, MARKER, API_OWNERS, 1, "revoked:1")
    assert not state.applied_updates
    assert state.records == {
        (dns.name.from_text(MARKER), dns.rdatatype.TXT): (1800, {'"active:2"'}),
        **{(dns.name.from_text(owner), dns.rdatatype.A): (1800, {replacement_address}) for owner in API_OWNERS},
    }


@pytest.mark.parametrize("marker", [(), ('"revoked:1"',), ('"active:2"', '"other"'), ('"active:2" "extra"',)])
def test_cleanup_cannot_infer_predecessor_or_accept_inexact_marker(tmp_path, server, marker):
    state = server.state
    if marker:
        state.seed(MARKER, "TXT", *marker)
    seed_api_records(state)
    previous = state.records.copy()
    invoke(tmp_path, server, "revoke_and_remove", success=False, dns_generation=2)
    assert not state.updates
    assert state.records == previous


def test_first_cleanup_cannot_overwrite_marker_owner_with_other_types(tmp_path, server):
    state = server.state
    state.seed(MARKER, "A", ADDRESS)
    seed_api_records(state)
    previous = state.records.copy()
    invoke(tmp_path, server, "revoke_and_remove", success=False)
    assert state.records == previous
    assert not state.applied_updates


@pytest.mark.parametrize("overrides", [
    {"dns_generation": None},
    {"dns_generation": 3, "dns_predecessor_generation": 1},
    {"dns_predecessor_generation": 1},
    {"dns_address": ADDRESS},
    {"dns_ttl": 1800},
    {"dns_base_domain": "notclusters.example.test.", "dns_zone": ZONE},
])
def test_invalid_cleanup_never_contacts_dns(tmp_path, server, overrides):
    invoke(tmp_path, server, "revoke_and_remove", success=False, **overrides)
    assert server.state.requests == 0


@pytest.mark.parametrize("fault", ["drop_ack", "unsigned_update", "refuse_updates"])
def test_cleanup_requires_signed_successful_update_before_readback(tmp_path, server, fault):
    state = server.state
    state.seed(MARKER, "TXT", '"active:1"')
    seed_api_records(state)
    before = state.records.copy()
    setattr(state, fault, True)
    output = invoke(tmp_path, server, "revoke_and_remove", success=False)
    assert len(state.queries) == 1
    if fault == "refuse_updates":
        assert "REFUSED" in output
        assert state.records == before
    else:
        assert state.records == {(dns.name.from_text(MARKER), dns.rdatatype.TXT): (1800, {'"revoked:1"'})}
    setattr(state, fault, False)
    invoke(tmp_path, server, "revoke_and_remove")
    expected = "active:1" if fault == "refuse_updates" else "revoked:1"
    assert_cleanup_update(state.applied_updates[-1], MARKER, API_OWNERS, 1, expected)


@pytest.mark.parametrize("fault", [
    "refused", "nonauthoritative", "unsigned", "missing_soa", "wrong_zone", "has_a", "wrong_marker", "extra_marker",
])
def test_cleanup_requires_exact_authoritative_readback_and_recovers(tmp_path, server, fault):
    state = server.state
    state.seed(MARKER, "TXT", '"active:1"')
    seed_api_records(state)

    def override(request, response):
        question = request.question[0]
        if not state.applied_updates:
            return False
        if fault in {"wrong_marker", "extra_marker"}:
            if question.rdtype == dns.rdatatype.TXT:
                values = ['"revoked:2"'] if fault == "wrong_marker" else ['"revoked:1"', '"other"']
                response.answer[:] = [dns.rrset.from_text(question.name, 1800, "IN", "TXT", *values)]
        elif question.name.to_text() == API_OWNERS[1]:
            if fault == "refused":
                response.set_rcode(dns.rcode.REFUSED)
            elif fault == "nonauthoritative":
                response.flags &= ~dns.flags.AA
            elif fault == "unsigned":
                return True
            elif fault == "missing_soa":
                response.authority.clear()
            elif fault == "wrong_zone":
                response.authority[0].name = dns.name.from_text(f"{CLUSTER}.{ZONE}")
            elif fault == "has_a":
                response.set_rcode(dns.rcode.NOERROR)
                response.answer.append(dns.rrset.from_text(question.name, 1800, "IN", "A", ADDRESS))
        return False

    state.query_override = override
    invoke(tmp_path, server, "revoke_and_remove", success=False)
    assert len(state.applied_updates) == 1
    state.query_override = None
    invoke(tmp_path, server, "revoke_and_remove")
    assert_cleanup_update(state.applied_updates[-1], MARKER, API_OWNERS, 1, "revoked:1")


@pytest.mark.parametrize("success", [True, False])
def test_cleanup_redacts_verbose_stdout_and_json_events(tmp_path, server, success):
    state = server.state
    state.seed(MARKER, "TXT", '"active:1"')
    seed_api_records(state)
    state.refuse_updates = not success
    output = invoke(tmp_path, server, "revoke_and_remove", success=success, verbose=True)
    if not success:
        assert "REFUSED" in output

    output = invoke(
        tmp_path, server, "revoke_and_remove", success=success,
        settings={"ANSIBLE_STDOUT_CALLBACK": "ansible.posix.json"},
    )
    hosts = [task["hosts"]["localhost"] for play in json.loads(output)["plays"] for task in play["tasks"]]
    assert any("censored" in host for host in hosts)
    assert any("REFUSED" in host.get("msg", "") for host in hosts) is not success
