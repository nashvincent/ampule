package nodeauth

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

type ec2DescribeAPI interface {
	DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
}

type autoScalingDescribeAPI interface {
	DescribeAutoScalingInstances(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error)
}

type AWSFleetSDKInspector struct {
	ec2Client         func(string) ec2DescribeAPI
	autoScalingClient func(string) autoScalingDescribeAPI
}

func NewAWSFleetSDKInspector(config aws.Config) *AWSFleetSDKInspector {
	return &AWSFleetSDKInspector{
		ec2Client: func(region string) ec2DescribeAPI {
			return ec2.NewFromConfig(config, func(options *ec2.Options) { options.Region = region })
		},
		autoScalingClient: func(region string) autoScalingDescribeAPI {
			return autoscaling.NewFromConfig(config, func(options *autoscaling.Options) { options.Region = region })
		},
	}
}

func (i *AWSFleetSDKInspector) Inspect(ctx context.Context, policy AWSFleetPolicy, instanceID string) (AWSInstanceEvidence, error) {
	if i == nil || i.ec2Client == nil || i.autoScalingClient == nil || !awsInstancePattern.MatchString(instanceID) {
		return AWSInstanceEvidence{}, ErrEnrollmentRejected
	}
	ec2Output, err := i.ec2Client(policy.Region).DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{instanceID}})
	if err != nil {
		return AWSInstanceEvidence{}, fmt.Errorf("inspect EC2 instance: %w", err)
	}
	evidence, err := exactEC2Evidence(ec2Output, instanceID)
	if err != nil {
		return AWSInstanceEvidence{}, err
	}
	autoScalingOutput, err := i.autoScalingClient(policy.Region).DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{
		InstanceIds: []string{instanceID}, MaxRecords: aws.Int32(1),
	})
	if err != nil {
		return AWSInstanceEvidence{}, fmt.Errorf("inspect Auto Scaling instance: %w", err)
	}
	if autoScalingOutput == nil || len(autoScalingOutput.AutoScalingInstances) != 1 ||
		autoScalingOutput.AutoScalingInstances[0].InstanceId == nil ||
		*autoScalingOutput.AutoScalingInstances[0].InstanceId != instanceID || autoScalingOutput.NextToken != nil {
		return AWSInstanceEvidence{}, ErrEnrollmentRejected
	}
	detail := autoScalingOutput.AutoScalingInstances[0]
	evidence.AutoScalingGroup = aws.ToString(detail.AutoScalingGroupName)
	evidence.AutoScalingLifecycle = aws.ToString(detail.LifecycleState)
	evidence.AutoScalingHealth = aws.ToString(detail.HealthStatus)
	if detail.LaunchTemplate != nil {
		evidence.LaunchTemplateID = aws.ToString(detail.LaunchTemplate.LaunchTemplateId)
		evidence.LaunchTemplateVersion = aws.ToString(detail.LaunchTemplate.Version)
	}
	return evidence, nil
}

func exactEC2Evidence(output *ec2.DescribeInstancesOutput, instanceID string) (AWSInstanceEvidence, error) {
	if output == nil || output.NextToken != nil || len(output.Reservations) != 1 || len(output.Reservations[0].Instances) != 1 {
		return AWSInstanceEvidence{}, ErrEnrollmentRejected
	}
	instance := output.Reservations[0].Instances[0]
	if aws.ToString(instance.InstanceId) != instanceID || instance.State == nil {
		return AWSInstanceEvidence{}, ErrEnrollmentRejected
	}
	evidence := AWSInstanceEvidence{
		InstanceID: instanceID,
		AMI:        aws.ToString(instance.ImageId),
		State:      string(instance.State.Name),
	}
	if evidence.AMI == "" || evidence.State == "" {
		return AWSInstanceEvidence{}, errors.New("AWS instance evidence is incomplete")
	}
	return evidence, nil
}
