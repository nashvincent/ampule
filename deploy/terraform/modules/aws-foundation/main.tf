data "aws_region" "current" {}

locals {
  tags = merge(var.tags, {
    "ampule.io/deployment" = var.name
    "ampule.io/managed-by" = "terraform"
  })

  pod_identity_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "EksPodIdentity"
      Effect    = "Allow"
      Action    = ["sts:AssumeRole", "sts:TagSession"]
      Principal = { Service = "pods.eks.amazonaws.com" }
    }]
  })

  session_api_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid    = "InspectEnrollingInstance"
      Effect = "Allow"
      Action = [
        "autoscaling:DescribeAutoScalingInstances",
        "ec2:DescribeInstances",
      ]
      Resource = "*"
    }]
  })

  operator_observe_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid    = "InspectExecutionFleet"
      Effect = "Allow"
      Action = [
        "autoscaling:DescribeAutoScalingGroups",
        "autoscaling:DescribeLifecycleHooks",
        "ec2:DescribeInstances",
      ]
      Resource = "*"
    }]
  })
}

resource "aws_kms_key" "checkpoints" {
  description             = "Ampule portable checkpoint objects"
  enable_key_rotation     = true
  deletion_window_in_days = 30
  tags                    = merge(local.tags, { Name = "${var.name}-checkpoints" })

  lifecycle {
    precondition {
      condition     = data.aws_region.current.region == var.aws_region
      error_message = "the AWS provider region must equal aws_region"
    }
  }
}

resource "aws_kms_alias" "checkpoints" {
  name          = "alias/${var.name}-checkpoints"
  target_key_id = aws_kms_key.checkpoints.key_id
}

resource "aws_s3_bucket" "checkpoints" {
  bucket = var.checkpoint_bucket_name
  tags   = merge(local.tags, { Name = "${var.name}-checkpoints" })
}

resource "aws_s3_bucket_ownership_controls" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id

  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_public_access_block" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_versioning" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id

  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id

  rule {
    bucket_key_enabled = true

    apply_server_side_encryption_by_default {
      kms_master_key_id = aws_kms_key.checkpoints.arn
      sse_algorithm     = "aws:kms"
    }
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id

  rule {
    id     = "abort-incomplete-multipart-uploads"
    status = "Enabled"

    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  depends_on = [aws_s3_bucket_versioning.checkpoints]
}

resource "aws_s3_bucket_policy" "checkpoints" {
  bucket = aws_s3_bucket.checkpoints.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "DenyInsecureTransport"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:*"
        Resource = [
          aws_s3_bucket.checkpoints.arn,
          "${aws_s3_bucket.checkpoints.arn}/*",
        ]
        Condition = {
          Bool = { "aws:SecureTransport" = "false" }
        }
      },
    ]
  })

  depends_on = [aws_s3_bucket_public_access_block.checkpoints]
}

resource "aws_kms_key" "database" {
  description             = "Ampule PostgreSQL storage and managed master secret"
  enable_key_rotation     = true
  deletion_window_in_days = 30
  tags                    = merge(local.tags, { Name = "${var.name}-database" })
}

resource "aws_kms_alias" "database" {
  name          = "alias/${var.name}-database"
  target_key_id = aws_kms_key.database.key_id
}

resource "aws_security_group" "database" {
  name_prefix            = "${var.name}-database-"
  description            = "Ampule PostgreSQL; ingress only from declared EKS clients"
  vpc_id                 = var.vpc_id
  revoke_rules_on_delete = true
  tags                   = merge(local.tags, { Name = "${var.name}-database" })

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_vpc_security_group_ingress_rule" "database" {
  for_each = var.database_client_security_group_ids

  security_group_id            = aws_security_group.database.id
  referenced_security_group_id = each.value
  description                  = "PostgreSQL from an approved EKS client security group"
  from_port                    = 5432
  to_port                      = 5432
  ip_protocol                  = "tcp"
}

resource "aws_db_subnet_group" "this" {
  name       = "${var.name}-database"
  subnet_ids = var.private_subnet_ids
  tags       = merge(local.tags, { Name = "${var.name}-database" })
}

resource "aws_db_parameter_group" "this" {
  name_prefix = "${var.name}-postgres17-"
  family      = "postgres17"
  description = "Ampule PostgreSQL 17 TLS requirement"
  tags        = local.tags

  parameter {
    name         = "rds.force_ssl"
    value        = "1"
    apply_method = "pending-reboot"
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_db_instance" "this" {
  identifier = "${var.name}-database"

  engine         = "postgres"
  engine_version = var.database_engine_version
  instance_class = var.database_instance_class

  db_name                       = var.database_name
  username                      = var.database_username
  manage_master_user_password   = true
  master_user_secret_kms_key_id = aws_kms_key.database.arn

  allocated_storage     = var.database_allocated_storage_gib
  max_allocated_storage = var.database_max_allocated_storage_gib
  storage_type          = "gp3"
  storage_encrypted     = true
  kms_key_id            = aws_kms_key.database.arn

  db_subnet_group_name   = aws_db_subnet_group.this.name
  parameter_group_name   = aws_db_parameter_group.this.name
  vpc_security_group_ids = [aws_security_group.database.id]
  publicly_accessible    = false
  multi_az               = true
  port                   = 5432
  network_type           = "IPV4"

  iam_database_authentication_enabled = true

  backup_retention_period    = var.database_backup_retention_days
  backup_window              = "03:00-04:00"
  maintenance_window         = "sun:04:00-sun:05:00"
  auto_minor_version_upgrade = true
  copy_tags_to_snapshot      = true
  delete_automated_backups   = false
  deletion_protection        = true
  skip_final_snapshot        = false
  final_snapshot_identifier  = "${var.name}-database-final"

  enabled_cloudwatch_logs_exports = ["postgresql", "upgrade"]
  performance_insights_enabled    = true
  apply_immediately               = false

  tags = merge(local.tags, { Name = "${var.name}-database" })
}

resource "aws_iam_role" "session_api" {
  name               = "${var.name}-session-api"
  assume_role_policy = local.pod_identity_trust
  tags               = local.tags
}

resource "aws_iam_role_policy" "session_api" {
  name   = "inspect-execution-nodes"
  role   = aws_iam_role.session_api.id
  policy = local.session_api_policy
}

resource "aws_eks_pod_identity_association" "session_api" {
  cluster_name    = var.eks_cluster_name
  namespace       = var.kubernetes_namespace
  service_account = var.session_api_service_account
  role_arn        = aws_iam_role.session_api.arn
  tags            = local.tags
}

resource "aws_iam_role" "operator" {
  name               = "${var.name}-execution-pool-operator"
  assume_role_policy = local.pod_identity_trust
  tags               = local.tags
}

resource "aws_iam_role_policy" "operator_observe" {
  name   = "inspect-execution-fleets"
  role   = aws_iam_role.operator.id
  policy = local.operator_observe_policy
}

resource "aws_eks_pod_identity_association" "operator" {
  cluster_name    = var.eks_cluster_name
  namespace       = var.kubernetes_namespace
  service_account = var.operator_service_account
  role_arn        = aws_iam_role.operator.arn
  tags            = local.tags
}
