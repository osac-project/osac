"""Merge a guest SSH key into a declared first-boot document."""

import json

import yaml


def _require(condition):
    if not condition:
        raise ValueError("Incompatible first-boot data")


def _unique_mapping(pairs):
    result = {}
    for name, value in pairs:
        _require(isinstance(name, str) and name not in result)
        result[name] = value
    return result


class _CloudConfigLoader(yaml.SafeLoader):
    def compose_node(self, parent, index):
        _require(not self.check_event(yaml.AliasEvent))
        return super().compose_node(parent, index)

    def construct_mapping(self, node, deep=False):
        return _unique_mapping(self.construct_pairs(node, deep=deep))


def _add_key(keys, key):
    _require(isinstance(keys, list) and all(isinstance(item, str) for item in keys))
    if key not in keys:
        keys.append(key)


def _cloud_config(data, key):
    config = {}
    if data:
        _require(data.splitlines()[0].strip() == "#cloud-config")
        config = yaml.load(data, Loader=_CloudConfigLoader)
        _require(isinstance(config, dict))
    users = config.get("users", ["default"])
    _require(isinstance(users, list) and "default" in users)
    _add_key(config.setdefault("ssh_authorized_keys", []), key)
    return "#cloud-config\n" + yaml.safe_dump(config, sort_keys=False, allow_unicode=True)


def _core_user(users):
    _require(isinstance(users, list) and all(isinstance(user, dict) for user in users))
    matches = [user for user in users if user.get("name") == "core"]
    if not matches:
        users.append({"name": "core"})
        return users[-1]
    _require(len(matches) == 1 and matches[0].get("shouldExist", True) is True)
    return matches[0]


def _ignition(data, key, version):
    config = json.loads(data, object_pairs_hook=_unique_mapping) if data else {"ignition": {"version": version}}
    _require(isinstance(config, dict))
    ignition = config.get("ignition")
    _require(isinstance(ignition, dict) and ignition.get("version") == version)
    sources = ignition.get("config", {})
    _require(isinstance(sources, dict) and "replace" not in sources)
    passwd = config.setdefault("passwd", {})
    _require(isinstance(passwd, dict))
    user = _core_user(passwd.setdefault("users", []))
    _add_key(user.setdefault("sshAuthorizedKeys", []), key)
    return json.dumps(config, separators=(",", ":"), allow_nan=False)


def supported_first_boot(declaration):
    return declaration in (
        {"format": "cloud-config"},
        {"format": "ignition", "version": "3.4.0"},
        {"format": "ignition", "version": "3.5.0"},
    )


def first_boot_with_ssh_key(data, declaration, key):
    _require(supported_first_boot(declaration))
    _require(isinstance(key, str) and key.strip() and len(key.strip().splitlines()) == 1)
    try:
        if declaration["format"] == "cloud-config":
            return _cloud_config(data, str(key.strip()))
        return _ignition(data, str(key.strip()), declaration["version"])
    except (ValueError, yaml.YAMLError, RecursionError):
        raise ValueError("Invalid first-boot data for the declared format") from None


class FilterModule:
    def filters(self):
        return {
            "first_boot_with_ssh_key": first_boot_with_ssh_key,
            "supported_first_boot": supported_first_boot,
        }
