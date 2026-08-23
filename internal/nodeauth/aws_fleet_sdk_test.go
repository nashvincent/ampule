package nodeauth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	autotypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func TestAWSFleetSDKInspectorReturnsExactEvidence(t *testing.T) {
	instanceID := "i-0123456789abcdef0"
	inspector := &AWSFleetSDKInspector{
		ec2Client: func(region string) ec2DescribeAPI {
			if region != "us-east-1" {
				t.Fatalf("EC2 region = %q", region)
			}
			return fakeEC2Describe{output: validEC2Output(instanceID)}
		},
		autoScalingClient: func(region string) autoScalingDescribeAPI {
			if region != "us-east-1" {
				t.Fatalf("ASG region = %q", region)
			}
			return fakeASGDescribe{output: validASGOutput(instanceID)}
		},
	}
	evidence, err := inspector.Inspect(context.Background(), testAWSFleetPolicy(), instanceID)
	if err != nil {
		t.Fatal(err)
	}
	want := AWSInstanceEvidence{
		InstanceID: instanceID, AMI: "ami-0123456789abcdef0", State: "running",
		AutoScalingGroup: "ampule-a", AutoScalingLifecycle: "InService", AutoScalingHealth: "HEALTHY",
		LaunchTemplateID: "lt-123", LaunchTemplateVersion: "7",
	}
	if evidence != want {
		t.Fatalf("evidence = %#v, want %#v", evidence, want)
	}
}

func TestExactEC2EvidenceRejectsAmbiguousOrIncompleteResults(t *testing.T) {
	instanceID := "i-0123456789abcdef0"
	valid := validEC2Output(instanceID)
	tests := []struct {
		name   string
		output *ec2.DescribeInstancesOutput
		want   error
	}{
		{name: "nil", output: nil, want: ErrEnrollmentRejected},
		{name: "pagination", output: &ec2.DescribeInstancesOutput{NextToken: aws.String("next"), Reservations: valid.Reservations}, want: ErrEnrollmentRejected},
		{name: "no reservations", output: &ec2.DescribeInstancesOutput{}, want: ErrEnrollmentRejected},
		{name: "two reservations", output: &ec2.DescribeInstancesOutput{Reservations: append(valid.Reservations, valid.Reservations[0])}, want: ErrEnrollmentRejected},
		{name: "no instances", output: &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{}}}, want: ErrEnrollmentRejected},
		{name: "two instances", output: &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{valid.Reservations[0].Instances[0], valid.Reservations[0].Instances[0]}}}}, want: ErrEnrollmentRejected},
		{name: "wrong instance", output: ec2Output("i-fffffffffffffffff", "ami-0123456789abcdef0", ec2types.InstanceStateNameRunning), want: ErrEnrollmentRejected},
		{name: "missing state", output: &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{InstanceId: aws.String(instanceID), ImageId: aws.String("ami-0123456789abcdef0")}}}}}, want: ErrEnrollmentRejected},
		{name: "missing ami", output: ec2Output(instanceID, "", ec2types.InstanceStateNameRunning), want: errors.New("incomplete")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := exactEC2Evidence(tt.output, instanceID)
			if errors.Is(tt.want, ErrEnrollmentRejected) {
				if !errors.Is(err, ErrEnrollmentRejected) {
					t.Fatalf("error = %v, want ErrEnrollmentRejected", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want.Error()) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestAWSFleetSDKInspectorRejectsAmbiguousASGResults(t *testing.T) {
	instanceID := "i-0123456789abcdef0"
	valid := validASGOutput(instanceID)
	tests := []struct {
		name   string
		output *autoscaling.DescribeAutoScalingInstancesOutput
	}{
		{name: "nil", output: nil},
		{name: "pagination", output: &autoscaling.DescribeAutoScalingInstancesOutput{NextToken: aws.String("next"), AutoScalingInstances: valid.AutoScalingInstances}},
		{name: "none", output: &autoscaling.DescribeAutoScalingInstancesOutput{}},
		{name: "two", output: &autoscaling.DescribeAutoScalingInstancesOutput{AutoScalingInstances: append(valid.AutoScalingInstances, valid.AutoScalingInstances[0])}},
		{name: "missing id", output: &autoscaling.DescribeAutoScalingInstancesOutput{AutoScalingInstances: []autotypes.AutoScalingInstanceDetails{{}}}},
		{name: "wrong id", output: validASGOutput("i-fffffffffffffffff")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inspector := &AWSFleetSDKInspector{
				ec2Client:         func(string) ec2DescribeAPI { return fakeEC2Describe{output: validEC2Output(instanceID)} },
				autoScalingClient: func(string) autoScalingDescribeAPI { return fakeASGDescribe{output: tt.output} },
			}
			if _, err := inspector.Inspect(context.Background(), testAWSFleetPolicy(), instanceID); !errors.Is(err, ErrEnrollmentRejected) {
				t.Fatalf("error = %v, want ErrEnrollmentRejected", err)
			}
		})
	}
}

func TestAWSFleetSDKInspectorPreservesIndependentAPIFailures(t *testing.T) {
	instanceID := "i-0123456789abcdef0"
	ec2Failure := errors.New("ec2 unavailable")
	inspector := &AWSFleetSDKInspector{
		ec2Client:         func(string) ec2DescribeAPI { return fakeEC2Describe{err: ec2Failure} },
		autoScalingClient: func(string) autoScalingDescribeAPI { return fakeASGDescribe{output: validASGOutput(instanceID)} },
	}
	if _, err := inspector.Inspect(context.Background(), testAWSFleetPolicy(), instanceID); !errors.Is(err, ec2Failure) {
		t.Fatalf("EC2 error = %v", err)
	}

	asgFailure := errors.New("asg unavailable")
	inspector.ec2Client = func(string) ec2DescribeAPI { return fakeEC2Describe{output: validEC2Output(instanceID)} }
	inspector.autoScalingClient = func(string) autoScalingDescribeAPI { return fakeASGDescribe{err: asgFailure} }
	if _, err := inspector.Inspect(context.Background(), testAWSFleetPolicy(), instanceID); !errors.Is(err, asgFailure) {
		t.Fatalf("ASG error = %v", err)
	}

	if _, err := (*AWSFleetSDKInspector)(nil).Inspect(context.Background(), testAWSFleetPolicy(), instanceID); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("nil inspector error = %v", err)
	}
	if _, err := inspector.Inspect(context.Background(), testAWSFleetPolicy(), "bad-instance"); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("invalid instance error = %v", err)
	}
}

