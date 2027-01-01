# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""Connection options shared by every aviz.ones module."""


class ModuleDocFragment:
    DOCUMENTATION = r"""
options:
  url:
    description: ONES gateway root URL, for example C(https://ones.example.com:8089).
    type: str
    required: true
  username:
    description: ONES user name.
    type: str
    required: true
  password:
    description: ONES password.
    type: str
    required: true
  fabric:
    description: ONES fabric name that holds the tenants.
    type: str
    required: true
  fm_direct_url:
    description:
      - Base URL of the Fabric Manager for routes the gateway does not proxy
        (ip-address, vf-interfaces, shared-services).
      - Defaults to the gateway host on port 8443.
    type: str
    default: ""
  validate_certs:
    description: Verify the TLS certificate of ONES.
    type: bool
    default: true
  ca_path:
    description: CA bundle used to verify ONES when I(validate_certs) is true.
    type: str
    default: ""
  request_timeout:
    description: Seconds to wait for one HTTP response.
    type: int
    default: 60
  wait_timeout:
    description: Seconds to wait for an async operation or a tenant configuration to finish.
    type: int
    default: 1200
  poll_interval:
    description: Seconds between two polls.
    type: int
    default: 5
"""
