package awsasg

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	autotypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func TestDescribeReturnsValidatedGroupAndExactInput(t *testing.T) {
	api := &fakeAutoScaling{describeOutput: validOutput()}
	client := testClient(t, api)

	group, err := client.Describe(context.Background(), validConfig())
	if err != nil {
		t.Fatal(err)
	}
	if group.ARN != validGroupARN() || group.DesiredCapacity != 2 || group.MinSize != 0 || group.MaxSize != 10 {
		t.Fatalf("group = %#v", group)
	}
	if len(group.Instances) != 1 || group.Instances[0] != (Instance{
		ID: "i-0123456789abcdef0", Lifecycle: "InService", Health: "Healthy", ProtectedFromScaleIn: true,
		LaunchTime: validLaunchTime(),
	}) {
		t.Fatalf("instances = %#v", group.Instances)
	}
	if len(api.describeInputs) != 1 {
		t.Fatalf("Describe calls = %d", len(api.describeInputs))
	}
	input := api.describeInputs[0]
	if len(input.AutoScalingGroupNames) != 1 || input.AutoScalingGroupNames[0] != "ampule-a" ||
		input.IncludeInstances == nil || !*input.IncludeInstances || input.MaxRecords == nil || *input.MaxRecords != 1 ||
		input.NextToken != nil || len(input.Filters) != 0 {
		t.Fatalf("Describe input = %#v", input)
	}
}

func TestDescribeRequiresExactEC2LaunchTimeEvidence(t *testing.T) {
	tests := []struct {
		name   string
		output *ec2.DescribeInstancesOutput
	}{
		{name: "nil", output: nil},
		{name: "pagination", output: &ec2.DescribeInstancesOutput{NextToken: aws.String("next"), Reservations: validEC2Output().Reservations}},
		{name: "missing", output: &ec2.DescribeInstancesOutput{}},
		{name: "foreign ID", output: ec2Output(ec2Instance("i-fffffffffffffffff", validLaunchTime()))},
		{name: "duplicate ID", output: ec2Output(
			ec2Instance("i-0123456789abcdef0", validLaunchTime()),
			ec2Instance("i-0123456789abcdef0", validLaunchTime()),
		)},
		{name: "missing launch time", output: ec2Output(ec2types.Instance{InstanceId: aws.String("i-0123456789abcdef0")})},
		{name: "zero launch time", output: ec2Output(ec2Instance("i-0123456789abcdef0", time.Time{}))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAutoScaling{describeOutput: validOutput()}
			ec2Client := &fakeEC2{describeOutput: tt.output}
			_, err := testClientWithEC2(t, api, ec2Client).Describe(context.Background(), validConfig())
			if !errors.Is(err, ErrUnexpectedGroup) {
				t.Fatalf("error = %v, want ErrUnexpectedGroup", err)
			}
		})
	}
}

func TestDescribeMapsExactLaunchTimesByInstanceID(t *testing.T) {
	output := validOutput()
	second := output.AutoScalingGroups[0].Instances[0]
	second.InstanceId = aws.String("i-fffffffffffffffff")
	output.AutoScalingGroups[0].Instances = append(output.AutoScalingGroups[0].Instances, second)
	firstTime := validLaunchTime()
	secondTime := firstTime.Add(time.Minute)
	ec2Client := &fakeEC2{describeOutput: &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{
		{Instances: []ec2types.Instance{ec2Instance("i-fffffffffffffffff", secondTime)}},
		{Instances: []ec2types.Instance{ec2Instance("i-0123456789abcdef0", firstTime)}},
	}}}
	group, err := testClientWithEC2(t, &fakeAutoScaling{describeOutput: output}, ec2Client).Describe(context.Background(), validConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(group.Instances) != 2 || !group.Instances[0].LaunchTime.Equal(firstTime) || !group.Instances[1].LaunchTime.Equal(secondTime) {
		t.Fatalf("instances = %#v", group.Instances)
	}
	if len(ec2Client.describeInputs) != 1 {
		t.Fatalf("EC2 Describe calls = %d", len(ec2Client.describeInputs))
	}
	input := ec2Client.describeInputs[0]
	if len(input.InstanceIds) != 2 || input.InstanceIds[0] != "i-0123456789abcdef0" || input.InstanceIds[1] != "i-fffffffffffffffff" ||
		input.NextToken != nil || input.MaxResults != nil || len(input.Filters) != 0 {
		t.Fatalf("EC2 Describe input = %#v", input)
	}
}

