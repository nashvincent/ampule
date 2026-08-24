package nodeauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
)

var (
	awsAccountPattern   = regexp.MustCompile(`^[0-9]{12}$`)
	awsRegionPattern    = regexp.MustCompile(`^[a-z]{2}(?:-gov)?-[a-z]+-[0-9]+$`)
	awsInstancePattern  = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
	awsAMIPattern       = regexp.MustCompile(`^ami-[0-9a-f]{8,17}$`)
	awsLTIDPattern      = regexp.MustCompile(`^lt-[0-9a-f]{8,17}$`)
	awsLTVersionPattern = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
)

// AWSFleetPolicy is server-owned admission policy. Requested node fields are
// consistency assertions only; this policy and live AWS state are authority.
type AWSFleetPolicy struct {
	Pool                  string   `json:"pool"`
	Partition             string   `json:"partition"`
	AccountID             string   `json:"account_id"`
	Region                string   `json:"region"`
	STSEndpoint           string   `json:"sts_endpoint"`
	AutoScalingGroup      string   `json:"auto_scaling_group"`
	AllowedAMIIDs         []string `json:"allowed_ami_ids"`
	LaunchTemplateID      string   `json:"launch_template_id,omitempty"`
	LaunchTemplateVersion string   `json:"launch_template_version,omitempty"`
	TerminationHookName   string   `json:"termination_hook_name,omitempty"`
}

type awsFleetCatalogDocument struct {
	Revision string           `json:"revision"`
	Pools    []AWSFleetPolicy `json:"pools"`
}

type AWSFleetCatalog struct {
	revision string
	byPool   map[string]AWSFleetPolicy
}

func LoadAWSFleetCatalog(path string) (*AWSFleetCatalog, error) {
	if path == "" {
		return nil, errors.New("AWS fleet catalog path is required")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read AWS fleet catalog: %w", err)
	}
	if len(contents) > 1<<20 {
		return nil, errors.New("AWS fleet catalog exceeds 1 MiB")
	}
	var document awsFleetCatalogDocument
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decode AWS fleet catalog: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("AWS fleet catalog must contain exactly one JSON value")
	}
	if strings.TrimSpace(document.Revision) == "" || len(document.Revision) > 128 || strings.ContainsAny(document.Revision, "\r\n\x00") {
		return nil, errors.New("AWS fleet catalog revision is required")
	}
	catalog := &AWSFleetCatalog{revision: document.Revision, byPool: make(map[string]AWSFleetPolicy, len(document.Pools))}
	identities := make(map[string]string, len(document.Pools))
	for _, policy := range document.Pools {
		if err := validateAWSFleetPolicy(policy); err != nil {
			return nil, err
		}
		if _, exists := catalog.byPool[policy.Pool]; exists {
			return nil, fmt.Errorf("AWS fleet catalog contains duplicate pool %q", policy.Pool)
		}
		identity := strings.Join([]string{policy.Partition, policy.AccountID, policy.Region, policy.AutoScalingGroup}, "/")
		if existing, exists := identities[identity]; exists {
			return nil, fmt.Errorf("AWS fleet %q maps ambiguously to pools %q and %q", identity, existing, policy.Pool)
		}
		identities[identity] = policy.Pool
		policy.AllowedAMIIDs = append([]string(nil), policy.AllowedAMIIDs...)
		sort.Strings(policy.AllowedAMIIDs)
		catalog.byPool[policy.Pool] = policy
	}
	if len(catalog.byPool) == 0 {
		return nil, errors.New("AWS fleet catalog requires at least one pool")
	}
	return catalog, nil
}

