mock_provider "aws" {
  mock_data "aws_partition" {
    defaults = {
      partition = "aws"
    }
  }

  mock_data "aws_caller_identity" {
    defaults = {
      account_id = "123456789012"
    }
  }

  mock_data "aws_region" {
    defaults = {
      region = "us-east-1"
    }
  }

  mock_data "aws_vpc" {
    defaults = {
      cidr_block = "10.0.0.0/16"
    }
  }
}

run "production_guards" {
  command = plan

  variables {
    name                       = "ampule-test"
    pool_name                  = "default"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "#cloud-config\nwrite_files: []\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  assert {
    condition = (
      aws_launch_template.execution_host.image_id == "ami-0123456789abcdef0" &&
      aws_launch_template.execution_host.instance_type == "c8i.large" &&
      aws_launch_template.execution_host.cpu_options[0].nested_virtualization == "enabled"
    )
    error_message = "launch template must pin the requested AMI and enable C8i nested virtualization"
  }

  assert {
    condition = (
      aws_launch_template.execution_host.metadata_options[0].http_tokens == "required" &&
      aws_launch_template.execution_host.metadata_options[0].http_put_response_hop_limit == 1 &&
      !aws_launch_template.execution_host.network_interfaces[0].associate_public_ip_address &&
      length(aws_launch_template.execution_host.network_interfaces[0].security_groups) == 1 &&
      aws_launch_template.execution_host.block_device_mappings[0].ebs[0].encrypted
    )
    error_message = "execution hosts must use IMDSv2 hop 1, only the module security group, no public IP, and encrypted EBS"
  }

  assert {
    condition = (
      aws_autoscaling_group.execution_hosts.min_size == 0 &&
      aws_autoscaling_group.execution_hosts.desired_capacity == 0 &&
      aws_autoscaling_group.execution_hosts.protect_from_scale_in
    )
    error_message = "execution fleet must scale to zero and protect every new instance from generic scale-in"
  }

  assert {
    condition = (
      one(aws_autoscaling_group.execution_hosts.initial_lifecycle_hook).lifecycle_transition == "autoscaling:EC2_INSTANCE_TERMINATING" &&
      one(aws_autoscaling_group.execution_hosts.initial_lifecycle_hook).default_result == "ABANDON" &&
      one(aws_autoscaling_group.execution_hosts.initial_lifecycle_hook).heartbeat_timeout == 300 &&
      aws_autoscaling_group.execution_hosts.instance_lifecycle_policy[0].retention_triggers[0].terminate_hook_abandon == "retain"
    )
    error_message = "forced scale-in must enter the initial hook and retain the instance when ABANDON wins"
  }

  assert {
    condition = toset(jsondecode(aws_iam_role_policy.execution_host.policy).Statement[0].Resource) == toset([
      "arn:aws:s3:::ampule-test-checkpoints/workspace/blobs/sha256/*",
      "arn:aws:s3:::ampule-test-checkpoints/workspace/manifests/sha256/*",
    ])
    error_message = "execution role must be scoped to Ampule content-addressed checkpoint objects"
  }

  assert {
    condition = (
      jsondecode(aws_iam_role_policy.execution_host.policy).Statement[1].Action == ["kms:Decrypt", "kms:GenerateDataKey"] &&
      jsondecode(aws_iam_role_policy.execution_host.policy).Statement[1].Condition.StringEquals["kms:ViaService"] == "s3.us-east-1.amazonaws.com"
    )
    error_message = "execution-host KMS authority must be usable only through S3"
  }

  assert {
    condition = (
      length(jsondecode(aws_iam_role_policy.execution_host.policy).Statement) == 2 &&
      !strcontains(aws_iam_role_policy.execution_host.policy, "secretsmanager:")
    )
    error_message = "the shared execution-host profile must not be able to read model credentials"
  }

  assert {
    condition     = !strcontains(aws_iam_role_policy.execution_host.policy, "autoscaling:")
    error_message = "execution hosts must not control the ASG lifecycle"
  }

  assert {
    condition = (
      contains(local.operator_mutation_actions, "autoscaling:CompleteLifecycleAction") &&
      contains(local.operator_mutation_actions, "autoscaling:RecordLifecycleActionHeartbeat") &&
      contains(local.operator_mutation_actions, "autoscaling:TerminateInstanceInAutoScalingGroup")
    )
    error_message = "the central operator must own heartbeat, completion, and retained cleanup"
  }

  assert {
    condition = (
      local.fleet_policy.termination_hook_name == local.termination_hook_name &&
      local.execution_pool.spec.aws.terminationHookName == local.termination_hook_name &&
      local.execution_pool.spec.aws.drainDeadlineSeconds == 600
    )
    error_message = "fleet catalog and ExecutionPool must share the exact termination-hook identity and a drain deadline beyond one heartbeat timeout"
  }
}

run "reject_non_c8i_instance" {
  command = plan

  variables {
    name                       = "ampule-test"
    pool_name                  = "default"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    instance_type              = "m8i.large"
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "#cloud-config\nwrite_files: []\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  expect_failures = [var.instance_type]
}

run "reject_model_secret_authority_on_shared_host_role" {
  command = plan

  variables {
    name                       = "ampule-test"
    pool_name                  = "default"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "#cloud-config\nwrite_files: []\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    credential_secret_arns     = ["arn:aws:secretsmanager:us-east-1:123456789012:secret:ampule/model/claude-AbCdEf"]
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  expect_failures = [var.credential_secret_arns]
}

run "reject_fleet_above_lifecycle_envelope" {
  command = plan

  variables {
    name                       = "ampule-test"
    pool_name                  = "default"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    max_nodes                  = 33
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "#cloud-config\nwrite_files: []\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  expect_failures = [var.max_nodes]
}

run "reject_overlong_execution_host_role_name" {
  command = plan

  variables {
    name                       = "deployment-name-at-thirty-two-ch"
    pool_name                  = "pool-name-that-makes-the-combined-role-name-too-long"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "#cloud-config\nwrite_files: []\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  expect_failures = [aws_iam_role.execution_host]
}

run "reject_secret_private_key_in_user_data" {
  command = plan

  variables {
    name                       = "ampule-test"
    pool_name                  = "default"
    aws_region                 = "us-east-1"
    vpc_id                     = "vpc-0123456789abcdef0"
    private_subnet_ids         = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    https_egress_cidrs         = ["10.0.0.0/8"]
    ami_id                     = "ami-0123456789abcdef0"
    execution_profile_revision = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    user_data                  = "-----BEGIN PRIVATE KEY-----\nforbidden\n"
    checkpoint_bucket_arn      = "arn:aws:s3:::ampule-test-checkpoints"
    checkpoint_kms_key_arn     = "arn:aws:kms:us-east-1:123456789012:key/01234567-89ab-cdef-0123-456789abcdef"
    operator_role_name         = "ampule-test-execution-pool-operator"
  }

  expect_failures = [var.user_data]
}
