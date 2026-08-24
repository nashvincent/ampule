mock_provider "aws" {
  mock_data "aws_region" {
    defaults = {
      region = "us-east-1"
    }
  }
}

run "production_guards" {
  command = plan

  variables {
    name                               = "ampule-test"
    aws_region                         = "us-east-1"
    vpc_id                             = "vpc-0123456789abcdef0"
    private_subnet_ids                 = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    database_client_security_group_ids = ["sg-0123456789abcdef0"]
    checkpoint_bucket_name             = "ampule-test-checkpoints-123456789012"
    eks_cluster_name                   = "platform-test"
  }

  assert {
    condition = (
      aws_s3_bucket_public_access_block.checkpoints.block_public_acls &&
      aws_s3_bucket_public_access_block.checkpoints.block_public_policy &&
      aws_s3_bucket_public_access_block.checkpoints.ignore_public_acls &&
      aws_s3_bucket_public_access_block.checkpoints.restrict_public_buckets
    )
    error_message = "checkpoint storage must remain completely private"
  }

  assert {
    condition     = aws_s3_bucket_versioning.checkpoints.versioning_configuration[0].status == "Enabled"
    error_message = "checkpoint object versioning must remain enabled"
  }

  assert {
    condition = (
      one(aws_s3_bucket_server_side_encryption_configuration.checkpoints.rule).apply_server_side_encryption_by_default[0].sse_algorithm == "aws:kms" &&
      one(aws_s3_bucket_server_side_encryption_configuration.checkpoints.rule).bucket_key_enabled
    )
    error_message = "checkpoint storage must use SSE-KMS and bucket keys"
  }

  assert {
    condition = (
      aws_db_instance.this.storage_encrypted &&
      aws_db_instance.this.multi_az &&
      !aws_db_instance.this.publicly_accessible &&
      aws_db_instance.this.deletion_protection &&
      !aws_db_instance.this.skip_final_snapshot &&
      aws_db_instance.this.backup_retention_period >= 7 &&
      aws_db_instance.this.iam_database_authentication_enabled &&
      one(aws_db_parameter_group.this.parameter).name == "rds.force_ssl" &&
      one(aws_db_parameter_group.this.parameter).value == "1"
    )
    error_message = "RDS must stay private, encrypted, Multi-AZ, backed up, and deletion protected"
  }

  assert {
    condition = (
      aws_eks_pod_identity_association.session_api.service_account == "session-api" &&
      aws_eks_pod_identity_association.operator.service_account == "execution-pool-operator"
    )
    error_message = "Pod Identity associations must match the Helm service-account contract"
  }

  assert {
    condition = (
      strcontains(aws_iam_role_policy.session_api.policy, "autoscaling:DescribeAutoScalingInstances") &&
      strcontains(aws_iam_role_policy.operator_observe.policy, "autoscaling:DescribeLifecycleHooks")
    )
    error_message = "control-plane Pod Identity roles must retain their distinct enrollment and lifecycle observation permissions"
  }
}

run "reject_weak_backup_retention" {
  command = plan

  variables {
    name                               = "ampule-test"
    aws_region                         = "us-east-1"
    vpc_id                             = "vpc-0123456789abcdef0"
    private_subnet_ids                 = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    database_client_security_group_ids = ["sg-0123456789abcdef0"]
    checkpoint_bucket_name             = "ampule-test-checkpoints-123456789012"
    eks_cluster_name                   = "platform-test"
    database_backup_retention_days     = 1
  }

  expect_failures = [var.database_backup_retention_days]
}

run "reject_single_az_database_shape" {
  command = plan

  variables {
    name                               = "ampule-test"
    aws_region                         = "us-east-1"
    vpc_id                             = "vpc-0123456789abcdef0"
    private_subnet_ids                 = ["subnet-0123456789abcdef0"]
    database_client_security_group_ids = ["sg-0123456789abcdef0"]
    checkpoint_bucket_name             = "ampule-test-checkpoints-123456789012"
    eks_cluster_name                   = "platform-test"
  }

  expect_failures = [var.private_subnet_ids]
}
