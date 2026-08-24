package nodeauth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAWSFleetCatalogStrictAndUnambiguous(t *testing.T) {
	validPool := `{
    "pool":"pool-a","partition":"aws","account_id":"123456789012",
    "region":"us-east-1","sts_endpoint":"https://sts.us-east-1.amazonaws.com",
    "auto_scaling_group":"ampule-a","allowed_ami_ids":["ami-bbbbbbbb","ami-aaaaaaaa"],
    "termination_hook_name":"ampule-terminate"
  }`
	tests := []struct {
		name    string
		doc     string
		wantErr string
	}{
		{name: "valid", doc: `{"revision":"r1","pools":[` + validPool + `]}`},
		{name: "unknown top level field", doc: `{"revision":"r1","pools":[` + validPool + `],"extra":true}`, wantErr: "unknown field"},
		{name: "unknown policy field", doc: `{"revision":"r1","pools":[` + strings.TrimSuffix(validPool, "}") + `,"extra":true}]}`, wantErr: "unknown field"},
		{name: "trailing value", doc: `{"revision":"r1","pools":[` + validPool + `]} {}`, wantErr: "exactly one"},
		{name: "missing revision", doc: `{"pools":[` + validPool + `]}`, wantErr: "revision"},
		{name: "empty pools", doc: `{"revision":"r1","pools":[]}`, wantErr: "at least one"},
		{name: "duplicate pool", doc: `{"revision":"r1","pools":[` + validPool + `,` + validPool + `]}`, wantErr: "duplicate pool"},
		{name: "ambiguous fleet", doc: `{"revision":"r1","pools":[` + validPool + `,` + strings.Replace(validPool, `"pool-a"`, `"pool-b"`, 1) + `]}`, wantErr: "ambiguously"},
		{name: "duplicate ami", doc: `{"revision":"r1","pools":[` + strings.Replace(validPool, `"ami-bbbbbbbb","ami-aaaaaaaa"`, `"ami-aaaaaaaa","ami-aaaaaaaa"`, 1) + `]}`, wantErr: "duplicate AMI"},
		{name: "partial launch template", doc: `{"revision":"r1","pools":[` + strings.TrimSuffix(validPool, "}") + `,"launch_template_id":"lt-1"}]}`, wantErr: "together"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fleets.json")
			if err := os.WriteFile(path, []byte(tt.doc), 0o600); err != nil {
				t.Fatal(err)
			}
			catalog, err := LoadAWSFleetCatalog(path)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("LoadAWSFleetCatalog() error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			policy, ok := catalog.Policy("pool-a")
			if !ok {
				t.Fatal("pool-a is absent")
			}
			if got, want := strings.Join(policy.AllowedAMIIDs, ","), "ami-aaaaaaaa,ami-bbbbbbbb"; got != want {
				t.Fatalf("sorted AMIs = %q, want %q", got, want)
			}
			policy.AllowedAMIIDs[0] = "ami-cccccccc"
			again, _ := catalog.Policy("pool-a")
			if again.AllowedAMIIDs[0] != "ami-aaaaaaaa" {
				t.Fatal("Policy exposed mutable catalog slice")
			}
		})
	}
}

func TestValidateAWSFleetPolicyRejectsUnsafeConfiguration(t *testing.T) {
	base := testAWSFleetPolicy()
	tests := []struct {
		name   string
		mutate func(*AWSFleetPolicy)
	}{
		{"blank pool", func(p *AWSFleetPolicy) { p.Pool = " " }},
		{"pool newline", func(p *AWSFleetPolicy) { p.Pool = "a\nb" }},
		{"partition", func(p *AWSFleetPolicy) { p.Partition = "aws-us-gov" }},
		{"account", func(p *AWSFleetPolicy) { p.AccountID = "123" }},
		{"region", func(p *AWSFleetPolicy) { p.Region = "moon-1" }},
		{"unpinned sts", func(p *AWSFleetPolicy) { p.STSEndpoint = "https://sts.amazonaws.com" }},
		{"blank asg", func(p *AWSFleetPolicy) { p.AutoScalingGroup = "" }},
		{"no amis", func(p *AWSFleetPolicy) { p.AllowedAMIIDs = nil }},
		{"bad ami", func(p *AWSFleetPolicy) { p.AllowedAMIIDs = []string{"ami-nope"} }},
		{"template mismatch", func(p *AWSFleetPolicy) { p.LaunchTemplateVersion = "7" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := base
			policy.AllowedAMIIDs = append([]string(nil), base.AllowedAMIIDs...)
			tt.mutate(&policy)
			if err := validateAWSFleetPolicy(policy); err == nil {
				t.Fatal("unsafe fleet policy was accepted")
			}
		})
	}
}

