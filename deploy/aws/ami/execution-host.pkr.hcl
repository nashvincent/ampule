packer {
  required_version = ">= 1.10.0, < 2.0.0"
  required_plugins {
    amazon = {
      source  = "github.com/hashicorp/amazon"
      version = "= 1.8.2"
    }
  }
}

variable "region" {
  type = string
  validation {
    condition     = can(regex("^[a-z]{2}(-gov)?-[a-z]+-[0-9]+$", var.region))
    error_message = "Region must be a canonical AWS region."
  }
}

variable "source_ami" {
  type = string
  validation {
    condition     = can(regex("^ami-[a-f0-9]+$", var.source_ami))
    error_message = "Source_ami must be an exact AMI ID."
  }
}

variable "source_ami_owner" {
  type        = string
  default     = "099720109477"
  description = "Expected owner of the exact source AMI (Canonical by default)."
}

variable "subnet_id" {
  type = string
}

variable "security_group_id" {
  type = string
}

variable "builder_iam_instance_profile" {
  type        = string
  description = "Existing least-privilege instance profile that lets the private builder register with AWS Systems Manager."
  validation {
    condition     = can(regex("^[A-Za-z0-9+=,.@_-]{1,128}$", var.builder_iam_instance_profile))
    error_message = "Builder_iam_instance_profile must be an exact IAM instance-profile name."
  }
}

variable "ssh_username" {
  type    = string
  default = "ubuntu"
}

variable "artifact_dir" {
  type        = string
  description = "Directory containing the four release inputs named in install-execution-host.sh."
}

variable "node_agent_sha256" {
  type = string
}

variable "model_relay_sha256" {
  type = string
}

variable "jailer_helper_sha256" {
  type = string
}

variable "guest_image_sha256" {
  type = string
}

variable "ami_name_prefix" {
  type    = string
  default = "ampule-execution-host"
}

source "amazon-ebs" "execution_host" {
  ami_name             = "${var.ami_name_prefix}-{{timestamp}}"
  ami_description      = "Ampule Firecracker execution host v0.7.3"
  region               = var.region
  instance_type        = "c8i.large"
  ssh_username         = var.ssh_username
  communicator         = "ssh"
  ssh_interface        = "session_manager"
  ssh_timeout          = "10m"
  pause_before_ssm     = "20s"
  iam_instance_profile = var.builder_iam_instance_profile

  source_ami_filter {
    filters = {
      image-id = var.source_ami
    }
    owners      = [var.source_ami_owner]
    most_recent = false
  }

  subnet_id                   = var.subnet_id
  security_group_id           = var.security_group_id
  associate_public_ip_address = false
  ssh_clear_authorized_keys   = true
  ena_support                 = true
  ami_virtualization_type     = "hvm"
  imds_support                = "v2.0"

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  launch_block_device_mappings {
    device_name           = "/dev/sda1"
    volume_type           = "gp3"
    volume_size           = 40
    delete_on_termination = true
    encrypted             = true
  }

  tags = {
    Name                      = "Ampule execution host"
    "ampule.io/image-version" = "0.7.3"
    "ampule.io/firecracker"   = "1.16.1"
    "ampule.io/guest-arch"    = "amd64"
    "ampule.io/guest-sha256"  = var.guest_image_sha256
    "ampule.io/kernel-sha256" = "18beee8e4b355140e637f5d2360cdf23b11a8979edbefacb3941b1ad28158f34"
    "ampule.io/source-ami"    = var.source_ami
  }
}

build {
  sources = ["source.amazon-ebs.execution_host"]

  provisioner "file" {
    source      = "${var.artifact_dir}/"
    destination = "/tmp/ampule-release"
  }

  provisioner "file" {
    source      = "${path.root}/../runtime/"
    destination = "/tmp/ampule-runtime"
  }

  provisioner "file" {
    source      = "${path.root}/artifacts.lock.json"
    destination = "/tmp/ampule-artifacts.lock.json"
  }

  provisioner "file" {
    source      = "${path.root}/../../../guest/v0.7.3/image-manifest-amd64.json"
    destination = "/tmp/ampule-guest-image-manifest.json"
  }

  provisioner "shell" {
    script = "${path.root}/install-execution-host.sh"
    environment_vars = [
      "AMPULE_NODE_AGENT_SHA256=${var.node_agent_sha256}",
      "AMPULE_MODEL_RELAY_SHA256=${var.model_relay_sha256}",
      "AMPULE_JAILER_HELPER_SHA256=${var.jailer_helper_sha256}",
      "AMPULE_GUEST_IMAGE_SHA256=${var.guest_image_sha256}"
    ]
    execute_command = "chmod +x {{ .Path }}; sudo -E {{ .Path }}"
  }

  post-processor "manifest" {
    output     = "${path.root}/manifest.json"
    strip_path = true
    custom_data = {
      firecracker_version = "1.16.1"
      guest_image_version = "0.7.3"
      guest_image_sha256  = var.guest_image_sha256
      kernel_sha256       = "18beee8e4b355140e637f5d2360cdf23b11a8979edbefacb3941b1ad28158f34"
      source_ami          = var.source_ami
    }
  }
}