func TestDescribeRejectsInvalidConfigBeforeAWS(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "account", mutate: func(c *Config) { c.AccountID = "123" }},
		{name: "region", mutate: func(c *Config) { c.Region = "local" }},
		{name: "empty group", mutate: func(c *Config) { c.GroupName = "" }},
		{name: "group whitespace", mutate: func(c *Config) { c.GroupName = " ampule-a" }},
		{name: "group control", mutate: func(c *Config) { c.GroupName = "ampule\na" }},
		{name: "empty pool", mutate: func(c *Config) { c.OwnershipPool = "" }},
		{name: "pool control", mutate: func(c *Config) { c.OwnershipPool = "pool\x00a" }},
		{name: "launch template name", mutate: func(c *Config) { c.LaunchTemplateID = "template-name" }},
		{name: "mutable latest version", mutate: func(c *Config) { c.LaunchTemplateVersion = "$Latest" }},
		{name: "zero version", mutate: func(c *Config) { c.LaunchTemplateVersion = "0" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := validConfig()
			tt.mutate(&config)
			api := &fakeAutoScaling{describeOutput: validOutput()}
			_, err := testClient(t, api).Describe(context.Background(), config)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error = %v, want ErrInvalidConfig", err)
			}
			if len(api.describeInputs) != 0 {
				t.Fatal("invalid config reached AWS")
			}
		})
	}

	if _, err := (*Client)(nil).Describe(context.Background(), validConfig()); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("nil client error = %v", err)
	}
}

func TestDescribeRejectsAmbiguousResults(t *testing.T) {
	valid := validOutput()
	tests := []struct {
		name   string
		output *autoscaling.DescribeAutoScalingGroupsOutput
	}{
		{name: "nil", output: nil},
		{name: "pagination", output: &autoscaling.DescribeAutoScalingGroupsOutput{NextToken: aws.String("next"), AutoScalingGroups: valid.AutoScalingGroups}},
		{name: "empty pagination", output: &autoscaling.DescribeAutoScalingGroupsOutput{NextToken: aws.String(""), AutoScalingGroups: valid.AutoScalingGroups}},
		{name: "zero groups", output: &autoscaling.DescribeAutoScalingGroupsOutput{}},
		{name: "duplicate groups", output: &autoscaling.DescribeAutoScalingGroupsOutput{AutoScalingGroups: []autotypes.AutoScalingGroup{valid.AutoScalingGroups[0], valid.AutoScalingGroups[0]}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertUnexpectedGroup(t, tt.output)
		})
	}
}

func TestDescribeRejectsGroupIdentityMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*autotypes.AutoScalingGroup)
	}{
		{name: "group name", mutate: func(g *autotypes.AutoScalingGroup) { g.AutoScalingGroupName = aws.String("other") }},
		{name: "missing ARN", mutate: func(g *autotypes.AutoScalingGroup) { g.AutoScalingGroupARN = nil }},
		{name: "partition", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), "arn:aws:", "arn:aws-us-gov:", 1))
		}},
		{name: "service", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), ":autoscaling:", ":ec2:", 1))
		}},
		{name: "region", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), ":us-east-1:", ":us-west-2:", 1))
		}},
		{name: "account", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), ":123456789012:", ":999999999999:", 1))
		}},
		{name: "resource type", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), ":autoScalingGroup:", ":other:", 1))
		}},
		{name: "missing UUID", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), ":group-uuid:", "::", 1))
		}},
		{name: "ARN group", mutate: func(g *autotypes.AutoScalingGroup) {
			g.AutoScalingGroupARN = aws.String(strings.Replace(validGroupARN(), "/ampule-a", "/other", 1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := validOutput()
			tt.mutate(&output.AutoScalingGroups[0])
			assertUnexpectedGroup(t, output)
		})
	}
}

