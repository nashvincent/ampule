variable "name" {
  description = "Short deployment name used in AWS resource names and tags."
  type        = string
  default     = "ampule"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}[a-z0-9]$", var.name))
    error_message = "name must be 3-32 lowercase alphanumeric or hyphen characters and start with a letter."
  }
}

variable "tags" {
  description = "Additional tags applied to every taggable resource."
  type        = map(string)
  default     = {}
}

variable "pool_name" {
  description = "ExecutionPool name. This is also the server-owned ASG ownership-tag value."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.pool_name))
    error_message = "pool_name must be a valid Kubernetes name with at most 63 characters."
  }
}

variable "aws_region" {
  description = "AWS region for the execution fleet."
  type        = string

  validation {
    condition     = can(regex("^[a-z]{2}-[a-z]+-[0-9]+$", var.aws_region))
    error_message = "aws_region must be a commercial AWS region such as us-east-1."
  }
}

variable "vpc_id" {
  description = "VPC shared with, or privately connected to, Ampule's EKS control plane."
  type        = string

  validation {
    condition     = can(regex("^vpc-[0-9a-f]{8,17}$", var.vpc_id))
    error_message = "vpc_id must be an AWS VPC ID."
  }
}

variable "private_subnet_ids" {
  description = "Private subnets used by the zero-based execution-host ASG."
  type        = list(string)

  validation {
    condition = (
      length(var.private_subnet_ids) >= 2 &&
      length(distinct(var.private_subnet_ids)) == length(var.private_subnet_ids) &&
      alltrue([for id in var.private_subnet_ids : can(regex("^subnet-[0-9a-f]{8,17}$", id))])
    )
    error_message = "private_subnet_ids must contain at least two distinct AWS subnet IDs."
  }
}

variable "additional_security_group_ids" {
  description = "Optional existing security groups added to execution hosts."
  type        = set(string)
  default     = []

  validation {
    condition     = alltrue([for id in var.additional_security_group_ids : can(regex("^sg-[0-9a-f]{8,17}$", id))])
    error_message = "additional_security_group_ids must contain only AWS security-group IDs."
  }
}

variable "https_egress_cidrs" {
  description = "Explicit IPv4 CIDRs reachable on TCP/443, normally the VPC range containing private endpoints and organization gateways."
  type        = set(string)
  default     = []

  validation {
    condition = alltrue([
      for cidr in var.https_egress_cidrs :
      can(cidrhost(cidr, 0)) && can(regex("^[0-9.]+/[0-9]{1,2}$", cidr))
    ])
    error_message = "https_egress_cidrs must contain valid IPv4 CIDR blocks."
  }
}

variable "https_egress_prefix_list_ids" {
  description = "Explicit AWS-managed prefix lists reachable on TCP/443, such as the regional S3 prefix list."
  type        = set(string)
  default     = []

  validation {
    condition = alltrue([
      for id in var.https_egress_prefix_list_ids : can(regex("^pl-[0-9a-f]{8,17}$", id))
    ])
    error_message = "https_egress_prefix_list_ids must contain AWS prefix-list IDs."
  }
}

variable "ami_id" {
  description = "Pinned Ampule execution-host AMI ID. No mutable name lookup is performed."
  type        = string

  validation {
    condition     = can(regex("^ami-[0-9a-f]{8,17}$", var.ami_id))
    error_message = "ami_id must be an immutable AWS AMI ID."
  }
}

variable "instance_type" {
  description = "Nested-virtualization-capable x86_64 C8i instance type."
  type        = string
  default     = "c8i.large"

  validation {
    condition     = can(regex("^c8i\\.[a-z0-9-]+$", var.instance_type)) && !strcontains(var.instance_type, "metal")
    error_message = "instance_type must be a non-metal C8i instance type."
  }
}

variable "max_nodes" {
  description = "Hard ASG and ExecutionPool node ceiling. min and initial desired remain zero."
  type        = number
  default     = 10

  validation {
    condition     = var.max_nodes >= 1 && var.max_nodes <= 500 && floor(var.max_nodes) == var.max_nodes
    error_message = "max_nodes must be an integer from 1 through 500."
  }
}

