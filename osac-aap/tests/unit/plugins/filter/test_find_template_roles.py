from pathlib import Path

import pydantic
import pytest
import yaml
from ansible.errors import AnsibleFilterError
import find_template_roles as filter_plugin

from find_template_roles import (
    AddOnOperatorTemplate,
    BaseTemplate,
    ClusterTemplate,
    ClusterTemplateSpecDefaults,
    ComputeInstanceTemplate,
    ComputeInstanceTemplateSpecDefaults,
    Collection,
    FilterModule,
    Metadata,
    ProtobufAnyValue,
    ProtobufType,
    TemplateParameter,
    TemplateParameterDefinition,
    TemplateTypeEnum,
    TypeMapping,
)


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

def _make_definition(**overrides: object) -> TemplateParameterDefinition:
    defaults = {"name": "test_param", "title": "Test", "description": "A test param"}
    defaults.update(overrides)
    return TemplateParameterDefinition(**defaults)


def _discover_osac_yamls(roles_dir: Path) -> list[Path]:
    yamls: list[Path] = []
    for ext in ("yaml", "yml"):
        yamls.extend(roles_dir.glob(f"*/meta/osac.{ext}"))
    return sorted(yamls)


def _load_metadata(roles_dir: Path, role_name: str) -> Metadata:
    for ext in ("yaml", "yml"):
        candidate = roles_dir / role_name / "meta" / f"osac.{ext}"
        if candidate.exists():
            with candidate.open("r", encoding="utf-8") as f:
                return Metadata.model_validate(yaml.safe_load(f))
    pytest.fail(f"osac.yaml not found for role {role_name}")


# ---------------------------------------------------------------------------
# TestTemplateParameterDefinitionDefaults
# ---------------------------------------------------------------------------

class TestTemplateParameterDefinitionDefaults:

    @pytest.mark.parametrize(
        ("value", "expected_type"),
        [
            ("hello", str),
            (42, int),
            (3.14, float),
            (True, bool),
        ],
        ids=["str", "int", "float", "bool"],
    )
    def test_scalar_defaults(self, value, expected_type):
        defn = _make_definition(default=value)
        assert defn.default == value
        assert isinstance(defn.default, expected_type)

    @pytest.mark.parametrize(
        ("value", "expected_type"),
        [
            ([], list),
            (["a", "b"], list),
            ({}, dict),
            ({"key": "val"}, dict),
        ],
        ids=["empty_list", "non_empty_list", "empty_dict", "non_empty_dict"],
    )
    def test_collection_defaults(self, value, expected_type):
        defn = _make_definition(default=value)
        assert defn.default == value
        assert isinstance(defn.default, expected_type)

    def test_none_default(self):
        defn = _make_definition()
        assert defn.default is None


# ---------------------------------------------------------------------------
# TestTemplateParameterFromDefinition
# ---------------------------------------------------------------------------

class TestTemplateParameterFromDefinition:

    @pytest.mark.parametrize(
        ("default_value", "ansible_type", "expected_proto_type"),
        [
            ("hello", "string", ProtobufType.STRING),
            (42, "int", ProtobufType.INT),
            (3.14, "float", ProtobufType.FLOAT),
            (True, "bool", ProtobufType.BOOL),
            ([], "list", ProtobufType.ANY),
            ({"k": "v"}, "dict", ProtobufType.ANY),
        ],
        ids=["str", "int", "float", "bool", "list", "dict"],
    )
    def test_type_mapping_and_default(
        self, default_value, ansible_type, expected_proto_type
    ):
        defn = _make_definition(default=default_value, type=ansible_type)
        param = TemplateParameter.from_definition(defn)

        assert param.type == expected_proto_type
        assert param.default is not None
        assert param.default.type == expected_proto_type
        assert param.default.value == default_value

    def test_none_default_produces_none(self):
        defn = _make_definition(default=None, type="string")
        param = TemplateParameter.from_definition(defn)
        assert param.default is None

    def test_unknown_ansible_type_falls_back_to_string(self):
        defn = _make_definition(type="unknown_type")
        param = TemplateParameter.from_definition(defn)
        assert param.type == ProtobufType.STRING


# ---------------------------------------------------------------------------
# TestProtobufAnyValueSerialization
# ---------------------------------------------------------------------------