func TestDescribeRejectsOwnershipLaunchTemplateAndProtectionMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*autotypes.AutoScalingGroup)
	}{
		{name: "missing ownership tag", mutate: func(g *autotypes.AutoScalingGroup) { g.Tags = nil }},
		{name: "wrong ownership value", mutate: func(g *autotypes.AutoScalingGroup) { g.Tags[0].Value = aws.String("other") }},
		{name: "duplicate ownership tag", mutate: func(g *autotypes.AutoScalingGroup) { g.Tags = append(g.Tags, g.Tags[0]) }},
		{name: "launch configuration", mutate: func(g *autotypes.AutoScalingGroup) { g.LaunchConfigurationName = aws.String("") }},
		{name: "mixed instances", mutate: func(g *autotypes.AutoScalingGroup) { g.MixedInstancesPolicy = &autotypes.MixedInstancesPolicy{} }},
		{name: "missing launch template", mutate: func(g *autotypes.AutoScalingGroup) { g.LaunchTemplate = nil }},
		{name: "launch template ID", mutate: func(g *autotypes.AutoScalingGroup) {
			g.LaunchTemplate.LaunchTemplateId = aws.String("lt-fffffffffffffffff")
		}},
		{name: "launch template version", mutate: func(g *autotypes.AutoScalingGroup) { g.LaunchTemplate.Version = aws.String("8") }},
		{name: "missing new-instance protection", mutate: func(g *autotypes.AutoScalingGroup) { g.NewInstancesProtectedFromScaleIn = nil }},
		{name: "disabled new-instance protection", mutate: func(g *autotypes.AutoScalingGroup) { g.NewInstancesProtectedFromScaleIn = aws.Bool(false) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := validOutput()
			tt.mutate(&output.AutoScalingGroups[0])
			assertUnexpectedGroup(t, output)
		})
	}
}

