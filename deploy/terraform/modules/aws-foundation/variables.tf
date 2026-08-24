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

variable "aws_region" {
  description = "AWS region containing the existing EKS cluster and foundation resources."
  type        = string

  validation {
    condition     = can(regex("^[a-z]{2}-[a-z]+-[0-9]+$", var.aws_region))
    error_message = "aws_region must be a commercial AWS region such as us-east-1."
  }
}

variable "vpc_id" {
  description = "VPC containing the existing EKS cluster and private database subnets."
  type        = string

  validation {
    condition     = can(regex("^vpc-[0-9a-f]{8,17}$", var.vpc_id))
    error_message = "vpc_id must be an AWS VPC ID."
  }
}

variable "private_subnet_ids" {
  description = "At least two private subnets in distinct Availability Zones for RDS."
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

variable "database_client_security_group_ids" {
  description = "Security groups attached to EKS workloads or nodes that may connect to PostgreSQL."
  type        = set(string)

  validation {
    condition = (
      length(var.database_client_security_group_ids) > 0 &&
      alltrue([for id in var.database_client_security_group_ids : can(regex("^sg-[0-9a-f]{8,17}$", id))])
    )
    error_message = "database_client_security_group_ids must contain at least one AWS security-group ID."
  }
}

variable "checkpoint_bucket_name" {
  description = "Globally unique S3 bucket name for portable checkpoint objects."
  type        = string

  validation {
    condition = (
      length(var.checkpoint_bucket_name) >= 3 &&
      length(var.checkpoint_bucket_name) <= 63 &&
      can(regex("^[a-z0-9][a-z0-9.-]*[a-z0-9]$", var.checkpoint_bucket_name)) &&
      !can(regex("\\.\\.", var.checkpoint_bucket_name))
    )
    error_message = "checkpoint_bucket_name must be a valid 3-63 character S3 bucket name."
  }
}

variable "eks_cluster_name" {
  description = "Existing EKS cluster that runs Ampule's control plane."
  type        = string

  validation {
    condition     = length(trimspace(var.eks_cluster_name)) > 0 && length(var.eks_cluster_name) <= 100
    error_message = "eks_cluster_name must be 1-100 characters."
  }
}

variable "kubernetes_namespace" {
  description = "Namespace where the Ampule Helm release is installed."
  type        = string
  default     = "ampule"

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.kubernetes_namespace))
    error_message = "kubernetes_namespace must be a valid Kubernetes namespace."
  }
}

variable "session_api_service_account" {
  description = "Kubernetes service-account name used by session-api."
  type        = string
  default     = "session-api"

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.session_api_service_account))
    error_message = "session_api_service_account must be a valid Kubernetes name."
  }
}

variable "operator_service_account" {
  description = "Kubernetes service-account name used by the execution-pool operator."
  type        = string
  default     = "execution-pool-operator"

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.operator_service_account))
    error_message = "operator_service_account must be a valid Kubernetes name."
  }
}

variable "database_name" {
  description = "Initial PostgreSQL database name."
  type        = string
  default     = "ampule"

  validation {
    condition     = can(regex("^[A-Za-z][A-Za-z0-9_]{0,62}$", var.database_name))
    error_message = "database_name must be a valid PostgreSQL identifier with at most 63 characters."
  }
}

variable "database_username" {
  description = "RDS master username. The password is generated and managed by RDS in Secrets Manager."
  type        = string
  default     = "ampule"

  validation {
    condition     = can(regex("^[A-Za-z][A-Za-z0-9_]{0,62}$", var.database_username)) && lower(var.database_username) != "postgres"
    error_message = "database_username must be a valid non-postgres identifier with at most 63 characters."
  }
}

variable "database_instance_class" {
  description = "RDS instance class."
  type        = string
  default     = "db.t4g.small"

  validation {
    condition     = can(regex("^db\\.[a-z0-9]+\\.[a-z0-9]+$", var.database_instance_class))
    error_message = "database_instance_class must be an RDS DB instance class."
  }
}

variable "database_engine_version" {
  description = "PostgreSQL major version. Minor upgrades remain automatic."
  type        = string
  default     = "17"

  validation {
    condition     = can(regex("^17(?:\\.[0-9]+)?$", var.database_engine_version))
    error_message = "database_engine_version must select PostgreSQL 17."
  }
}

variable "database_allocated_storage_gib" {
  description = "Initial gp3 database storage in GiB."
  type        = number
  default     = 20

  validation {
    condition     = var.database_allocated_storage_gib >= 20 && var.database_allocated_storage_gib <= 65536
    error_message = "database_allocated_storage_gib must be between 20 and 65536."
  }
}

variable "database_max_allocated_storage_gib" {
  description = "RDS storage autoscaling ceiling in GiB."
  type        = number
  default     = 100

  validation {
    condition     = var.database_max_allocated_storage_gib >= var.database_allocated_storage_gib
    error_message = "database_max_allocated_storage_gib must be at least database_allocated_storage_gib."
  }
}

variable "database_backup_retention_days" {
  description = "Automated backup retention period."
  type        = number
  default     = 14

  validation {
    condition     = var.database_backup_retention_days >= 7 && var.database_backup_retention_days <= 35
    error_message = "database_backup_retention_days must be between 7 and 35."
  }
}
