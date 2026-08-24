output "checkpoint_bucket" {
  description = "Portable checkpoint S3 bucket consumed by execution nodes."
  value = {
    name        = aws_s3_bucket.checkpoints.id
    arn         = aws_s3_bucket.checkpoints.arn
    kms_key_arn = aws_kms_key.checkpoints.arn
  }
}

output "database" {
  description = "Private RDS connection metadata. The managed secret is not read into Terraform state."
  value = {
    address                   = aws_db_instance.this.address
    port                      = aws_db_instance.this.port
    name                      = var.database_name
    username                  = var.database_username
    managed_master_secret_arn = one(aws_db_instance.this.master_user_secret).secret_arn
    security_group_id         = aws_security_group.database.id
    kms_key_arn               = aws_kms_key.database.arn
  }
}

output "pod_identity" {
  description = "EKS Pod Identity association metadata for Helm service-account names."
  value = {
    cluster_name = var.eks_cluster_name
    namespace    = var.kubernetes_namespace
    session_api = {
      service_account = var.session_api_service_account
      role_arn        = aws_iam_role.session_api.arn
      association_id  = aws_eks_pod_identity_association.session_api.association_id
    }
    execution_pool_operator = {
      service_account = var.operator_service_account
      role_arn        = aws_iam_role.operator.arn
      association_id  = aws_eks_pod_identity_association.operator.association_id
    }
  }
}

output "operator_role_name" {
  description = "Role name to which each execution-pool module attaches exact ASG mutation permissions."
  value       = aws_iam_role.operator.name
}

output "helm_values" {
  description = "Non-secret values consumed by Ampule's AWS Helm profile."
  value = {
    aws = {
      region = var.aws_region
      podIdentity = {
        sessionApiServiceAccount = var.session_api_service_account
        operatorServiceAccount   = var.operator_service_account
      }
      checkpoint = {
        bucket    = aws_s3_bucket.checkpoints.id
        kmsKeyArn = aws_kms_key.checkpoints.arn
      }
      database = {
        host                   = aws_db_instance.this.address
        port                   = aws_db_instance.this.port
        name                   = var.database_name
        username               = var.database_username
        managedMasterSecretArn = one(aws_db_instance.this.master_user_secret).secret_arn
      }
    }
  }
}