func TestDescribeValidatesExactTerminationHookAndRetentionPolicy(t *testing.T) {
	baseHook := autotypes.LifecycleHook{
		AutoScalingGroupName: aws.String("ampule-a"), LifecycleHookName: aws.String("ampule-terminate"),
		LifecycleTransition: aws.String("autoscaling:EC2_INSTANCE_TERMINATING"), DefaultResult: aws.String("ABANDON"), HeartbeatTimeout: aws.Int32(300),
	}
	cases := []struct {
		name   string
		hooks  []autotypes.LifecycleHook
		mutate func(*autotypes.AutoScalingGroup)
	}{
		{name: "missing hook"},
		{name: "duplicate termination hooks", hooks: []autotypes.LifecycleHook{baseHook, baseHook}},
		{name: "wrong default", hooks: []autotypes.LifecycleHook{func() autotypes.LifecycleHook { h := baseHook; h.DefaultResult = aws.String("CONTINUE"); return h }()}},
		{name: "wrong timeout", hooks: []autotypes.LifecycleHook{func() autotypes.LifecycleHook { h := baseHook; h.HeartbeatTimeout = aws.Int32(60); return h }()}},
		{name: "missing retention", hooks: []autotypes.LifecycleHook{baseHook}, mutate: func(g *autotypes.AutoScalingGroup) { g.InstanceLifecyclePolicy = nil }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			output := validOutput()
			if test.mutate != nil {
				test.mutate(&output.AutoScalingGroups[0])
			}
			api := &fakeAutoScaling{describeOutput: output, hookOutput: &autoscaling.DescribeLifecycleHooksOutput{LifecycleHooks: test.hooks}}
			if _, err := testClient(t, api).Describe(context.Background(), validConfig()); !errors.Is(err, ErrUnexpectedGroup) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestDescribeAllowsOneTerminationHookAlongsideLaunchHooks(t *testing.T) {
	termination := autotypes.LifecycleHook{
		AutoScalingGroupName: aws.String("ampule-a"), LifecycleHookName: aws.String("ampule-terminate"),
		LifecycleTransition: aws.String("autoscaling:EC2_INSTANCE_TERMINATING"), DefaultResult: aws.String("ABANDON"), HeartbeatTimeout: aws.Int32(300),
	}
	launch := autotypes.LifecycleHook{
		AutoScalingGroupName: aws.String("ampule-a"), LifecycleHookName: aws.String("bootstrap"),
		LifecycleTransition: aws.String("autoscaling:EC2_INSTANCE_LAUNCHING"), DefaultResult: aws.String("ABANDON"), HeartbeatTimeout: aws.Int32(300),
	}
	api := &fakeAutoScaling{describeOutput: validOutput(), hookOutput: &autoscaling.DescribeLifecycleHooksOutput{LifecycleHooks: []autotypes.LifecycleHook{launch, termination}}}
	if _, err := testClient(t, api).Describe(context.Background(), validConfig()); err != nil {
		t.Fatal(err)
	}
}

func TestTerminationLifecycleOperationsUseExactInstanceAndResult(t *testing.T) {
	for _, lifecycle := range []autotypes.LifecycleState{autotypes.LifecycleStateTerminatingWait, autotypes.LifecycleStateTerminatingRetained} {
		output := validOutput()
		output.AutoScalingGroups[0].Instances[0].LifecycleState = lifecycle
		output.AutoScalingGroups[0].Instances[0].ProtectedFromScaleIn = aws.Bool(false)
		api := &fakeAutoScaling{describeOutput: output}
		client := testClient(t, api)
		switch lifecycle {
		case autotypes.LifecycleStateTerminatingWait:
			if err := client.RecordTerminationHeartbeat(context.Background(), validConfig(), "i-0123456789abcdef0"); err != nil {
				t.Fatal(err)
			}
			if err := client.CompleteTermination(context.Background(), validConfig(), "i-0123456789abcdef0", LifecycleAbandon); err != nil {
				t.Fatal(err)
			}
			if len(api.heartbeatInputs) != 1 || len(api.completeInputs) != 1 || aws.ToString(api.completeInputs[0].LifecycleActionResult) != "ABANDON" ||
				aws.ToString(api.completeInputs[0].LifecycleHookName) != "ampule-terminate" || aws.ToString(api.completeInputs[0].InstanceId) != "i-0123456789abcdef0" {
				t.Fatalf("heartbeat/complete = %#v %#v", api.heartbeatInputs, api.completeInputs)
			}
		case autotypes.LifecycleStateTerminatingRetained:
			if err := client.TerminateRetained(context.Background(), validConfig(), "i-0123456789abcdef0"); err != nil {
				t.Fatal(err)
			}
			if len(api.terminateInputs) != 1 || api.terminateInputs[0].ShouldDecrementDesiredCapacity == nil || *api.terminateInputs[0].ShouldDecrementDesiredCapacity {
				t.Fatalf("retained termination = %#v", api.terminateInputs)
			}
		}
	}
}

func TestDescribeRejectsInvalidCapacity(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*autotypes.AutoScalingGroup)
	}{
		{name: "missing desired", mutate: func(g *autotypes.AutoScalingGroup) { g.DesiredCapacity = nil }},
		{name: "missing minimum", mutate: func(g *autotypes.AutoScalingGroup) { g.MinSize = nil }},
		{name: "missing maximum", mutate: func(g *autotypes.AutoScalingGroup) { g.MaxSize = nil }},
		{name: "negative minimum", mutate: func(g *autotypes.AutoScalingGroup) { g.MinSize = aws.Int32(-1) }},
		{name: "zero maximum", mutate: func(g *autotypes.AutoScalingGroup) { g.MaxSize = aws.Int32(0) }},
		{name: "minimum above desired", mutate: func(g *autotypes.AutoScalingGroup) { g.MinSize = aws.Int32(3) }},
		{name: "desired above maximum", mutate: func(g *autotypes.AutoScalingGroup) { g.DesiredCapacity = aws.Int32(11) }},
		{name: "maximum above managed capacity", mutate: func(g *autotypes.AutoScalingGroup) { g.MaxSize = aws.Int32(MaxManagedCapacity + 1) }},
		{name: "unbounded instances", mutate: func(g *autotypes.AutoScalingGroup) {
			g.Instances = make([]autotypes.Instance, MaxManagedInstances+1)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := validOutput()
			tt.mutate(&output.AutoScalingGroups[0])
			assertUnexpectedGroup(t, output)
		})
	}
}

func TestDescribeRejectsInvalidInstanceEvidence(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*autotypes.AutoScalingGroup)
	}{
		{name: "invalid ID", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].InstanceId = aws.String("bad") }},
		{name: "empty lifecycle", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].LifecycleState = "" }},
		{name: "empty health", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].HealthStatus = aws.String("") }},
		{name: "health control", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].HealthStatus = aws.String("Healthy\n") }},
		{name: "missing protection", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].ProtectedFromScaleIn = nil }},
		{name: "disabled protection", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].ProtectedFromScaleIn = aws.Bool(false) }},
		{name: "launch configuration", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].LaunchConfigurationName = aws.String("") }},
		{name: "missing launch template", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].LaunchTemplate = nil }},
		{name: "launch template ID", mutate: func(g *autotypes.AutoScalingGroup) {
			g.Instances[0].LaunchTemplate.LaunchTemplateId = aws.String("lt-fffffffffffffffff")
		}},
		{name: "launch template version", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances[0].LaunchTemplate.Version = aws.String("8") }},
		{name: "duplicate instance", mutate: func(g *autotypes.AutoScalingGroup) { g.Instances = append(g.Instances, g.Instances[0]) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := validOutput()
			tt.mutate(&output.AutoScalingGroups[0])
			assertUnexpectedGroup(t, output)
		})
	}
}

