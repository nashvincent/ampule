data "aws_partition" "current" {}

data "aws_caller_identity" "current" {}

data "aws_region" "current" {}

data "aws_vpc" "this" {
  id = var.vpc_id
}

locals {
  tags = merge(var.tags, {
    "ampule.io/deployment"     = var.name
    "ampule.io/execution-pool" = var.pool_name
    "ampule.io/managed-by"     = "terraform"
  })

  termination_hook_name    = "${var.name}-${var.pool_name}-forced-termination"
  execution_host_role_name = "${var.name}-${var.pool_name}-execution-host"

  operator_mutation_actions = [
    "autoscaling:CompleteLifecycleAction",
    "autoscaling:RecordLifecycleActionHeartbeat",
    "autoscaling:SetDesiredCapacity",
    "autoscaling:TerminateInstanceInAutoScalingGroup",
  ]

  ec2_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "Ec2InstanceProfile"
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "ec2.amazonaws.com" }
    }]
  })

  execution_host_policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [
        {
          Sid    = "PortableCheckpointObjects"
          Effect = "Allow"
          Action = ["s3:GetObject", "s3:PutObject"]
          Resource = [
            "${var.checkpoint_bucket_arn}/workspace/blobs/sha256/*",
            "${var.checkpoint_bucket_arn}/workspace/manifests/sha256/*",
          ]
        },
        {
          Sid      = "CheckpointKey"
          Effect   = "Allow"
          Action   = ["kms:Decrypt", "kms:GenerateDataKey"]
          Resource = var.checkpoint_kms_key_arn
          Condition = {
            StringEquals = {
              "kms:ViaService" = "s3.${var.aws_region}.amazonaws.com"
            }
          }
        },
      ],
      length(var.credential_secret_arns) == 0 ? [] : [{
        Sid      = "MaterializeModelCredentials"
        Effect   = "Allow"
        Action   = "secretsmanager:GetSecretValue"
        Resource = sort(tolist(var.credential_secret_arns))
      }],
      length(var.credential_kms_key_arns) == 0 ? [] : [{
        Sid      = "DecryptModelCredentials"
        Effect   = "Allow"
        Action   = "kms:Decrypt"
        Resource = sort(tolist(var.credential_kms_key_arns))
        Condition = {
          StringEquals = {
            "kms:ViaService" = "secretsmanager.${var.aws_region}.amazonaws.com"
          }
        }
      }],
    )
  })
}

resource "aws_security_group" "execution_host" {
  name_prefix            = "${var.name}-${var.pool_name}-host-"
  description            = "Ampule execution hosts; no inbound path"
  vpc_id                 = var.vpc_id
  revoke_rules_on_delete = true
  tags                   = merge(local.tags, { Name = "${var.name}-${var.pool_name}-host" })

  lifecycle {
    create_before_destroy = true

    precondition {
      condition     = data.aws_region.current.region == var.aws_region
      error_message = "the AWS provider region must equal aws_region"
    }

    precondition {
      condition     = length(var.https_egress_cidrs) + length(var.https_egress_prefix_list_ids) > 0
      error_message = "at least one explicit HTTPS egress CIDR or prefix list is required"
    }

    precondition {
      condition = alltrue(concat(
        [startswith(var.checkpoint_kms_key_arn, "arn:aws:kms:${var.aws_region}:${data.aws_caller_identity.current.account_id}:key/")],
        [for arn in var.credential_secret_arns : startswith(arn, "arn:aws:secretsmanager:${var.aws_region}:${data.aws_caller_identity.current.account_id}:secret:")],
        [for arn in var.credential_kms_key_arns : startswith(arn, "arn:aws:kms:${var.aws_region}:${data.aws_caller_identity.current.account_id}:key/")],
      ))
      error_message = "checkpoint and credential resources must belong to the configured region and provider account"
    }
  }
}

resource "aws_vpc_security_group_egress_rule" "https_ipv4" {
  for_each = var.https_egress_cidrs

  security_group_id = aws_security_group.execution_host.id
  description       = "TLS to private control plane, S3, Secrets Manager, and approved model endpoints"
  cidr_ipv4         = each.value
  from_port         = 443
  to_port           = 443
  ip_protocol       = "tcp"
}

resource "aws_vpc_security_group_egress_rule" "https_prefix_list" {
  for_each = var.https_egress_prefix_list_ids

  security_group_id = aws_security_group.execution_host.id
  description       = "TLS to an explicitly approved AWS service prefix list"
  prefix_list_id    = each.value
  from_port         = 443
  to_port           = 443
  ip_protocol       = "tcp"
}