func validateAWSFleetPolicy(policy AWSFleetPolicy) error {
	if strings.TrimSpace(policy.Pool) == "" || len(policy.Pool) > 128 || strings.ContainsAny(policy.Pool, "\r\n\x00") {
		return errors.New("AWS fleet policy contains an invalid pool")
	}
	if policy.Partition != "aws" {
		return fmt.Errorf("AWS fleet pool %q currently supports only partition aws", policy.Pool)
	}
	if !awsAccountPattern.MatchString(policy.AccountID) || !awsRegionPattern.MatchString(policy.Region) {
		return fmt.Errorf("AWS fleet pool %q contains an invalid account or region", policy.Pool)
	}
	wantEndpoint := "https://sts." + policy.Region + ".amazonaws.com"
	if policy.STSEndpoint != wantEndpoint {
		return fmt.Errorf("AWS fleet pool %q must pin STS endpoint %q", policy.Pool, wantEndpoint)
	}
	if strings.TrimSpace(policy.AutoScalingGroup) == "" || len(policy.AutoScalingGroup) > 255 || strings.ContainsAny(policy.AutoScalingGroup, "\r\n\x00") {
		return fmt.Errorf("AWS fleet pool %q contains an invalid Auto Scaling Group", policy.Pool)
	}
	if len(policy.AllowedAMIIDs) == 0 || len(policy.AllowedAMIIDs) > 32 {
		return fmt.Errorf("AWS fleet pool %q requires between one and 32 allowed AMIs", policy.Pool)
	}
	seen := make(map[string]struct{}, len(policy.AllowedAMIIDs))
	for _, ami := range policy.AllowedAMIIDs {
		if !awsAMIPattern.MatchString(ami) {
			return fmt.Errorf("AWS fleet pool %q contains invalid AMI %q", policy.Pool, ami)
		}
		if _, exists := seen[ami]; exists {
			return fmt.Errorf("AWS fleet pool %q contains duplicate AMI %q", policy.Pool, ami)
		}
		seen[ami] = struct{}{}
	}
	if (policy.LaunchTemplateID == "") != (policy.LaunchTemplateVersion == "") {
		return fmt.Errorf("AWS fleet pool %q must configure launch template ID and version together", policy.Pool)
	}
	if policy.LaunchTemplateID != "" && (!awsLTIDPattern.MatchString(policy.LaunchTemplateID) ||
		!awsLTVersionPattern.MatchString(policy.LaunchTemplateVersion)) {
		return fmt.Errorf("AWS fleet pool %q must pin an immutable launch template ID and numeric version", policy.Pool)
	}
	if strings.TrimSpace(policy.TerminationHookName) == "" || len(policy.TerminationHookName) > 255 || strings.ContainsAny(policy.TerminationHookName, "\r\n\x00") {
		return fmt.Errorf("AWS fleet pool %q requires a termination lifecycle hook name", policy.Pool)
	}
	return nil
}

func (c *AWSFleetCatalog) Policy(pool string) (AWSFleetPolicy, bool) {
	if c == nil {
		return AWSFleetPolicy{}, false
	}
	policy, ok := c.byPool[pool]
	policy.AllowedAMIIDs = append([]string(nil), policy.AllowedAMIIDs...)
	return policy, ok
}

func (c *AWSFleetCatalog) Revision() string {
	if c == nil {
		return ""
	}
	return c.revision
}

type AWSInstanceEvidence struct {
	InstanceID            string
	AMI                   string
	State                 string
	AutoScalingGroup      string
	AutoScalingLifecycle  string
	AutoScalingHealth     string
	LaunchTemplateID      string
	LaunchTemplateVersion string
}

type AWSFleetInspector interface {
	Inspect(context.Context, AWSFleetPolicy, string) (AWSInstanceEvidence, error)
}

func authorizeAWSInstance(policy AWSFleetPolicy, caller AWSCallerIdentity, evidence AWSInstanceEvidence) (Identity, string, error) {
	if caller.Partition != policy.Partition || caller.AccountID != policy.AccountID || caller.InstanceID != evidence.InstanceID {
		return Identity{}, "", ErrEnrollmentRejected
	}
	if evidence.State != "running" || evidence.AutoScalingGroup != policy.AutoScalingGroup ||
		!acceptedEnrollmentLifecycle(evidence.AutoScalingLifecycle) ||
		(evidence.AutoScalingLifecycle == "InService" && !strings.EqualFold(evidence.AutoScalingHealth, "HEALTHY")) ||
		strings.TrimSpace(evidence.AutoScalingHealth) == "" {
		return Identity{}, "", ErrEnrollmentRejected
	}
	if _, ok := sort.Find(len(policy.AllowedAMIIDs), func(i int) int { return strings.Compare(policy.AllowedAMIIDs[i], evidence.AMI) }); !ok {
		return Identity{}, "", ErrEnrollmentRejected
	}
	if policy.LaunchTemplateID != "" && (evidence.LaunchTemplateID != policy.LaunchTemplateID ||
		evidence.LaunchTemplateVersion != policy.LaunchTemplateVersion) {
		return Identity{}, "", ErrEnrollmentRejected
	}
	nodeID := strings.Join([]string{"aws", caller.Partition, caller.AccountID, policy.Region, caller.InstanceID}, "/")
	return Identity{NodeID: nodeID, Pool: policy.Pool}, evidence.AutoScalingLifecycle, nil
}

func acceptedEnrollmentLifecycle(value string) bool {
	return value == "InService" || value == "Terminating:Wait" || value == "Terminating:Retained"
}