func TestSetDesiredOnlyScalesUpWithExactInput(t *testing.T) {
	api := &fakeAutoScaling{describeOutput: validOutput(), setOutput: &autoscaling.SetDesiredCapacityOutput{}}
	client := testClient(t, api)
	if err := client.SetDesired(context.Background(), validConfig(), 4); err != nil {
		t.Fatal(err)
	}
	if len(api.describeInputs) != 1 || len(api.setInputs) != 1 {
		t.Fatalf("calls: describe=%d set=%d", len(api.describeInputs), len(api.setInputs))
	}
	input := api.setInputs[0]
	if aws.ToString(input.AutoScalingGroupName) != "ampule-a" || aws.ToInt32(input.DesiredCapacity) != 4 ||
		input.HonorCooldown == nil || *input.HonorCooldown || input.DesiredCapacity == nil {
		t.Fatalf("SetDesired input = %#v", input)
	}
}

func TestSetDesiredRejectsInvalidOrScaleDownTargets(t *testing.T) {
	tests := []struct {
		name         string
		target       int32
		want         error
		wantDescribe int
	}{
		{name: "negative", target: -1, want: ErrInvalidConfig, wantDescribe: 0},
		{name: "scale down", target: 1, want: ErrUnsafeScaleDown, wantDescribe: 1},
		{name: "above maximum", target: 11, want: ErrInvalidConfig, wantDescribe: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAutoScaling{describeOutput: validOutput()}
			err := testClient(t, api).SetDesired(context.Background(), validConfig(), tt.target)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if len(api.describeInputs) != tt.wantDescribe || len(api.setInputs) != 0 {
				t.Fatalf("calls: describe=%d set=%d", len(api.describeInputs), len(api.setInputs))
			}
		})
	}
}