func TestAuthorizeAWSInstanceDerivesCanonicalIdentityAndRejectsMismatch(t *testing.T) {
	policy := testAWSFleetPolicy()
	policy.LaunchTemplateID = "lt-123"
	policy.LaunchTemplateVersion = "7"
	caller := AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}
	evidence := AWSInstanceEvidence{
		InstanceID: caller.InstanceID, AMI: "ami-0123456789abcdef0", State: "running",
		AutoScalingGroup: "ampule-a", AutoScalingLifecycle: "InService", AutoScalingHealth: "healthy",
		LaunchTemplateID: "lt-123", LaunchTemplateVersion: "7",
	}
	identity, lifecycle, err := authorizeAWSInstance(policy, caller, evidence)
	if err != nil {
		t.Fatal(err)
	}
	if identity != (Identity{NodeID: "aws/aws/123456789012/us-east-1/i-0123456789abcdef0", Pool: "pool-a"}) {
		t.Fatalf("identity = %#v", identity)
	}
	if lifecycle != "InService" {
		t.Fatalf("lifecycle = %q", lifecycle)
	}

	tests := []struct {
		name   string
		mutate func(*AWSFleetPolicy, *AWSCallerIdentity, *AWSInstanceEvidence)
	}{
		{"partition", func(_ *AWSFleetPolicy, c *AWSCallerIdentity, _ *AWSInstanceEvidence) { c.Partition = "aws-cn" }},
		{"account", func(_ *AWSFleetPolicy, c *AWSCallerIdentity, _ *AWSInstanceEvidence) { c.AccountID = "999999999999" }},
		{"instance", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) {
			e.InstanceID = "i-fffffffffffffffff"
		}},
		{"state", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) { e.State = "stopped" }},
		{"asg", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) { e.AutoScalingGroup = "other" }},
		{"lifecycle", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) {
			e.AutoScalingLifecycle = "Standby"
		}},
		{"health", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) {
			e.AutoScalingHealth = "UNHEALTHY"
		}},
		{"ami", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) { e.AMI = "ami-fffffffffffffffff" }},
		{"template id", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) { e.LaunchTemplateID = "lt-other" }},
		{"template version", func(_ *AWSFleetPolicy, _ *AWSCallerIdentity, e *AWSInstanceEvidence) { e.LaunchTemplateVersion = "8" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, c, e := policy, caller, evidence
			tt.mutate(&p, &c, &e)
			if _, _, err := authorizeAWSInstance(p, c, e); !errors.Is(err, ErrEnrollmentRejected) {
				t.Fatalf("error = %v, want ErrEnrollmentRejected", err)
			}
		})
	}
}

func TestAuthorizeAWSInstanceAllowsUnhealthyTerminatingEvidenceForStoreFencing(t *testing.T) {
	policy := testAWSFleetPolicy()
	caller := AWSCallerIdentity{Partition: "aws", AccountID: policy.AccountID, InstanceID: "i-0123456789abcdef0"}
	for _, lifecycle := range []string{"Terminating:Wait", "Terminating:Retained"} {
		evidence := AWSInstanceEvidence{
			InstanceID: caller.InstanceID, AMI: policy.AllowedAMIIDs[0], State: "running",
			AutoScalingGroup: policy.AutoScalingGroup, AutoScalingLifecycle: lifecycle, AutoScalingHealth: "UNHEALTHY",
		}
		_, gotLifecycle, err := authorizeAWSInstance(policy, caller, evidence)
		if err != nil || gotLifecycle != lifecycle {
			t.Fatalf("%s evidence rejected: lifecycle=%q err=%v", lifecycle, gotLifecycle, err)
		}
	}
}

func testAWSFleetPolicy() AWSFleetPolicy {
	return AWSFleetPolicy{
		Pool: "pool-a", Partition: "aws", AccountID: "123456789012", Region: "us-east-1",
		STSEndpoint: "https://sts.us-east-1.amazonaws.com", AutoScalingGroup: "ampule-a",
		AllowedAMIIDs:       []string{"ami-0123456789abcdef0"},
		TerminationHookName: "ampule-terminate",
	}
}