resource "aws_vpc_security_group_egress_rule" "dns_udp" {
  security_group_id = aws_security_group.execution_host.id
  description       = "DNS within the execution VPC"
  cidr_ipv4         = data.aws_vpc.this.cidr_block
  from_port         = 53
  to_port           = 53
  ip_protocol       = "udp"
}

resource "aws_vpc_security_group_egress_rule" "dns_tcp" {
  security_group_id = aws_security_group.execution_host.id
  description       = "DNS fallback within the execution VPC"
  cidr_ipv4         = data.aws_vpc.this.cidr_block
  from_port         = 53
  to_port           = 53
  ip_protocol       = "tcp"
}

resource "aws_vpc_security_group_egress_rule" "amazon_time_sync" {
  security_group_id = aws_security_group.execution_host.id
  description       = "Amazon Time Sync for SigV4 and checkpoint ordering"
  cidr_ipv4         = "169.254.169.123/32"
  from_port         = 123
  to_port           = 123
  ip_protocol       = "udp"
}

resource "aws_iam_role" "execution_host" {
  name               = local.execution_host_role_name
  assume_role_policy = local.ec2_trust
  tags               = local.tags

  lifecycle {
    precondition {
      condition     = length(local.execution_host_role_name) <= 64
      error_message = "name and pool_name produce an IAM role name longer than 64 characters"
    }
  }
}

resource "aws_iam_instance_profile" "execution_host" {
  name = local.execution_host_role_name
  role = aws_iam_role.execution_host.name
  tags = local.tags
}

resource "aws_iam_role_policy" "execution_host" {
  name   = "runtime"
  role   = aws_iam_role.execution_host.id
  policy = local.execution_host_policy
}

resource "aws_launch_template" "execution_host" {
  name_prefix   = "${var.name}-${var.pool_name}-"
  description   = "Pinned Ampule execution host with KVM nested virtualization"
  image_id      = var.ami_id
  instance_type = var.instance_type
  user_data     = base64encode(var.user_data)
  ebs_optimized = true

  update_default_version = false

  cpu_options {
    nested_virtualization = "enabled"
  }

  iam_instance_profile {
    arn = aws_iam_instance_profile.execution_host.arn
  }

  metadata_options {
    http_endpoint               = "enabled"
    http_protocol_ipv6          = "disabled"
    http_put_response_hop_limit = 1
    http_tokens                 = "required"
    instance_metadata_tags      = "disabled"
  }

  monitoring {
    enabled = true
  }

  network_interfaces {
    associate_public_ip_address = false
    delete_on_termination       = true
    device_index                = 0
    security_groups             = [aws_security_group.execution_host.id]
  }

  block_device_mappings {
    device_name = "/dev/sda1"

    ebs {
      delete_on_termination = true
      encrypted             = true
      volume_size           = var.root_volume_size_gib
      volume_type           = "gp3"
    }
  }

  tag_specifications {
    resource_type = "instance"
    tags          = merge(local.tags, { Name = "${var.name}-${var.pool_name}-execution-host" })
  }

  tag_specifications {
    resource_type = "volume"
    tags          = local.tags
  }

  tags = local.tags

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_autoscaling_group" "execution_hosts" {
  name_prefix = "${var.name}-${var.pool_name}-"

  min_size         = 0
  desired_capacity = 0
  max_size         = var.max_nodes

  vpc_zone_identifier       = var.private_subnet_ids
  health_check_type         = "EC2"
  health_check_grace_period = var.registration_grace_seconds

  protect_from_scale_in     = true
  wait_for_capacity_timeout = "0"
  force_delete              = false

  launch_template {
    id      = aws_launch_template.execution_host.id
    version = aws_launch_template.execution_host.latest_version
  }

  initial_lifecycle_hook {
    name                 = local.termination_hook_name
    default_result       = "ABANDON"
    heartbeat_timeout    = 300
    lifecycle_transition = "autoscaling:EC2_INSTANCE_TERMINATING"
  }

  instance_lifecycle_policy {
    retention_triggers {
      terminate_hook_abandon = "retain"
    }
  }

  dynamic "tag" {
    for_each = local.tags
    content {
      key                 = tag.key
      value               = tag.value
      propagate_at_launch = true
    }
  }

  lifecycle {
    ignore_changes = [desired_capacity]
  }
}

resource "aws_iam_role_policy" "operator_mutation" {
  name = "${var.pool_name}-mutate-exact-fleet"
  role = var.operator_role_name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "MutateExactExecutionFleet"
      Effect   = "Allow"
      Action   = local.operator_mutation_actions
      Resource = aws_autoscaling_group.execution_hosts.arn
    }]
  })
}
