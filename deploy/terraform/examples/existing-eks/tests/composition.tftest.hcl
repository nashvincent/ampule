mock_provider "aws" {
  mock_data "aws_eks_cluster" {
    defaults = {
      vpc_config = [{
        vpc_id                    = "vpc-0123456789abcdef0"
        cluster_security_group_id = "sg-0123456789abcdef0"
      }]
    }
  }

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

  mock_data "aws_prefix_list" {
    defaults = {
      id = "pl-0123456789abcdef0"
    }
  }
}

run "existing_eks_composition" {
  command = plan

  variables {
    aws_region                             = "us-east-1"
    eks_cluster_name                       = "platform-test"
    private_subnet_ids                     = ["subnet-0123456789abcdef0", "subnet-0fedcba9876543210"]
    checkpoint_bucket_name                 = "ampule-test-checkpoints-123456789012"
    execution_host_ami_id                  = "ami-0123456789abcdef0"
    execution_profile_revision             = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    control_plane_url                      = "https://node-api.ampule.internal"
    session_api_service_account            = "ampule-session-identity"
    operator_service_account               = "ampule-operator-identity"
    node_api_ca_pem_path                   = "tests/fixtures/node-api-ca.pem"
    model_credential_secret_arns_json_path = "../../../aws/runtime/model-credential-secrets.example.json"
    max_nodes                              = 3
  }

  assert {
    condition = (
      module.default_pool.execution_pool_manifest.spec.limits.minNodes == 0 &&
      module.default_pool.execution_pool_manifest.spec.limits.maxNodes == 3 &&
      module.default_pool.execution_pool_manifest.spec.limits.maxMicroVMsPerNode == 1
    )
    error_message = "the composed pool must preserve the zero-based, one-run-per-node capacity contract"
  }

  assert {
    condition = (
      module.foundation.pod_identity.session_api.service_account == "ampule-session-identity" &&
      module.foundation.pod_identity.execution_pool_operator.service_account == "ampule-operator-identity"
    )
    error_message = "the example must match production Helm service-account identities"
  }

  assert {
    condition = (
      module.foundation.helm_values.sessionApi.serviceAccount.name == "ampule-session-identity" &&
      module.default_pool.helm_values.sessionApi.defaultExecutionPool == "default" &&
      module.foundation.helm_values.operator.serviceAccount.name == "ampule-operator-identity"
    )
    error_message = "helm_values must use keys consumed directly by the Ampule chart"
  }

  assert {
    condition     = module.default_pool.execution_pool_manifest.spec.aws.terminationHookName == "ampule-default-forced-termination"
    error_message = "the composition must preserve the exact lifecycle-hook identity"
  }

  assert {
    condition = (
      module.default_pool.execution_host.model_credential_secret_access == false &&
      length(local.model_credential_secret_arns) == 0
    )
    error_message = "AWS v1 must keep model-secret authority out of the shared execution-host profile"
  }

  assert {
    condition = (
      strcontains(local.execution_host_user_data, "/etc/ampule/node.env") &&
      strcontains(local.execution_host_user_data, "/etc/ampule/node-api-ca.pem") &&
      strcontains(local.execution_host_user_data, "/etc/ampule/model-routes.json") &&
      strcontains(local.execution_host_user_data, "/etc/ampule/pi-models.json") &&
      strcontains(local.execution_host_user_data, "/etc/ampule/model-credential-secrets.json") &&
      strcontains(local.execution_host_user_data, "https://node-api.ampule.internal") &&
      strcontains(local.execution_host_user_data, "ampule-test-checkpoints-123456789012")
    )
    error_message = "the example must render the shipped secretless cloud-init file contract"
  }
}
