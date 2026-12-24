package playbook

import (
	"errors"
	"fmt"
)

// StatusStable is the only playbook status that may be run.
const StatusStable = "stable"

// ErrBuiltinReadOnly is returned when an update targets a built-in playbook.
var ErrBuiltinReadOnly = errors.New("built-in playbooks are read-only")

// ErrPlaybookNotFound is returned when an update targets a missing playbook.
var ErrPlaybookNotFound = errors.New("playbook not found")

// ValidTier reports whether tier is one of the four known safety tiers.
// The comparison is exact: "Diagnostic" or "" are not valid.
func ValidTier(tier string) bool {
	switch tier {
	case TierDiagnostic, TierRemediate, TierDangerous, TierExternal:
		return true
	}
	return false
}

// ValidateSteps checks every step of a playbook before it is stored or run.
// An unknown safety tier is refused, because the execution gates are chosen
// by tier and an unrecognised value would match none of them.
func ValidateSteps(steps []Step) error {
	seen := make(map[int]bool, len(steps))
	for _, step := range steps {
		if step.StepOrder <= 0 {
			return fmt.Errorf("step %q: step_order must be a positive number", step.Name)
		}
		if seen[step.StepOrder] {
			return fmt.Errorf("step_order %d is used more than once", step.StepOrder)
		}
		seen[step.StepOrder] = true
		if !ValidTier(step.SafetyTier) {
			return fmt.Errorf("step %d: safety_tier %q is not one of diagnostic, remediate, dangerous, external",
				step.StepOrder, step.SafetyTier)
		}
	}
	return nil
}
