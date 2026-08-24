locals {
  fleet_policy = {
    pool                    = var.pool_name
    partition               = data.aws_partition.current.partition
    account_id              = data.aws_caller_identity.current.account_id
    region                  = var.aws_region
    sts_endpoint            = "https://sts.${var.aws_region}.amazonaws.com"
    auto_scaling_group      = aws_autoscaling_group.execution_hosts.name
    allowed_ami_ids         = [var.ami_id]
    launch_template_id      = aws_launch_template.execution_host.id
    launch_template_version = tostring(aws_launch_template.execution_host.latest_version)
    termination_hook_name   = local.termination_hook_name
  }

  admission_policy_revision = "sha256:${sha256(jsonencode(local.fleet_policy))}"

  fleet_catalog = {
    revision = local.admission_policy_revision
    pools    = [local.fleet_policy]
  }

  execution_pool = {
    apiVersion = "execution.ampule.io/v1alpha1"
    kind       = "ExecutionPool"
    metadata   = { name = var.pool_name }
    spec = {
      provider                 = "aws-asg"
      architecture             = "amd64"
      executionProfileRevision = var.execution_profile_revision
      limits = {
        minNodes           = 0
        maxNodes           = var.max_nodes
        maxMicroVMsPerNode = 1
      }
      aws = {
        accountID                = data.aws_caller_identity.current.account_id
        region                   = var.aws_region
        autoScalingGroupName     = aws_autoscaling_group.execution_hosts.name
        launchTemplateID         = aws_launch_template.execution_host.id
        launchTemplateVersion    = tostring(aws_launch_template.execution_host.latest_version)
        admissionPolicyRevision  = local.admission_policy_revision
        terminationHookName      = local.termination_hook_name
        scaleDownDelaySeconds    = var.scale_down_delay_seconds
        registrationGraceSeconds = var.registration_grace_seconds
        drainDeadlineSeconds     = var.drain_deadline_seconds
      }
    }
  }
}

output "auto_scaling_group" {
  description = "Exact ASG identity reconciled by Ampule."
  value = {
    name = aws_autoscaling_group.execution_hosts.name
    arn  = aws_autoscaling_group.execution_hosts.arn
  }
}

output "launch_template" {
  description = "Immutable launch-template identity accepted by enrollment and reconciliation."
  value = {
    id      = aws_launch_template.execution_host.id
    version = tostring(aws_launch_template.execution_host.latest_version)
    ami_id  = var.ami_id
  }
}

output "execution_host" {
  description = "Execution-host identity and network metadata."
  value = {
    role_arn               = aws_iam_role.execution_host.arn
    instance_profile_arn   = aws_iam_instance_profile.execution_host.arn
    security_group_id      = aws_security_group.execution_host.id
    lifecycle_hook_name    = local.termination_hook_name
    credential_secret_arns = sort(tolist(var.credential_secret_arns))
  }
}

output "fleet_catalog" {
  description = "Typed server-owned enrollment catalog object."
  value       = local.fleet_catalog
}

output "fleet_catalog_json" {
  description = "Exact JSON mounted at AMPULE_AWS_FLEET_CATALOG_PATH in session-api."
  value       = jsonencode(local.fleet_catalog)
}

output "admission_policy_revision" {
  description = "Revision shared by the fleet catalog and ExecutionPool CR."
  value       = local.admission_policy_revision
}

output "execution_pool_manifest" {
  description = "Typed ExecutionPool Kubernetes object."
  value       = local.execution_pool
}

output "execution_pool_manifest_yaml" {
  description = "ExecutionPool YAML for kubectl apply."
  value       = yamlencode(local.execution_pool)
}

output "helm_values" {
  description = "Exact non-secret fleet-catalog values consumed by Ampule's AWS Helm profile."
  value = {
    aws = {
      region           = var.aws_region
      fleetCatalogJSON = jsonencode(local.fleet_catalog)
    }
  }
}
