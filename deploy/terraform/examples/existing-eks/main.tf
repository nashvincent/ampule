data "aws_eks_cluster" "this" {
  name = var.eks_cluster_name
}

data "aws_vpc" "this" {
  id = data.aws_eks_cluster.this.vpc_config[0].vpc_id
}

data "aws_prefix_list" "s3" {
  name = "com.amazonaws.${var.aws_region}.s3"
}

locals {
  vpc_id = data.aws_eks_cluster.this.vpc_config[0].vpc_id

  node_api_ca_pem_path                   = startswith(var.node_api_ca_pem_path, "/") ? var.node_api_ca_pem_path : "${path.module}/${var.node_api_ca_pem_path}"
  model_routes_json_path                 = startswith(var.model_routes_json_path, "/") ? var.model_routes_json_path : "${path.module}/${var.model_routes_json_path}"
  pi_models_json_path                    = startswith(var.pi_models_json_path, "/") ? var.pi_models_json_path : "${path.module}/${var.pi_models_json_path}"
  model_credential_secret_arns_json_path = startswith(var.model_credential_secret_arns_json_path, "/") ? var.model_credential_secret_arns_json_path : "${path.module}/${var.model_credential_secret_arns_json_path}"

  node_api_ca_pem                   = file(local.node_api_ca_pem_path)
  model_routes_json                 = file(local.model_routes_json_path)
  pi_models_json                    = file(local.pi_models_json_path)
  model_credential_secret_arns_json = file(local.model_credential_secret_arns_json_path)
  model_credential_secret_arns      = jsondecode(local.model_credential_secret_arns_json)

  execution_host_user_data = templatefile("${path.module}/../../../aws/runtime/cloud-init.yaml.tftpl", {
    pool                                     = var.pool_name
    control_plane_url                        = trimsuffix(var.control_plane_url, "/")
    checkpoint_bucket                        = var.checkpoint_bucket_name
    region                                   = var.aws_region
    node_api_ca_pem_base64                   = base64encode(local.node_api_ca_pem)
    model_routes_json_base64                 = base64encode(local.model_routes_json)
    pi_models_json_base64                    = base64encode(local.pi_models_json)
    model_credential_secret_arns_json_base64 = base64encode(local.model_credential_secret_arns_json)
  })
}

module "foundation" {
  source = "../../modules/aws-foundation"

  name                 = var.name
  aws_region           = var.aws_region
  tags                 = var.tags
  eks_cluster_name     = var.eks_cluster_name
  kubernetes_namespace = var.namespace
  vpc_id               = local.vpc_id
  private_subnet_ids   = var.private_subnet_ids
  database_client_security_group_ids = [
    data.aws_eks_cluster.this.vpc_config[0].cluster_security_group_id,
  ]
  checkpoint_bucket_name      = var.checkpoint_bucket_name
  database_instance_class     = var.database_instance_class
  session_api_service_account = var.session_api_service_account
  operator_service_account    = var.operator_service_account
}

module "default_pool" {
  source = "../../modules/execution-pool"

  name               = var.name
  tags               = var.tags
  pool_name          = var.pool_name
  aws_region         = var.aws_region
  vpc_id             = local.vpc_id
  private_subnet_ids = var.private_subnet_ids
  https_egress_cidrs = setunion([data.aws_vpc.this.cidr_block], var.additional_https_egress_cidrs)
  https_egress_prefix_list_ids = setunion(
    [data.aws_prefix_list.s3.id],
    var.additional_https_egress_prefix_list_ids,
  )
  ami_id                     = var.execution_host_ami_id
  instance_type              = var.instance_type
  max_nodes                  = var.max_nodes
  execution_profile_revision = var.execution_profile_revision
  user_data                  = local.execution_host_user_data

  checkpoint_bucket_arn   = module.foundation.checkpoint_bucket.arn
  checkpoint_kms_key_arn  = module.foundation.checkpoint_bucket.kms_key_arn
  credential_secret_arns  = toset(values(local.model_credential_secret_arns))
  credential_kms_key_arns = var.credential_kms_key_arns
  operator_role_name      = module.foundation.operator_role_name
}
