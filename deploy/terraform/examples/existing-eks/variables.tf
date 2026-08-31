variable "aws_region" {
  description = "AWS region of the existing EKS cluster and Ampule deployment."
  type        = string

  validation {
    condition     = can(regex("^[a-z]{2}-[a-z]+-[0-9]+$", var.aws_region))
    error_message = "aws_region must be a commercial AWS region such as us-east-1."
  }
}

variable "eks_cluster_name" {
  description = "Existing EKS cluster name."
  type        = string
}

variable "private_subnet_ids" {
  description = "Private subnet IDs shared by RDS and the execution fleet."
  type        = list(string)
}

variable "checkpoint_bucket_name" {
  description = "Globally unique checkpoint bucket name."
  type        = string
}

variable "execution_host_ami_id" {
  description = "Pinned AMI ID produced by Ampule's execution-host image pipeline."
  type        = string
}

variable "execution_profile_revision" {
  description = "Pinned sha256 execution profile emitted with the AMI."
  type        = string
}

variable "control_plane_url" {
  description = "Private TLS base URL exposed by Ampule's production node API."
  type        = string

  validation {
    condition     = can(regex("^https://[A-Za-z0-9][A-Za-z0-9.-]*(?::443)?/?$", var.control_plane_url)) && !strcontains(var.control_plane_url, "@")
    error_message = "control_plane_url must be a credential-free HTTPS origin."
  }
}

variable "node_api_ca_pem_path" {
  description = "Absolute path, or path relative to this example, to the private node API CA certificate."
  type        = string
}

variable "model_routes_json_path" {
  description = "Absolute path, or path relative to this example, to the secretless model-route catalog."
  type        = string
  default     = "../../../aws/runtime/model-routes.example.json"
}

variable "pi_models_json_path" {
  description = "Absolute path, or path relative to this example, to Pi's secretless model catalog."
  type        = string
  default     = "../../../aws/runtime/pi-models.example.json"
}

variable "model_credential_secret_arns_json_path" {
  description = "Reserved empty JSON object for the future isolated credential broker. AWS v1 rejects non-empty maps."
  type        = string
}

variable "credential_kms_key_arns" {
  description = "Reserved for the future isolated credential broker. AWS v1 requires an empty set."
  type        = set(string)
  default     = []
}

variable "additional_https_egress_cidrs" {
  description = "Additional approved TCP/443 destinations beyond the VPC CIDR. Prefer an organization egress proxy over 0.0.0.0/0."
  type        = set(string)
  default     = []
}

variable "additional_https_egress_prefix_list_ids" {
  description = "Additional approved AWS prefix lists reachable by execution hosts over TCP/443."
  type        = set(string)
  default     = []
}

variable "name" {
  description = "Short deployment name."
  type        = string
  default     = "ampule"
}

variable "namespace" {
  description = "Kubernetes namespace for the Ampule Helm release."
  type        = string
  default     = "ampule"
}

variable "session_api_service_account" {
  description = "Kubernetes service-account name used by session-api and EKS Pod Identity."
  type        = string
  default     = "session-api"

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.session_api_service_account))
    error_message = "session_api_service_account must be a valid Kubernetes name."
  }
}

variable "operator_service_account" {
  description = "Kubernetes service-account name used by the execution-pool operator and EKS Pod Identity."
  type        = string
  default     = "execution-pool-operator"

  validation {
    condition     = can(regex("^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$", var.operator_service_account))
    error_message = "operator_service_account must be a valid Kubernetes name."
  }
}

variable "pool_name" {
  description = "ExecutionPool and fleet ownership identity."
  type        = string
  default     = "default"
}

variable "max_nodes" {
  description = "Maximum execution-host count. Initial and minimum capacity are zero."
  type        = number
  default     = 10

  validation {
    condition     = var.max_nodes >= 1 && var.max_nodes <= 32 && floor(var.max_nodes) == var.max_nodes
    error_message = "max_nodes must be an integer from 1 through 32 for the bounded AWS v1 lifecycle envelope."
  }
}

variable "instance_type" {
  description = "Nested-virtualization-capable C8i instance type."
  type        = string
  default     = "c8i.large"
}

variable "database_instance_class" {
  description = "Private Multi-AZ RDS instance class."
  type        = string
  default     = "db.t4g.small"
}

variable "tags" {
  description = "Organization tags applied to Ampule resources."
  type        = map(string)
  default     = {}
}
