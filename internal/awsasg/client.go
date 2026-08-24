// Package awsasg provides the narrow, fail-closed AWS Auto Scaling boundary
// used by Ampule's execution-pool controller.
package awsasg

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	autotypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
)

const (
	// OwnershipTagKey is the server-owned tag that binds an Auto Scaling group
	// to one Ampule execution pool.
	OwnershipTagKey = "ampule.io/execution-pool"

	// MaxManagedCapacity is the explicit AWS v1 desired-capacity envelope.
	// MaxManagedInstances permits one full retained generation alongside its
	// replacements while keeping the Kubernetes WAL and heartbeat budget
	// bounded.
	MaxManagedCapacity  = 32
	MaxManagedInstances = 64
	ec2DescribeBatch    = 1_000
)

var (
	ErrInvalidConfig    = errors.New("invalid Auto Scaling configuration")
	ErrUnexpectedGroup  = errors.New("unexpected Auto Scaling group evidence")
	ErrUnsafeScaleDown  = errors.New("SetDesired cannot reduce desired capacity")
	ErrInstanceNotFound = errors.New("instance is not in the configured Auto Scaling group")
	ErrInvalidLifecycle = errors.New("instance lifecycle does not permit the requested operation")

	accountPattern        = regexp.MustCompile(`^[0-9]{12}$`)
	regionPattern         = regexp.MustCompile(`^[a-z]{2}(?:-gov)?-[a-z]+-[0-9]+$`)
	launchTemplatePattern = regexp.MustCompile(`^lt-[0-9a-f]{8,17}$`)
	versionPattern        = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	instancePattern       = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
	hookPattern           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/=+@-]{0,254}$`)
)

// Config is the immutable, controller-owned identity of one execution fleet.
// User requests never populate this value.
type Config struct {
	AccountID             string `json:"account_id"`
	Region                string `json:"region"`
	GroupName             string `json:"group_name"`
	OwnershipPool         string `json:"ownership_pool"`
	LaunchTemplateID      string `json:"launch_template_id"`
	LaunchTemplateVersion string `json:"launch_template_version"`
	TerminationHookName   string `json:"termination_hook_name"`
}

// Group is the validated subset of Auto Scaling state used by the planner.
type Group struct {
	ARN             string     `json:"arn"`
	DesiredCapacity int32      `json:"desired_capacity"`
	MinSize         int32      `json:"min_size"`
	MaxSize         int32      `json:"max_size"`
	Instances       []Instance `json:"instances"`
}

// Instance is evidence that an EC2 instance currently belongs to the group.
type Instance struct {
	ID                   string    `json:"id"`
	Lifecycle            string    `json:"lifecycle"`
	Health               string    `json:"health"`
	ProtectedFromScaleIn bool      `json:"protected_from_scale_in"`
	LaunchTime           time.Time `json:"launch_time"`
}

type autoScalingAPI interface {
	DescribeAutoScalingGroups(context.Context, *autoscaling.DescribeAutoScalingGroupsInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error)
	SetDesiredCapacity(context.Context, *autoscaling.SetDesiredCapacityInput, ...func(*autoscaling.Options)) (*autoscaling.SetDesiredCapacityOutput, error)
	TerminateInstanceInAutoScalingGroup(context.Context, *autoscaling.TerminateInstanceInAutoScalingGroupInput, ...func(*autoscaling.Options)) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error)
	DescribeLifecycleHooks(context.Context, *autoscaling.DescribeLifecycleHooksInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeLifecycleHooksOutput, error)
	RecordLifecycleActionHeartbeat(context.Context, *autoscaling.RecordLifecycleActionHeartbeatInput, ...func(*autoscaling.Options)) (*autoscaling.RecordLifecycleActionHeartbeatOutput, error)
	CompleteLifecycleAction(context.Context, *autoscaling.CompleteLifecycleActionInput, ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error)
}

type LifecycleResult string

const (
	LifecycleContinue LifecycleResult = "CONTINUE"
	LifecycleAbandon  LifecycleResult = "ABANDON"
)

type ec2API interface {
	DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
}

// Client validates fleet identity and evidence before issuing mutations.
type Client struct {
	autoScalingForRegion func(string) autoScalingAPI
	ec2ForRegion         func(string) ec2API
}

// New constructs a production adapter from the controller's AWS credentials.
// Each operation replaces the ambient SDK region with Config.Region.
func New(controllerConfig aws.Config) *Client {
	return &Client{
		autoScalingForRegion: func(region string) autoScalingAPI {
			config := controllerConfig
			config.Region = region
			return autoscaling.NewFromConfig(config)
		},
		ec2ForRegion: func(region string) ec2API {
			config := controllerConfig
			config.Region = region
			return ec2.NewFromConfig(config)
		},
	}
}

// Describe returns state only after validating the exact configured group.
func (c *Client) Describe(ctx context.Context, config Config) (Group, error) {
	if err := validateConfig(config); err != nil {
		return Group{}, err
	}
	if c == nil || c.autoScalingForRegion == nil || c.ec2ForRegion == nil {
		return Group{}, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	return c.describe(ctx, c.autoScalingForRegion(config.Region), c.ec2ForRegion(config.Region), config)
}

func (c *Client) describe(ctx context.Context, autoScalingClient autoScalingAPI, ec2Client ec2API, config Config) (Group, error) {
	output, err := autoScalingClient.DescribeAutoScalingGroups(ctx, &autoscaling.DescribeAutoScalingGroupsInput{
		AutoScalingGroupNames: []string{config.GroupName},
		IncludeInstances:      aws.Bool(true),
		MaxRecords:            aws.Int32(1),
	})
	if err != nil {
		return Group{}, fmt.Errorf("describe Auto Scaling group %q: %w", config.GroupName, err)
	}
	group, err := exactGroup(output, config)
	if err != nil {
		return Group{}, err
	}
	hooks, err := autoScalingClient.DescribeLifecycleHooks(ctx, &autoscaling.DescribeLifecycleHooksInput{
		AutoScalingGroupName: aws.String(config.GroupName),
	})
	if err != nil {
		return Group{}, fmt.Errorf("describe termination lifecycle hook %q: %w", config.TerminationHookName, err)
	}
	if !exactTerminationHook(hooks, config) {
		return Group{}, ErrUnexpectedGroup
	}
	for start := 0; start < len(group.Instances); start += ec2DescribeBatch {
		end := min(start+ec2DescribeBatch, len(group.Instances))
		instanceIDs := make([]string, end-start)
		for index := start; index < end; index++ {
			instanceIDs[index-start] = group.Instances[index].ID
		}
		ec2Output, describeErr := ec2Client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: instanceIDs})
		if describeErr != nil {
			return Group{}, fmt.Errorf("describe EC2 instances in Auto Scaling group %q: %w", config.GroupName, describeErr)
		}
		if err := applyLaunchTimes(group.Instances[start:end], ec2Output); err != nil {
			return Group{}, err
		}
	}
	return group, nil
}

// SetDesired sets an absolute capacity target. It deliberately cannot scale
// down: scale-down must select and terminate explicit, validated instances.
func (c *Client) SetDesired(ctx context.Context, config Config, absoluteTarget int32) error {
	if err := validateConfig(config); err != nil {
		return err
	}
	if absoluteTarget < 0 {
		return fmt.Errorf("%w: desired capacity is negative", ErrInvalidConfig)
	}
	if c == nil || c.autoScalingForRegion == nil || c.ec2ForRegion == nil {
		return fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	api := c.autoScalingForRegion(config.Region)
	group, err := c.describe(ctx, api, c.ec2ForRegion(config.Region), config)
	if err != nil {
		return err
	}
	if absoluteTarget < group.DesiredCapacity {
		return fmt.Errorf("%w: target %d is below current desired capacity %d", ErrUnsafeScaleDown, absoluteTarget, group.DesiredCapacity)
	}
	if absoluteTarget > group.MaxSize {
		return fmt.Errorf("%w: target %d exceeds group maximum %d", ErrInvalidConfig, absoluteTarget, group.MaxSize)
	}
	_, err = api.SetDesiredCapacity(ctx, &autoscaling.SetDesiredCapacityInput{
		AutoScalingGroupName: aws.String(config.GroupName),
		DesiredCapacity:      aws.Int32(absoluteTarget),
		HonorCooldown:        aws.Bool(false),
	})
	if err != nil {
		return fmt.Errorf("set desired capacity for Auto Scaling group %q: %w", config.GroupName, err)
	}
	return nil
}

// Terminate terminates only an instance proven by a fresh Describe response to
// belong to the exact configured group.
func (c *Client) Terminate(ctx context.Context, config Config, instanceID string, decrement bool) error {
	if err := validateConfig(config); err != nil {
		return err
	}
	if !instancePattern.MatchString(instanceID) {
		return fmt.Errorf("%w: invalid instance ID", ErrInvalidConfig)
	}
	if c == nil || c.autoScalingForRegion == nil || c.ec2ForRegion == nil {
		return fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	api := c.autoScalingForRegion(config.Region)
	group, err := c.describe(ctx, api, c.ec2ForRegion(config.Region), config)
	if err != nil {
		return err
	}
	found := false
	for _, instance := range group.Instances {
		if instance.ID == instanceID {
			if instance.Lifecycle != "InService" {
				return fmt.Errorf("%w: %s is %s", ErrInvalidLifecycle, instanceID, instance.Lifecycle)
			}
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrInstanceNotFound, instanceID)
	}
	_, err = api.TerminateInstanceInAutoScalingGroup(ctx, &autoscaling.TerminateInstanceInAutoScalingGroupInput{
		AutoScalingGroupName:           aws.String(config.GroupName),
		InstanceId:                     aws.String(instanceID),
		ShouldDecrementDesiredCapacity: aws.Bool(decrement),
	})
	if err != nil {
		return fmt.Errorf("terminate instance %q in Auto Scaling group %q: %w", instanceID, config.GroupName, err)
	}
	return nil
}

func (c *Client) RecordTerminationHeartbeat(ctx context.Context, config Config, instanceID string) error {
	api, _, err := c.exactLifecycleInstance(ctx, config, instanceID, "Terminating:Wait")
	if err != nil {
		return err
	}
	_, err = api.RecordLifecycleActionHeartbeat(ctx, &autoscaling.RecordLifecycleActionHeartbeatInput{
		AutoScalingGroupName: aws.String(config.GroupName), LifecycleHookName: aws.String(config.TerminationHookName), InstanceId: aws.String(instanceID),
	})
	if err != nil {
		return fmt.Errorf("heartbeat termination lifecycle action for %q: %w", instanceID, err)
	}
	return nil
}

func (c *Client) CompleteTermination(ctx context.Context, config Config, instanceID string, result LifecycleResult) error {
	if result != LifecycleContinue && result != LifecycleAbandon {
		return fmt.Errorf("%w: invalid lifecycle result", ErrInvalidConfig)
	}
	api, _, err := c.exactLifecycleInstance(ctx, config, instanceID, "Terminating:Wait")
	if err != nil {
		return err
	}
	_, err = api.CompleteLifecycleAction(ctx, &autoscaling.CompleteLifecycleActionInput{
		AutoScalingGroupName: aws.String(config.GroupName), LifecycleHookName: aws.String(config.TerminationHookName),
		InstanceId: aws.String(instanceID), LifecycleActionResult: aws.String(string(result)),
	})
	if err != nil {
		return fmt.Errorf("complete termination lifecycle action for %q: %w", instanceID, err)
	}
	return nil
}

// TerminateRetained removes only an exact instance that AWS has already moved
// to Terminating:Retained. Retained instances no longer count toward desired
// capacity, so decrementing desired capacity is always forbidden here.
func (c *Client) TerminateRetained(ctx context.Context, config Config, instanceID string) error {
	api, _, err := c.exactLifecycleInstance(ctx, config, instanceID, "Terminating:Retained")
	if err != nil {
		return err
	}
	_, err = api.TerminateInstanceInAutoScalingGroup(ctx, &autoscaling.TerminateInstanceInAutoScalingGroupInput{
		AutoScalingGroupName: aws.String(config.GroupName), InstanceId: aws.String(instanceID), ShouldDecrementDesiredCapacity: aws.Bool(false),
	})
	if err != nil {
		return fmt.Errorf("terminate retained instance %q: %w", instanceID, err)
	}
	return nil
}

func (c *Client) exactLifecycleInstance(ctx context.Context, config Config, instanceID, lifecycle string) (autoScalingAPI, Instance, error) {
	if err := validateConfig(config); err != nil {
		return nil, Instance{}, err
	}
	if !instancePattern.MatchString(instanceID) || c == nil || c.autoScalingForRegion == nil || c.ec2ForRegion == nil {
		return nil, Instance{}, fmt.Errorf("%w: invalid client or instance", ErrInvalidConfig)
	}
	api := c.autoScalingForRegion(config.Region)
	group, err := c.describe(ctx, api, c.ec2ForRegion(config.Region), config)
	if err != nil {
		return nil, Instance{}, err
	}
	for _, instance := range group.Instances {
		if instance.ID == instanceID {
			if instance.Lifecycle != lifecycle {
				return nil, Instance{}, fmt.Errorf("%w: %s is %s", ErrInvalidLifecycle, instanceID, instance.Lifecycle)
			}
			return api, instance, nil
		}
	}
	return nil, Instance{}, fmt.Errorf("%w: %s", ErrInstanceNotFound, instanceID)
}

func validateConfig(config Config) error {
	if !accountPattern.MatchString(config.AccountID) || !regionPattern.MatchString(config.Region) {
		return fmt.Errorf("%w: invalid account or region", ErrInvalidConfig)
	}
	if !validText(config.GroupName, 255) || !validText(config.OwnershipPool, 128) {
		return fmt.Errorf("%w: invalid group or ownership pool", ErrInvalidConfig)
	}
	if !launchTemplatePattern.MatchString(config.LaunchTemplateID) || !versionPattern.MatchString(config.LaunchTemplateVersion) {
		return fmt.Errorf("%w: launch template must use an immutable ID and numeric version", ErrInvalidConfig)
	}
	if !hookPattern.MatchString(config.TerminationHookName) {
		return fmt.Errorf("%w: invalid termination hook name", ErrInvalidConfig)
	}
	return nil
}

func exactGroup(output *autoscaling.DescribeAutoScalingGroupsOutput, config Config) (Group, error) {
	if output == nil || output.NextToken != nil || len(output.AutoScalingGroups) != 1 {
		return Group{}, ErrUnexpectedGroup
	}
	evidence := output.AutoScalingGroups[0]
	if aws.ToString(evidence.AutoScalingGroupName) != config.GroupName ||
		!exactGroupARN(aws.ToString(evidence.AutoScalingGroupARN), config) ||
		!exactOwnershipTag(evidence.Tags, config.OwnershipPool) ||
		evidence.LaunchConfigurationName != nil || evidence.MixedInstancesPolicy != nil ||
		evidence.LaunchTemplate == nil ||
		aws.ToString(evidence.LaunchTemplate.LaunchTemplateId) != config.LaunchTemplateID ||
		aws.ToString(evidence.LaunchTemplate.Version) != config.LaunchTemplateVersion ||
		evidence.NewInstancesProtectedFromScaleIn == nil || !*evidence.NewInstancesProtectedFromScaleIn {
		return Group{}, ErrUnexpectedGroup
	}
	if evidence.InstanceLifecyclePolicy == nil || evidence.InstanceLifecyclePolicy.RetentionTriggers == nil ||
		string(evidence.InstanceLifecyclePolicy.RetentionTriggers.TerminateHookAbandon) != "retain" {
		return Group{}, ErrUnexpectedGroup
	}
	if evidence.DesiredCapacity == nil || evidence.MinSize == nil || evidence.MaxSize == nil ||
		*evidence.MinSize < 0 || *evidence.MaxSize <= 0 ||
		*evidence.MinSize > *evidence.DesiredCapacity || *evidence.DesiredCapacity > *evidence.MaxSize ||
		*evidence.MaxSize > MaxManagedCapacity || len(evidence.Instances) > MaxManagedInstances {
		return Group{}, ErrUnexpectedGroup
	}

	group := Group{
		ARN:             aws.ToString(evidence.AutoScalingGroupARN),
		DesiredCapacity: *evidence.DesiredCapacity,
		MinSize:         *evidence.MinSize,
		MaxSize:         *evidence.MaxSize,
		Instances:       make([]Instance, 0, len(evidence.Instances)),
	}
	seen := make(map[string]struct{}, len(evidence.Instances))
	for _, candidate := range evidence.Instances {
		instanceID := aws.ToString(candidate.InstanceId)
		lifecycle := string(candidate.LifecycleState)
		health := aws.ToString(candidate.HealthStatus)
		if !instancePattern.MatchString(instanceID) || !validText(lifecycle, 64) || !validText(health, 64) ||
			candidate.ProtectedFromScaleIn == nil ||
			(!*candidate.ProtectedFromScaleIn && lifecycle != "Terminating:Wait" && lifecycle != "Terminating:Retained") || candidate.LaunchConfigurationName != nil ||
			candidate.LaunchTemplate == nil ||
			aws.ToString(candidate.LaunchTemplate.LaunchTemplateId) != config.LaunchTemplateID ||
			aws.ToString(candidate.LaunchTemplate.Version) != config.LaunchTemplateVersion {
			return Group{}, ErrUnexpectedGroup
		}
		if _, exists := seen[instanceID]; exists {
			return Group{}, ErrUnexpectedGroup
		}
		seen[instanceID] = struct{}{}
		group.Instances = append(group.Instances, Instance{
			ID:                   instanceID,
			Lifecycle:            lifecycle,
			Health:               health,
			ProtectedFromScaleIn: *candidate.ProtectedFromScaleIn,
		})
	}
	return group, nil
}

func exactTerminationHook(output *autoscaling.DescribeLifecycleHooksOutput, config Config) bool {
	if output == nil {
		return false
	}
	terminationHooks := 0
	valid := false
	for _, hook := range output.LifecycleHooks {
		if aws.ToString(hook.LifecycleTransition) != "autoscaling:EC2_INSTANCE_TERMINATING" {
			continue
		}
		terminationHooks++
		valid = aws.ToString(hook.AutoScalingGroupName) == config.GroupName &&
			aws.ToString(hook.LifecycleHookName) == config.TerminationHookName &&
			aws.ToString(hook.DefaultResult) == "ABANDON" && hook.HeartbeatTimeout != nil && *hook.HeartbeatTimeout == 300
	}
	return terminationHooks == 1 && valid
}

func applyLaunchTimes(instances []Instance, output *ec2.DescribeInstancesOutput) error {
	if output == nil || output.NextToken != nil {
		return ErrUnexpectedGroup
	}
	byID := make(map[string]int, len(instances))
	for index := range instances {
		byID[instances[index].ID] = index
	}
	seen := make(map[string]struct{}, len(instances))
	for _, reservation := range output.Reservations {
		for _, evidence := range reservation.Instances {
			instanceID := aws.ToString(evidence.InstanceId)
			index, expected := byID[instanceID]
			if !expected || evidence.LaunchTime == nil || evidence.LaunchTime.IsZero() {
				return ErrUnexpectedGroup
			}
			if _, duplicate := seen[instanceID]; duplicate {
				return ErrUnexpectedGroup
			}
			seen[instanceID] = struct{}{}
			instances[index].LaunchTime = *evidence.LaunchTime
		}
	}
	if len(seen) != len(instances) {
		return ErrUnexpectedGroup
	}
	return nil
}

func exactGroupARN(arn string, config Config) bool {
	parts := strings.SplitN(arn, ":", 8)
	return len(parts) == 8 && parts[0] == "arn" && parts[1] == "aws" &&
		parts[2] == "autoscaling" && parts[3] == config.Region && parts[4] == config.AccountID &&
		parts[5] == "autoScalingGroup" && validText(parts[6], 128) &&
		parts[7] == "autoScalingGroupName/"+config.GroupName
}

func exactOwnershipTag(tags []autotypes.TagDescription, pool string) bool {
	count := 0
	for _, tag := range tags {
		if aws.ToString(tag.Key) == OwnershipTagKey {
			count++
			if aws.ToString(tag.Value) != pool {
				return false
			}
		}
	}
	return count == 1
}

func validText(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}