class TestProtobufAnyValueSerialization:

    @pytest.mark.parametrize(
        ("default_value", "expected_type_url"),
        [
            ("hello", ProtobufType.STRING),
            (42, ProtobufType.INT),
            (3.14, ProtobufType.FLOAT),
            (True, ProtobufType.BOOL),
            ([], ProtobufType.ANY),
            ({"k": "v"}, ProtobufType.ANY),
        ],
        ids=["str", "int", "float", "bool", "list", "dict"],
    )
    def test_serialization_produces_correct_type_url(
        self, default_value, expected_type_url
    ):
        defn = _make_definition(default=default_value)
        param = TemplateParameter.from_definition(defn)
        dumped = param.default.model_dump(by_alias=True)

        assert "@type" in dumped
        assert dumped["@type"] == expected_type_url
        assert dumped["value"] == default_value

    def test_serialization_uses_alias_not_field_name(self):
        pav = ProtobufAnyValue(type=ProtobufType.STRING, value="test")
        dumped = pav.model_dump(by_alias=True)
        assert "@type" in dumped
        assert "type" not in dumped


# ---------------------------------------------------------------------------
# TestRealTemplateMetadata
# ---------------------------------------------------------------------------

def _roles_dir_path() -> Path:
    return (
        Path(__file__).resolve().parents[4]
        / "collections"
        / "ansible_collections"
        / "osac"
        / "templates"
        / "roles"
    )


def _builtin_templates(template_type: type[BaseTemplate]) -> list[BaseTemplate]:
    return [
        template
        for template in Collection(
            parent_path=_roles_dir_path().parents[2],
            name="osac.templates",
        ).templates()
        if isinstance(template, template_type)
    ]


def pytest_generate_tests(metafunc):
    if "osac_yaml_path" in metafunc.fixturenames:
        roles_dir = _roles_dir_path()
        paths = _discover_osac_yamls(roles_dir)
        metafunc.parametrize(
            "osac_yaml_path",
            paths,
            ids=[p.parent.parent.name for p in paths],
        )


class TestRealTemplateMetadata:

    def test_removed_cluster_node_defaults_are_not_metadata_fields(self):
        metadata = Metadata.model_validate(
            {
                "title": "Cluster",
                "default_node_request": [{"resourceClass": "fc430", "numberOfNodes": 3}],
                "allowed_resource_classes": ["fc430"],
            }
        )

        assert "default_node_request" not in metadata.model_dump()
        assert "allowed_resource_classes" not in metadata.model_dump()

    def test_roles_dir_exists(self, roles_dir):
        assert roles_dir.exists(), f"Template roles directory not found: {roles_dir}"

    def test_at_least_one_osac_yaml_found(self, roles_dir):
        yamls = _discover_osac_yamls(roles_dir)
        assert len(yamls) > 0, "No osac.yaml files found in template roles"

    def test_osac_yaml_parses(self, osac_yaml_path):
        with osac_yaml_path.open("r", encoding="utf-8") as f:
            data = yaml.safe_load(f)
        Metadata.model_validate(data)

    def test_parameters_produce_valid_template_parameters(self, osac_yaml_path):
        with osac_yaml_path.open("r", encoding="utf-8") as f:
            data = yaml.safe_load(f)
        metadata = Metadata.model_validate(data)
        for param_def in metadata.parameters:
            TemplateParameter.from_definition(param_def)

    def test_defaults_produce_valid_protobuf_serialization(self, osac_yaml_path):
        with osac_yaml_path.open("r", encoding="utf-8") as f:
            data = yaml.safe_load(f)
        metadata = Metadata.model_validate(data)
        for param_def in metadata.parameters:
            param = TemplateParameter.from_definition(param_def)
            if param.default is not None:
                dumped = param.default.model_dump(by_alias=True)
                assert "@type" in dumped
                assert "value" in dumped

    def test_accepts_east_west_ethernet_capability(self):
        metadata = Metadata.model_validate(
            {
                "title": "Netris",
                "template_type": "network",
                "capabilities": {
                    "supports_east_west_ethernet": True,
                },
            }
        )

        assert metadata.capabilities == {"supports_east_west_ethernet": True}

    def test_netris_metadata_contains_east_west_ethernet_capability(self):
        metadata = _load_metadata(_roles_dir_path(), "netris")

        assert metadata.capabilities["supports_east_west_ethernet"] is True
        assert "supports_east_west" not in metadata.capabilities

    @pytest.mark.parametrize("role_name", ["cudn_evpn", "netris", "openstack"])
    def test_network_metadata_is_ipv4_only(self, role_name):
        metadata = _load_metadata(_roles_dir_path(), role_name)

        assert metadata.capabilities["supports_ipv4"] is True
        assert metadata.capabilities["supports_ipv6"] is False
        assert metadata.capabilities["supports_dual_stack"] is False