func TestTerminateRequiresFreshInstanceEvidenceAndUsesExactInput(t *testing.T) {
	for _, decrement := range []bool{false, true} {
		t.Run(map[bool]string{false: "replace", true: "decrement"}[decrement], func(t *testing.T) {
			api := &fakeAutoScaling{describeOutput: validOutput(), terminateOutput: &autoscaling.TerminateInstanceInAutoScalingGroupOutput{}}
			client := testClient(t, api)
			err := client.Terminate(context.Background(), validConfig(), "i-0123456789abcdef0", decrement)
			if err != nil {
				t.Fatal(err)
			}
			if len(api.describeInputs) != 1 || len(api.terminateInputs) != 1 {
				t.Fatalf("calls: describe=%d terminate=%d", len(api.describeInputs), len(api.terminateInputs))
			}
			input := api.terminateInputs[0]
			if aws.ToString(input.AutoScalingGroupName) != "ampule-a" || aws.ToString(input.InstanceId) != "i-0123456789abcdef0" ||
				len(input.InstanceIds) != 0 || input.ShouldDecrementDesiredCapacity == nil || *input.ShouldDecrementDesiredCapacity != decrement {
				t.Fatalf("Terminate input = %#v", input)
			}
		})
	}
}

func TestTerminateRejectsInvalidOrForeignInstance(t *testing.T) {
	api := &fakeAutoScaling{describeOutput: validOutput()}
	client := testClient(t, api)
	if err := client.Terminate(context.Background(), validConfig(), "not-an-instance", true); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid ID error = %v", err)
	}
	if len(api.describeInputs) != 0 {
		t.Fatal("invalid ID reached AWS")
	}
	if err := client.Terminate(context.Background(), validConfig(), "i-fffffffffffffffff", true); !errors.Is(err, ErrInstanceNotFound) {
		t.Fatalf("foreign instance error = %v", err)
	}
	if len(api.terminateInputs) != 0 {
		t.Fatal("foreign instance reached terminate API")
	}
}

func TestAPIErrorsRemainDiscoverable(t *testing.T) {
	describeErr := errors.New("describe unavailable")
	api := &fakeAutoScaling{describeErr: describeErr}
	client := testClient(t, api)
	if _, err := client.Describe(context.Background(), validConfig()); !errors.Is(err, describeErr) {
		t.Fatalf("Describe error = %v", err)
	}
	if err := client.SetDesired(context.Background(), validConfig(), 4); !errors.Is(err, describeErr) {
		t.Fatalf("SetDesired describe error = %v", err)
	}
	if err := client.Terminate(context.Background(), validConfig(), "i-0123456789abcdef0", true); !errors.Is(err, describeErr) {
		t.Fatalf("Terminate describe error = %v", err)
	}

	ec2Err := errors.New("EC2 unavailable")
	api = &fakeAutoScaling{describeOutput: validOutput()}
	client = testClientWithEC2(t, api, &fakeEC2{describeErr: ec2Err})
	if _, err := client.Describe(context.Background(), validConfig()); !errors.Is(err, ec2Err) {
		t.Fatalf("EC2 Describe error = %v", err)
	}

	setErr := errors.New("set unavailable")
	api = &fakeAutoScaling{describeOutput: validOutput(), setErr: setErr}
	if err := testClient(t, api).SetDesired(context.Background(), validConfig(), 4); !errors.Is(err, setErr) {
		t.Fatalf("SetDesired error = %v", err)
	}
	terminateErr := errors.New("terminate unavailable")
	api = &fakeAutoScaling{describeOutput: validOutput(), terminateErr: terminateErr}
	if err := testClient(t, api).Terminate(context.Background(), validConfig(), "i-0123456789abcdef0", true); !errors.Is(err, terminateErr) {
		t.Fatalf("Terminate error = %v", err)
	}
}

