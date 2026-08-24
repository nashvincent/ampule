output "checkpoint_bucket" {
  value = module.foundation.checkpoint_bucket
}

output "database" {
  description = "RDS metadata. Materialize a Kubernetes DATABASE_URL secret outside Terraform."
  value       = module.foundation.database
}

output "pod_identity" {
  value = module.foundation.pod_identity
}

output "fleet_catalog_json" {
  description = "Mount this exact JSON in session-api; do not synthesize enrollment policy from the CR."
  value       = module.default_pool.fleet_catalog_json
}

output "execution_pool_manifest_yaml" {
  description = "Apply after the Helm chart has installed or upgraded its CRD."
  value       = module.default_pool.execution_pool_manifest_yaml
}

output "helm_values" {
  description = "Non-secret values accepted directly by Ampule's AWS Helm profile."
  value = {
    sessionApi = merge(
      module.foundation.helm_values.sessionApi,
      module.default_pool.helm_values.sessionApi,
    )
    operator = module.foundation.helm_values.operator
  }
}