# ---------------------------------------------------------------------------
# TestTypeMappingCompleteness
# ---------------------------------------------------------------------------

class TestTypeMappingCompleteness:

    @pytest.mark.parametrize(
        "key",
        ["str", "string", "list", "dict", "bool", "int", "float", "path", "json", "bytes"],
    )
    def test_ansible_string_keys_present(self, key):
        assert key in TypeMapping

    @pytest.mark.parametrize(
        "python_type",
        [str, int, float, bool, list, dict],
    )
    def test_python_builtin_types_present(self, python_type):
        assert python_type in TypeMapping


# ---------------------------------------------------------------------------
# TestMetadataTemplateTypes
# ---------------------------------------------------------------------------

class TestMetadataTemplateTypes:

    @pytest.mark.parametrize(
        ("role_name", "expected_dependencies"),
        [
            ("openshift_ai", ["authorino", "pipelines", "serverless", "servicemesh"]),
            ("amd_gpu", ["node-feature-discovery", "kmm"]),
            ("nvidia_gpu", ["node-feature-discovery"]),
            ("authorino", []),
            ("pipelines", []),
            ("serverless", []),
            ("servicemesh", []),
            ("node_feature_discovery", []),
            ("kmm", []),
            ("lso", []),
        ],
    )
    def test_open_shift_ai_operator_dependency_metadata(
        self, roles_dir, role_name, expected_dependencies
    ):
        metadata = _load_metadata(roles_dir, role_name)
        assert metadata.template_type == TemplateTypeEnum.addon_operator
        assert metadata.dependencies == expected_dependencies

    @pytest.mark.parametrize(
        ("role_name", "expected_namespace"),
        [
            ("openshift_ai", "redhat-ods-operator"),
            ("amd_gpu", "openshift-amd-gpu"),
            ("authorino", "openshift-operators"),
            ("nvidia_gpu", "nvidia-gpu-operator"),
            ("pipelines", "openshift-operators"),
            ("serverless", "openshift-serverless"),
            ("servicemesh", "openshift-operators"),
            ("node_feature_discovery", "openshift-nfd"),
            ("kmm", "openshift-kmm"),
            ("lso", "openshift-local-storage"),
        ],
    )
    def test_addon_operator_subscription_namespace(
        self, roles_dir, role_name, expected_namespace
    ):
        metadata = _load_metadata(roles_dir, role_name)
        with (roles_dir / role_name / "meta" / "osac.yaml").open(
            "r", encoding="utf-8"
        ) as metadata_file:
            raw_metadata = yaml.safe_load(metadata_file)

        assert metadata.template_type == TemplateTypeEnum.addon_operator
        assert raw_metadata["subscription_namespace"] == expected_namespace

    @pytest.mark.parametrize(
        ("role_name", "expected_package", "expected_channel", "expected_catalog"),
        [
            ("openshift_ai", "rhods-operator", "stable", "redhat-operators"),
            ("amd_gpu", "amd-gpu-operator", "alpha", "certified-operators"),
            ("authorino", "authorino-operator", "tech-preview-v1", "redhat-operators"),
            ("nvidia_gpu", "gpu-operator-certified", "stable", "certified-operators"),
            ("pipelines", "openshift-pipelines-operator-rh", "latest", "redhat-operators"),
            ("serverless", "serverless-operator", "stable", "redhat-operators"),
            ("servicemesh", "servicemeshoperator", "stable", "redhat-operators"),
            ("node_feature_discovery", "nfd", "stable", "redhat-operators"),
            ("kmm", "kernel-module-management", "stable", "redhat-operators"),
            ("lso", "local-storage-operator", "stable", "redhat-operators"),
        ],
    )
    def test_addon_operator_olm_metadata(
        self, roles_dir, role_name, expected_package, expected_channel, expected_catalog
    ):
        metadata = _load_metadata(roles_dir, role_name)

        assert metadata.package_name == expected_package
        assert metadata.channel == expected_channel
        assert metadata.catalog_source == expected_catalog
        assert metadata.catalog_source_namespace == "openshift-marketplace"

    @pytest.mark.parametrize(
        ("role_name", "expected_operator_group"),
        [
            ("openshift_ai", "rhods-operator"),
            ("amd_gpu", "kube-amd-gpu"),
            ("nvidia_gpu", "gpu-operator-certified"),
            ("kmm", "openshift-kmm"),
            ("node_feature_discovery", "openshift-nfd"),
            ("serverless", "openshift-serverless"),
            ("lso", "local-storage"),
        ],
    )
    def test_addon_operator_operator_group_metadata(
        self, roles_dir, role_name, expected_operator_group
    ):
        with (roles_dir / role_name / "meta" / "osac.yaml").open(
            "r", encoding="utf-8"
        ) as metadata_file:
            raw_metadata = yaml.safe_load(metadata_file)

        assert raw_metadata["operator_group_name"] == expected_operator_group

    @pytest.mark.parametrize(
        ("role_name", "expected_min_ocp_version"),
        [
            ("openshift_ai", "4.12.0"),
            ("node_feature_discovery", "4.6.0"),
        ],
    )
    def test_addon_operator_explicit_minimum_ocp_version(
        self, roles_dir, role_name, expected_min_ocp_version
    ):
        metadata = _load_metadata(roles_dir, role_name)

        assert metadata.min_ocp_version == expected_min_ocp_version
        assert metadata.max_ocp_version == ""

    @pytest.mark.parametrize(
        ("role_name", "expected_type"),
        [
            ("ocp_small", TemplateTypeEnum.cluster),
            ("ocp_virt_vm", TemplateTypeEnum.compute_instance),
            ("cudn_evpn", TemplateTypeEnum.network),
            ("agentless_net", TemplateTypeEnum.network),
            ("bm_host_agent_provisioning", TemplateTypeEnum.bare_metal_instance),
            ("vast_storage", TemplateTypeEnum.storage_provider),
            ("pure_storage", TemplateTypeEnum.storage_provider),
            ("cert_manager", TemplateTypeEnum.addon_operator),
        ],
    )
    def test_template_type_parsed_correctly(
        self, roles_dir, role_name, expected_type
    ):
        metadata = _load_metadata(roles_dir, role_name)
        assert metadata.template_type == expected_type

    def test_compute_instance_has_spec_defaults(self, roles_dir):
        metadata = _load_metadata(roles_dir, "ocp_virt_vm")
        assert metadata.spec_defaults is not None
        assert metadata.spec_defaults["boot_disk"] is not None

    def test_addon_operator_has_role_local_olm_metadata(self, roles_dir):
        metadata = _load_metadata(roles_dir, "cert_manager")

        assert metadata.package_name == "cert-manager"
        assert metadata.channel == "stable"
        assert metadata.catalog_source == "community-operators"
        assert metadata.catalog_source_namespace == "openshift-marketplace"

    def test_cluster_spec_defaults_serialize_current_api_fields(self):
        input_data = {
            "pull_secret": "legacy-pull-secret",
            "ssh_public_key": "legacy-ssh-public-key",
            "release_image": "legacy-release-image",
            "ssh_key": {
                "name": "shared-ssh-key",
                "project": "system",
                "shared": True,
                "tenant": "shared",
            },
            "network": {
                "pod_cidr": "10.128.0.0/14",
                "service_cidr": "172.30.0.0/16",
            },
            "version": {"name": "4-22-0"},
            "pull_secret_secret": {"name": "shared-pull-secret"},
        }
        expected = {
            key: value
            for key, value in input_data.items()
            if key not in {"pull_secret", "ssh_public_key", "release_image"}
        }

        defaults = ClusterTemplateSpecDefaults.model_validate(input_data)
        dumped = defaults.model_dump(mode="json", exclude_none=True)

        assert dumped == expected
        assert "pull_secret" not in dumped
        assert "ssh_public_key" not in dumped
        assert "release_image" not in dumped

    def test_builtin_cluster_templates_publish_version_default(self):
        templates = {
            template.name: template
            for template in _builtin_templates(ClusterTemplate)
        }
        expected_parameters = {
            "ocp_small": [],
            "ocp_ci_small": ["pull_secret"],
            "ocp_4_20_small_nico": [
                "pull_secret",
                "ip_block_id",
                "vpc_id",
                "vpc_prefix_id",
                "ssh_key_group_id",
            ],
            "ocp_4_20_ai_maas": [
                "enable_maas",
                "oidc_issuer",
                "oidc_client_id",
                "tenant_name",
                "tenant_admin_group",
                "tenants",
                "enable_observability",
                "enable_dashboard",
                "hardware_profiles",
                "external_models",
            ],
        }

        assert set(templates) == set(expected_parameters)

        for role_name, expected_names in expected_parameters.items():
            published = templates[role_name].model_dump(
                mode="json", exclude_none=True
            )

            assert published["spec_defaults"] == {
                "version": {"name": "4-22-0"}
            }
            parameter_names = [
                parameter["name"] for parameter in published["parameters"]
            ]
            assert parameter_names == expected_names

    def test_cluster_filter_serializes_publish_payload(self, monkeypatch):
        templates = _builtin_templates(ClusterTemplate)
        monkeypatch.setattr(
            filter_plugin,
            "find_template_roles",
            lambda requested: iter(templates),
        )

        payloads = FilterModule().filters()["find_cluster_template_roles"](
            ["osac.templates"]
        )

        assert len(payloads) == 4
        assert {payload["id"] for payload in payloads} == {
            "osac.templates.ocp_small",
            "osac.templates.ocp_ci_small",
            "osac.templates.ocp_4_20_small_nico",
            "osac.templates.ocp_4_20_ai_maas",
        }
        for payload in payloads:
            assert payload["spec_defaults"] == {
                "version": {"name": "4-22-0"}
            }
            assert "template_type" not in payload
            assert "release_image" not in payload["spec_defaults"]

    def test_compute_instance_filter_serializes_publish_payload(self, monkeypatch):
        templates = _builtin_templates(ComputeInstanceTemplate)
        assert len(templates) == 1
        monkeypatch.setattr(
            filter_plugin,
            "find_template_roles",
            lambda requested: iter(templates),
        )

        payloads = FilterModule().filters()["find_compute_instance_template_roles"](
            ["osac.templates"]
        )

        assert len(payloads) == 1
        assert payloads[0]["id"] == "osac.templates.ocp_virt_vm"
        assert payloads[0]["spec_defaults"] == {
            "boot_disk": {"size_gib": 10},
            "run_strategy": "COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS",
        }
        assert [
            parameter["name"] for parameter in payloads[0]["parameters"]
        ] == ["exposed_ports", "guest_os_family"]

    def test_cluster_pull_secret_reference_serialization(self):
        defaults = ClusterTemplateSpecDefaults.model_validate(
            {"pull_secret_secret": {"name": "shared-pull-secret"}}
        )

        template = ClusterTemplate(
            collection="osac.service",
            path=Path("roles/ocp_small"),
            name="ocp_small",
            parameters=[],
            spec_defaults=defaults,
        )
        dumped = template.model_dump(mode="json", exclude_none=True)

        assert dumped["metadata"] == {"name": "ocp-small", "tenant": "shared"}
        assert dumped["spec_defaults"] == {
            "pull_secret_secret": {"name": "shared-pull-secret"}
        }

    def test_compute_instance_disk_image_reference_uses_tenant(self):
        defaults = ComputeInstanceTemplateSpecDefaults.model_validate(
            {"disk_image": {"name": "rhel", "tenant": "shared"}}
        )

        assert defaults.model_dump(mode="json", exclude_none=True) == {
            "disk_image": {"name": "rhel", "tenant": "shared"}
        }

    def test_cluster_template_capabilities_are_published_from_role_metadata(self):
        templates = {
            template.name: template
            for template in _builtin_templates(ClusterTemplate)
        }

        capability = "supports_automatic_caas_endpoints"
        for role_name in ("ocp_small", "ocp_4_20_ai_maas"):
            published = templates[role_name].model_dump(mode="json", exclude_none=True)
            assert published["capabilities"][capability] is True

        for role_name in ("ocp_ci_small", "ocp_4_20_small_nico"):
            assert templates[role_name].capabilities.get(capability, False) is False

    def test_cluster_with_parameters(self, roles_dir):
        metadata = _load_metadata(roles_dir, "ocp_4_20_ai_maas")
        assert len(metadata.parameters) > 0
        param_names = [p.name for p in metadata.parameters]
        assert "hardware_profiles" in param_names
        assert "external_models" in param_names

    def test_validate_default_rejects_unsupported_type(self):
        with pytest.raises(pydantic.ValidationError):
            TemplateParameter(
                name="bad",
                title="Bad",
                description="Bad param",
                default=object(),
            )