variable "execution_profile_revision" {
  description = "Immutable guest/kernel/supervisor profile revision accepted by this pool."
  type        = string

  validation {
    condition     = can(regex("^sha256:[0-9a-f]{64}$", var.execution_profile_revision))
    error_message = "execution_profile_revision must be a lowercase sha256 digest."
  }
}

variable "user_data" {
  description = "Secretless cloud-init or shell configuration for the pinned execution-host AMI."
  type        = string
  sensitive   = true

  validation {
    condition     = length(trimspace(var.user_data)) > 0 && length(var.user_data) <= 16384 && !strcontains(var.user_data, "BEGIN PRIVATE KEY")
    error_message = "user_data must be non-empty, at most 16 KiB, and must not contain a private-key block."
  }
}

variable "checkpoint_bucket_arn" {
  description = "ARN of the aws-foundation checkpoint bucket."
  type        = string

  validation {
    condition     = can(regex("^arn:aws:s3:::[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$", var.checkpoint_bucket_arn))
    error_message = "checkpoint_bucket_arn must be a commercial-partition S3 bucket ARN."
  }
}

variable "checkpoint_kms_key_arn" {
  description = "KMS key ARN used by the checkpoint bucket."
  type        = string

  validation {
    condition     = can(regex("^arn:aws:kms:[a-z]{2}-[a-z]+-[0-9]+:[0-9]{12}:key/[0-9a-f-]{36}$", var.checkpoint_kms_key_arn))
    error_message = "checkpoint_kms_key_arn must be a commercial-partition KMS key ARN."
  }
}

variable "credential_secret_arns" {
  description = "Exact Secrets Manager secret ARNs the AMI credential materializer may read."
  type        = set(string)
  default     = []

  validation {
    condition = alltrue([
      for arn in var.credential_secret_arns :
      can(regex("^arn:aws:secretsmanager:[a-z]{2}-[a-z]+-[0-9]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+$", arn))
    ])
    error_message = "credential_secret_arns must contain exact commercial-partition Secrets Manager ARNs."
  }
}

variable "credential_kms_key_arns" {
  description = "Exact customer-managed KMS key ARNs used by credential secrets, if any."
  type        = set(string)
  default     = []

  validation {
    condition = alltrue([
      for arn in var.credential_kms_key_arns :
      can(regex("^arn:aws:kms:[a-z]{2}-[a-z]+-[0-9]+:[0-9]{12}:key/[0-9a-f-]{36}$", arn))
    ])
    error_message = "credential_kms_key_arns must contain exact commercial-partition KMS key ARNs."
  }
}

variable "operator_role_name" {
  description = "EKS Pod Identity role from aws-foundation; this module adds exact mutation rights for its ASG."
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9+=,.@_-]{1,64}$", var.operator_role_name))
    error_message = "operator_role_name must be an IAM role name."
  }
}

variable "root_volume_size_gib" {
  description = "Encrypted gp3 root volume size. Workspace durability belongs in S3 checkpoints."
  type        = number
  default     = 40

  validation {
    condition     = var.root_volume_size_gib >= 20 && var.root_volume_size_gib <= 1024
    error_message = "root_volume_size_gib must be between 20 and 1024."
  }
}

variable "scale_down_delay_seconds" {
  description = "Idle hold before operator-selected scale-in."
  type        = number
  default     = 300

  validation {
    condition     = var.scale_down_delay_seconds >= 30 && var.scale_down_delay_seconds <= 86400
    error_message = "scale_down_delay_seconds must be from 30 through 86400."
  }
}

variable "registration_grace_seconds" {
  description = "Maximum time for a new InService host to register."
  type        = number
  default     = 600

  validation {
    condition     = var.registration_grace_seconds >= 60 && var.registration_grace_seconds <= 3600
    error_message = "registration_grace_seconds must be from 60 through 3600."
  }
}

variable "drain_deadline_seconds" {
  description = "Operator-selected graceful drain deadline."
  type        = number
  default     = 300

  validation {
    condition     = var.drain_deadline_seconds >= 60 && var.drain_deadline_seconds <= 3600
    error_message = "drain_deadline_seconds must be from 60 through 3600."
  }
}
