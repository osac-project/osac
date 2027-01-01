# Slurm cluster on OSAC bare metal instances: one head node and N workers,
# configured from the OSAC API.
#
# All inputs are names, not identifiers. The template creates:
#   - a security group with the Slurm ports (6817-6819) and SSH open
#   - one head bare metal instance and N workers, labelled
#     cluster=<cluster_name> role=head|worker
#
# Every node's cloud-init — the service account credentials and the munge
# key included — is stored in an OSAC secret of type USER_DATA and referenced
# from the instance, so it never appears in the instance spec. The secrets are
# still recorded in the OpenTofu state like any other attribute, and changing
# the user data replaces the secret: re-provision the instances to apply it.
#
# Each node downloads the pinned osac CLI from quay.io, logs in against the
# OSAC API with the service account credentials, and runs a systemd timer that
# renders /etc/slurm/slurm.conf from the OSAC API: the instances of the
# cluster are selected by their labels, so nodes joining or leaving are picked
# up without re-applying.
#
# The number of workers is asked for at apply time, or set it with
#   tofu apply -var workers_count=3

terraform {
  required_version = ">= 1.6"
  required_providers {
    osac = {
      source = "registry.opentofu.org/osac-project/osac"
    }
    random = {
      source = "registry.opentofu.org/hashicorp/random"
    }
  }
}

variable "workers_count" {
  description = "Number of Slurm worker nodes."
  type        = number
}

variable "tenant" {
  description = "Tenant where the cluster is created."
  type        = string
  default     = "tenant1"
}

variable "cluster_name" {
  description = "Name of the cluster, used as the label selecting its nodes."
  type        = string
  default     = "slurm"
}

variable "subnet_name" {
  description = "Subnet the nodes are attached to, by name."
  type        = string
}

variable "virtual_network_name" {
  description = "Virtual network owning the subnet and the security group, by name."
  type        = string
  default     = "default"
}

variable "head_catalog_item" {
  description = "Catalog item of the head node, by name."
  type        = string
}

variable "worker_catalog_item" {
  description = "Catalog item of the worker nodes, by name."
  type        = string
}

variable "head_instance_type" {
  description = "Bare metal instance type of the head node, by name. Empty uses the catalog item default."
  type        = string
  default     = ""
}

variable "worker_instance_type" {
  description = "Bare metal instance type of the worker nodes, by name. Empty uses the catalog item default."
  type        = string
  default     = ""
}

variable "disk_image" {
  description = "Disk image of the nodes, by name. Empty uses the catalog item default; some catalog items have none."
  type        = string
  default     = ""
}

variable "service_account_secret" {
  description = "OSAC secret holding the service account credentials, by name. Its data must have client_id and client_secret entries."
  type        = string
}

variable "ssh_public_key_secret" {
  description = "OSAC secret holding the SSH public key injected into the nodes, by name."
  type        = string
}

variable "api_url" {
  description = "URL of the OSAC API the nodes log in against."
  type        = string
}

variable "api_ca_pem_file" {
  description = "PEM file with the certificate authority of the OSAC API, copied to the nodes. Empty for a publicly signed API."
  type        = string
  default     = "~/.config/osac/bundle.pem"
}

locals {
  service_account = data.osac_secret.service_account.data

  node = {
    tenant        = var.tenant
    cluster_name  = var.cluster_name
    api_url       = var.api_url
    client_id     = base64decode(local.service_account["client_id"])
    client_secret = base64decode(local.service_account["client_secret"])
    munge_key_b64 = random_bytes.munge_key.base64
    ca_pem        = var.api_ca_pem_file == "" ? "" : trimspace(file(var.api_ca_pem_file))
    # The CLI is pinned by digest: the blob is the single layer of the artifact
    # quay.io/agentil/osac-cli@sha256:daa9a574..., pushed with oras.
    cli_blob_url = "https://quay.io/v2/agentil/osac-cli/blobs/sha256:55c9592604becfdbab3a0ac9cd3c13a28981ed2d7412f982d811f85b56731377"
  }
}

# The service account the nodes use to query the API:
data "osac_secret" "service_account" {
  name = var.service_account_secret
}

# The munge key, shared by all the nodes of the cluster:
resource "random_bytes" "munge_key" {
  length = 64
}

