package executionprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ampule-project/ampule/internal/domain"
)

var tokenPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+-]{0,127}$`)

// Seal validates a profile and computes its content revision. Callers cannot
// choose the revision independently of the compatibility-sensitive fields.
func Seal(profile domain.ExecutionProfile) (domain.ExecutionProfile, error) {
	profile.Revision = ""
	if err := validateFields(profile); err != nil {
		return domain.ExecutionProfile{}, err
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return domain.ExecutionProfile{}, err
	}
	digest := sha256.Sum256(encoded)
	profile.Revision = "sha256:" + hex.EncodeToString(digest[:])
	return profile, nil
}

func Validate(profile domain.ExecutionProfile) error {
	want, err := Seal(profile)
	if err != nil {
		return err
	}
	if profile.Revision != want.Revision {
		return fmt.Errorf("execution profile revision does not match its contents")
	}
	return nil
}

func Supports(profile domain.ExecutionProfile, harness string) bool {
	_, ok := profile.HarnessVersions[harness]
	return ok
}

func Equal(left, right domain.ExecutionProfile) bool {
	return left.Revision != "" && left.Revision == right.Revision && left.ID == right.ID
}

func validateFields(profile domain.ExecutionProfile) error {
	for label, value := range map[string]string{
		"id": profile.ID, "architecture": profile.Architecture,
		"guest image version":    profile.GuestImageVersion,
		"supervisor version":     profile.SupervisorVersion,
		"guest protocol version": profile.GuestProtocolVersion,
		"workspace format":       profile.WorkspaceFormat,
	} {
		if !tokenPattern.MatchString(value) {
			return fmt.Errorf("invalid execution profile %s", label)
		}
	}
	if !validDigest(profile.GuestImageDigest) {
		return fmt.Errorf("invalid execution profile guest image digest")
	}
	if !validDigest(profile.GuestKernelDigest) {
		return fmt.Errorf("invalid execution profile guest kernel digest")
	}
	if len(profile.HarnessVersions) == 0 || len(profile.HarnessVersions) > 32 {
		return fmt.Errorf("execution profile must advertise between 1 and 32 harnesses")
	}
	names := make([]string, 0, len(profile.HarnessVersions))
	for name, version := range profile.HarnessVersions {
		if !tokenPattern.MatchString(name) || !tokenPattern.MatchString(version) {
			return fmt.Errorf("invalid execution profile harness %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return nil
}

func validDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}