type fakeEC2Describe struct {
	output *ec2.DescribeInstancesOutput
	err    error
}

func (f fakeEC2Describe) DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return f.output, f.err
}

type fakeASGDescribe struct {
	output *autoscaling.DescribeAutoScalingInstancesOutput
	err    error
}

func (f fakeASGDescribe) DescribeAutoScalingInstances(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
	return f.output, f.err
}

func validEC2Output(instanceID string) *ec2.DescribeInstancesOutput {
	return ec2Output(instanceID, "ami-0123456789abcdef0", ec2types.InstanceStateNameRunning)
}

func ec2Output(instanceID, ami string, state ec2types.InstanceStateName) *ec2.DescribeInstancesOutput {
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{
		InstanceId: aws.String(instanceID), ImageId: aws.String(ami), State: &ec2types.InstanceState{Name: state},
	}}}}}
}

func validASGOutput(instanceID string) *autoscaling.DescribeAutoScalingInstancesOutput {
	return &autoscaling.DescribeAutoScalingInstancesOutput{AutoScalingInstances: []autotypes.AutoScalingInstanceDetails{{
		InstanceId: aws.String(instanceID), AutoScalingGroupName: aws.String("ampule-a"),
		LifecycleState: aws.String("InService"), HealthStatus: aws.String("HEALTHY"),
		LaunchTemplate: &autotypes.LaunchTemplateSpecification{LaunchTemplateId: aws.String("lt-123"), Version: aws.String("7")},
	}}}
}
