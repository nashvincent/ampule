package nodeauth

import "testing"

func TestAWSFleetPolicyIdentityProjectsOnlyImmutableOperatorIdentity(t *testing.T) {
	policy := testAWSFleetPolicy()
	policy.LaunchTemplateID = "lt-0123456789abcdef0"
	policy.LaunchTemplateVersion = "7"
	service := &Service{aws: &AWSEnrollment{catalog: &AWSFleetCatalog{
		revision: "catalog-r7", byPool: map[string]AWSFleetPolicy{policy.Pool: policy},
	}}}
	identity, ok := service.AWSFleetPolicyIdentity(policy.Pool)
	if !ok {
		t.Fatal("configured fleet identity was not returned")
	}
	if identity.CatalogRevision != "catalog-r7" || identity.Pool != policy.Pool ||
		identity.Partition != policy.Partition || identity.AccountID != policy.AccountID ||
		identity.Region != policy.Region || identity.AutoScalingGroup != policy.AutoScalingGroup ||
		identity.LaunchTemplateID != policy.LaunchTemplateID || identity.LaunchTemplateVersion != policy.LaunchTemplateVersion ||
		identity.TerminationHookName != policy.TerminationHookName {
		t.Fatalf("identity = %+v", identity)
	}
	if _, ok := service.AWSFleetPolicyIdentity("unknown"); ok {
		t.Fatal("unknown pool returned an identity")
	}
}

func TestAWSFleetPolicyIdentityRejectsUnpinnedOrUnconfiguredPolicy(t *testing.T) {
	policy := testAWSFleetPolicy()
	service := &Service{aws: &AWSEnrollment{catalog: &AWSFleetCatalog{
		revision: "catalog-r1", byPool: map[string]AWSFleetPolicy{policy.Pool: policy},
	}}}
	if _, ok := service.AWSFleetPolicyIdentity(policy.Pool); ok {
		t.Fatal("policy without immutable launch template was exposed")
	}
	if _, ok := (*Service)(nil).AWSFleetPolicyIdentity(policy.Pool); ok {
		t.Fatal("nil service returned an identity")
	}
}