func assertUnexpectedGroup(t *testing.T, output *autoscaling.DescribeAutoScalingGroupsOutput) {
	t.Helper()
	api := &fakeAutoScaling{describeOutput: output}
	_, err := testClient(t, api).Describe(context.Background(), validConfig())
	if !errors.Is(err, ErrUnexpectedGroup) {
		t.Fatalf("error = %v, want ErrUnexpectedGroup", err)
	}
}

func testClient(t *testing.T, api autoScalingAPI) *Client {
	t.Helper()
	return testClientWithEC2(t, api, &fakeEC2{describeOutput: validEC2Output()})
}

func testClientWithEC2(t *testing.T, api autoScalingAPI, ec2Client ec2API) *Client {
	t.Helper()
	return &Client{autoScalingForRegion: func(region string) autoScalingAPI {
		if region != "us-east-1" {
			t.Fatalf("Auto Scaling region = %q", region)
		}
		return api
	}, ec2ForRegion: func(region string) ec2API {
		if region != "us-east-1" {
			t.Fatalf("EC2 region = %q", region)
		}
		return ec2Client
	}}
}

func validConfig() Config {
	return Config{
		AccountID: "123456789012", Region: "us-east-1", GroupName: "ampule-a", OwnershipPool: "pool-a",
		LaunchTemplateID: "lt-0123456789abcdef0", LaunchTemplateVersion: "7", TerminationHookName: "ampule-terminate",
	}
}

func validGroupARN() string {
	return "arn:aws:autoscaling:us-east-1:123456789012:autoScalingGroup:group-uuid:autoScalingGroupName/ampule-a"
}

func validOutput() *autoscaling.DescribeAutoScalingGroupsOutput {
	launchTemplate := func() *autotypes.LaunchTemplateSpecification {
		return &autotypes.LaunchTemplateSpecification{
			LaunchTemplateId: aws.String("lt-0123456789abcdef0"), Version: aws.String("7"),
		}
	}
	return &autoscaling.DescribeAutoScalingGroupsOutput{AutoScalingGroups: []autotypes.AutoScalingGroup{{
		AutoScalingGroupName: aws.String("ampule-a"), AutoScalingGroupARN: aws.String(validGroupARN()),
		DesiredCapacity: aws.Int32(2), MinSize: aws.Int32(0), MaxSize: aws.Int32(10),
		Tags: []autotypes.TagDescription{
			{Key: aws.String(OwnershipTagKey), Value: aws.String("pool-a")},
			{Key: aws.String("environment"), Value: aws.String("test")},
		},
		LaunchTemplate: launchTemplate(), NewInstancesProtectedFromScaleIn: aws.Bool(true),
		InstanceLifecyclePolicy: &autotypes.InstanceLifecyclePolicy{RetentionTriggers: &autotypes.RetentionTriggers{TerminateHookAbandon: autotypes.RetentionActionRetain}},
		Instances: []autotypes.Instance{{
			InstanceId: aws.String("i-0123456789abcdef0"), LifecycleState: autotypes.LifecycleStateInService,
			HealthStatus: aws.String("Healthy"), ProtectedFromScaleIn: aws.Bool(true), LaunchTemplate: launchTemplate(),
		}},
	}}}
}

func validLaunchTime() time.Time {
	return time.Date(2026, time.August, 23, 12, 34, 56, 0, time.UTC)
}

func validEC2Output() *ec2.DescribeInstancesOutput {
	return ec2Output(ec2Instance("i-0123456789abcdef0", validLaunchTime()))
}