# ---------------------------------------------------------------------------
# TestAddOnOperatorTemplate
# ---------------------------------------------------------------------------


def _make_addon_operator_template(**overrides: object) -> AddOnOperatorTemplate:
    defaults = {
        "collection": "osac.templates",
        "path": Path("roles/cert_manager"),
        "name": "cert_manager",
        "title": "cert-manager Operator",
        "description": "Installs cert-manager.",
        "parameters": [],
        "min_ocp_version": "4.14.0",
        "max_ocp_version": "4.16.0",
        "exclusions": ["other_operator"],
        "dependencies": ["dependency_operator"],
        "package_name": "cert-manager",
        "channel": "stable",
        "catalog_source": "community-operators",
        "catalog_source_namespace": "openshift-marketplace",
    }
    defaults.update(overrides)
    return AddOnOperatorTemplate(**defaults)


class TestAddOnOperatorTemplate:

    def test_filter_module_exposes_addon_operator_filter(self):
        filters = FilterModule().filters()

        assert "find_addon_operator_template_roles" in filters

    def test_registered_filter_returns_only_addon_operator_api_payload(
        self, monkeypatch
    ):
        addon_operator = _make_addon_operator_template(dependencies=[])
        cluster = ClusterTemplate(
            collection="osac.templates",
            path=Path("roles/ocp_small"),
            name="ocp_small",
            title="OpenShift Small Cluster",
            description="A cluster.",
            parameters=[],
        )
        monkeypatch.setattr(
            filter_plugin,
            "find_template_roles",
            lambda requested: iter([cluster, addon_operator]),
        )

        result = FilterModule().filters()["find_addon_operator_template_roles"](
            ["osac.templates"]
        )

        assert len(result) == 1
        assert result[0]["id"] == "osac.templates.cert_manager"
        assert "package_name" not in result[0]

    def test_registered_filter_orders_addon_operators_after_dependencies(
        self, monkeypatch
    ):
        dependency = _make_addon_operator_template(
            name="dependency_operator",
            path=Path("roles/dependency_operator"),
            title="Dependency Operator",
            dependencies=[],
        )
        dependent = _make_addon_operator_template(
            name="dependent_operator",
            path=Path("roles/dependent_operator"),
            dependencies=["dependency_operator"]
        )
        monkeypatch.setattr(
            filter_plugin,
            "find_template_roles",
            lambda requested: iter([dependent, dependency]),
        )

        result = FilterModule().filters()["find_addon_operator_template_roles"](
            ["osac.templates"]
        )

        assert [template["id"] for template in result] == [
            "osac.templates.dependency_operator",
            "osac.templates.dependent_operator",
        ]

    def test_serializes_api_fields_and_local_references(self):
        template = _make_addon_operator_template()
        dumped = template.model_dump(mode="json", by_alias=True, exclude_none=True)

        assert template.template_type == TemplateTypeEnum.addon_operator
        assert dumped["id"] == "osac.templates.cert_manager"
        assert dumped["metadata"] == {"name": "cert-manager", "tenant": "shared"}
        assert dumped["min_ocp_version"] == "4.14.0"
        assert dumped["max_ocp_version"] == "4.16.0"
        assert dumped["exclusions"] == [{"name": "other_operator"}]
        assert dumped["dependencies"] == [{"name": "dependency_operator"}]
        assert "package_name" not in dumped
        assert "channel" not in dumped
        assert "catalog_source" not in dumped
        assert "catalog_source_namespace" not in dumped
        assert "parameters" not in dumped
        assert "template_type" not in dumped

    def test_collection_templates_builds_addon_operator_from_metadata(self, tmp_path):
        role_path = tmp_path / "osac" / "templates" / "roles" / "cert_manager"
        metadata_path = role_path / "meta" / "osac.yaml"
        metadata_path.parent.mkdir(parents=True)
        metadata_path.write_text(
            yaml.safe_dump(
                {
                    "name": "cert-manager",
                    "title": "cert-manager Operator",
                    "description": "Installs cert-manager.",
                    "template_type": "addon_operator",
                    "min_ocp_version": "4.14.0",
                    "max_ocp_version": "4.16.0",
                    "exclusions": ["other_operator"],
                    "dependencies": ["dependency_operator"],
                    "package_name": "cert-manager",
                    "channel": "stable",
                    "catalog_source": "community-operators",
                    "catalog_source_namespace": "openshift-marketplace",
                }
            ),
            encoding="utf-8",
        )

        templates = list(
            Collection(parent_path=tmp_path, name="osac.templates").templates()
        )

        assert len(templates) == 1
        assert templates[0].model_dump(mode="json", exclude_none=True)["id"] == (
            "osac.templates.cert_manager"
        )
        assert templates[0].dependencies[0].name == "dependency_operator"

    def test_empty_version_bounds_are_allowed(self):
        template = _make_addon_operator_template(
            min_ocp_version="",
            max_ocp_version="",
            exclusions=[],
            dependencies=[],
        )

        assert template.min_ocp_version == ""
        assert template.max_ocp_version == ""
        assert template.exclusions == []
        assert template.dependencies == []

    @pytest.mark.parametrize(
        "field",
        ["package_name", "channel", "catalog_source", "catalog_source_namespace"],
    )
    def test_blank_olm_metadata_is_rejected(self, field):
        with pytest.raises(pydantic.ValidationError, match="must not be blank"):
            _make_addon_operator_template(**{field: " "})

    @pytest.mark.parametrize("title", ["", "   "])
    def test_blank_title_is_rejected(self, title):
        with pytest.raises(pydantic.ValidationError, match="title must not be blank"):
            _make_addon_operator_template(title=title)

    def test_title_is_trimmed(self):
        template = _make_addon_operator_template(title=" cert-manager Operator ")

        assert template.title == "cert-manager Operator"

    @pytest.mark.parametrize("field", ["exclusions", "dependencies"])
    def test_blank_operator_reference_is_rejected(self, field):
        with pytest.raises(pydantic.ValidationError, match="must not be blank"):
            _make_addon_operator_template(**{field: [" "]})

    @pytest.mark.parametrize("field", ["exclusions", "dependencies"])
    @pytest.mark.parametrize(
        "reference",
        [
            "cert_manager",
            " cert_manager ",
            "cert-manager",
            "osac.templates.cert_manager",
        ],
    )
    def test_self_reference_is_rejected(self, field, reference):
        with pytest.raises(pydantic.ValidationError, match="must not reference"):
            _make_addon_operator_template(**{field: [reference]})

    @pytest.mark.parametrize("field", ["exclusions", "dependencies"])
    def test_operator_references_must_be_lists(self, field):
        with pytest.raises(pydantic.ValidationError, match="must be a list"):
            _make_addon_operator_template(**{field: "dependency_operator"})

        with pytest.raises(pydantic.ValidationError, match="must be a list"):
            _make_addon_operator_template(**{field: None})

    def test_version_bounds_are_passed_through_without_local_validation(self):
        """Fulfillment-service owns OCP version validation."""
        template = _make_addon_operator_template(
            min_ocp_version="not-a-version",
            max_ocp_version="4.14.0-rc.01",
        )

        assert template.min_ocp_version == "not-a-version"
        assert template.max_ocp_version == "4.14.0-rc.01"


# ---------------------------------------------------------------------------
# Regression Tests
# ---------------------------------------------------------------------------

class TestRegressions:
    """Regression tests for specific bugs caught in production."""

    def test_list_default_accepted_osac_2816(self):
        """OSAC-2816: list defaults were silently dropped."""
        defn = TemplateParameterDefinition(
            name="tags", title="Tags", description="Tags",
            type="list", required=False, default=["a", "b"],
        )
        param = TemplateParameter.from_definition(defn)
        assert param.default is not None
        assert param.default.value == ["a", "b"]

    def test_dict_default_accepted_osac_2816(self):
        """OSAC-2816: dict defaults were silently dropped."""
        defn = TemplateParameterDefinition(
            name="config", title="Config", description="Config",
            type="dict", required=False, default={"key": "val"},
        )
        param = TemplateParameter.from_definition(defn)
        assert param.default is not None
        assert param.default.value == {"key": "val"}