# The cloud-init of the nodes, rendered per role and stored as secrets:
resource "osac_secret" "head_userdata" {
  metadata = {
    name   = "${var.cluster_name}-head-userdata"
    tenant = var.tenant
  }
  type = "SECRET_TYPE_USER_DATA"
  data = {
    userdata = base64encode(templatefile("${path.module}/slurm-node.yaml.tftpl", merge(local.node, {
      node_role = "head"
    })))
  }
}

resource "osac_secret" "worker_userdata" {
  metadata = {
    name   = "${var.cluster_name}-worker-userdata"
    tenant = var.tenant
  }
  type = "SECRET_TYPE_USER_DATA"
  data = {
    userdata = base64encode(templatefile("${path.module}/slurm-node.yaml.tftpl", merge(local.node, {
      node_role = "worker"
    })))
  }
}

resource "osac_security_group" "slurm" {
  metadata = {
    name   = "${var.cluster_name}-sg"
    tenant = var.tenant
  }
  spec = {
    virtual_network = { name = var.virtual_network_name }
    ingress = [
      {
        protocol  = "PROTOCOL_TCP"
        port_from = 22
        port_to   = 22
        ipv4_cidr = "0.0.0.0/0"
      },
      {
        protocol  = "PROTOCOL_TCP"
        port_from = 6817
        port_to   = 6819
        ipv4_cidr = "0.0.0.0/0"
      },
    ]
    egress = [
      {
        protocol  = "PROTOCOL_ALL"
        ipv4_cidr = "0.0.0.0/0"
      },
    ]
  }
}

resource "osac_bare_metal_instance" "head" {
  metadata = {
    name   = "${var.cluster_name}-head-1"
    tenant = var.tenant
    labels = {
      cluster = var.cluster_name
      role    = "head"
    }
  }
  spec = {
    catalog_item  = { name = var.head_catalog_item }
    instance_type = var.head_instance_type == "" ? null : { name = var.head_instance_type }
    disk_image    = var.disk_image == "" ? null : { name = var.disk_image }
    ssh_key       = { name = var.ssh_public_key_secret }

    user_data_source = {
      secret = { name = osac_secret.head_userdata.metadata.name }
    }

    network_attachments = [
      {
        subnet          = { name = var.subnet_name }
        security_groups = [{ name = osac_security_group.slurm.metadata.name }]
      },
    ]

    # The tenant network is isolated by design; the external IP gives the node
    # the connectivity its setup and render units need:
    auto_external_ip_attachment = true

    run_strategy = "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS"
  }
}

resource "osac_bare_metal_instance" "worker" {
  count = var.workers_count

  metadata = {
    name   = "${var.cluster_name}-worker-${count.index + 1}"
    tenant = var.tenant
    labels = {
      cluster = var.cluster_name
      role    = "worker"
    }
  }
  spec = {
    catalog_item  = { name = var.worker_catalog_item }
    instance_type = var.worker_instance_type == "" ? null : { name = var.worker_instance_type }
    disk_image    = var.disk_image == "" ? null : { name = var.disk_image }
    ssh_key       = { name = var.ssh_public_key_secret }

    user_data_source = {
      secret = { name = osac_secret.worker_userdata.metadata.name }
    }

    network_attachments = [
      {
        subnet          = { name = var.subnet_name }
        security_groups = [{ name = osac_security_group.slurm.metadata.name }]
      },
    ]

    # The tenant network is isolated by design; the external IP gives the node
    # the connectivity its setup and render units need:
    auto_external_ip_attachment = true

    run_strategy = "BARE_METAL_INSTANCE_RUN_STRATEGY_ALWAYS"
  }
}

output "head_ip" {
  description = "IP address of the head node, from its DHCP lease."
  value = one(compact([
    for status in try(osac_bare_metal_instance.head.status.network_attachment_statuses, []) :
    status.ip_address
  ]))
}

output "worker_ips" {
  description = "IP addresses of the worker nodes, from their DHCP leases."
  value = flatten([
    for instance in osac_bare_metal_instance.worker : [
      for status in try(instance.status.network_attachment_statuses, []) :
      status.ip_address
    ]
  ])
}