func ec2Instance(instanceID string, launchTime time.Time) ec2types.Instance {
	return ec2types.Instance{InstanceId: aws.String(instanceID), LaunchTime: aws.Time(launchTime)}
}

func ec2Output(instances ...ec2types.Instance) *ec2.DescribeInstancesOutput {
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: instances}}}
}

type fakeAutoScaling struct {
	describeOutput  *autoscaling.DescribeAutoScalingGroupsOutput
	describeErr     error
	setOutput       *autoscaling.SetDesiredCapacityOutput
	setErr          error
	terminateOutput *autoscaling.TerminateInstanceInAutoScalingGroupOutput
	terminateErr    error
	hookOutput      *autoscaling.DescribeLifecycleHooksOutput
	heartbeatInputs []*autoscaling.RecordLifecycleActionHeartbeatInput
	completeInputs  []*autoscaling.CompleteLifecycleActionInput

	describeInputs  []*autoscaling.DescribeAutoScalingGroupsInput
	setInputs       []*autoscaling.SetDesiredCapacityInput
	terminateInputs []*autoscaling.TerminateInstanceInAutoScalingGroupInput
}

func (f *fakeAutoScaling) DescribeLifecycleHooks(_ context.Context, _ *autoscaling.DescribeLifecycleHooksInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeLifecycleHooksOutput, error) {
	if f.hookOutput != nil {
		return f.hookOutput, nil
	}
	return &autoscaling.DescribeLifecycleHooksOutput{LifecycleHooks: []autotypes.LifecycleHook{{
		AutoScalingGroupName: aws.String("ampule-a"), LifecycleHookName: aws.String("ampule-terminate"),
		LifecycleTransition: aws.String("autoscaling:EC2_INSTANCE_TERMINATING"), DefaultResult: aws.String("ABANDON"), HeartbeatTimeout: aws.Int32(300),
	}}}, nil
}

func (f *fakeAutoScaling) RecordLifecycleActionHeartbeat(_ context.Context, input *autoscaling.RecordLifecycleActionHeartbeatInput, _ ...func(*autoscaling.Options)) (*autoscaling.RecordLifecycleActionHeartbeatOutput, error) {
	f.heartbeatInputs = append(f.heartbeatInputs, input)
	return &autoscaling.RecordLifecycleActionHeartbeatOutput{}, nil
}

func (f *fakeAutoScaling) CompleteLifecycleAction(_ context.Context, input *autoscaling.CompleteLifecycleActionInput, _ ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error) {
	f.completeInputs = append(f.completeInputs, input)
	return &autoscaling.CompleteLifecycleActionOutput{}, nil
}

type fakeEC2 struct {
	describeOutput *ec2.DescribeInstancesOutput
	describeErr    error
	describeInputs []*ec2.DescribeInstancesInput
}

func (f *fakeEC2) DescribeInstances(_ context.Context, input *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.describeInputs = append(f.describeInputs, input)
	return f.describeOutput, f.describeErr
}

func (f *fakeAutoScaling) DescribeAutoScalingGroups(_ context.Context, input *autoscaling.DescribeAutoScalingGroupsInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
	f.describeInputs = append(f.describeInputs, input)
	return f.describeOutput, f.describeErr
}

func (f *fakeAutoScaling) SetDesiredCapacity(_ context.Context, input *autoscaling.SetDesiredCapacityInput, _ ...func(*autoscaling.Options)) (*autoscaling.SetDesiredCapacityOutput, error) {
	f.setInputs = append(f.setInputs, input)
	return f.setOutput, f.setErr
}

func (f *fakeAutoScaling) TerminateInstanceInAutoScalingGroup(_ context.Context, input *autoscaling.TerminateInstanceInAutoScalingGroupInput, _ ...func(*autoscaling.Options)) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error) {
	f.terminateInputs = append(f.terminateInputs, input)
	return f.terminateOutput, f.terminateErr
}
