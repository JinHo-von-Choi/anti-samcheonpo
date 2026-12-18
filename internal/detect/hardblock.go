package detect

import (
	"slices"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/policy"
)

const RuleImpact = policy.RuleUnapprovedEffect

// HardBlockRules includes user boundaries and protections whose violation
// has already happened by the time a post-tool warning can be delivered.
var HardBlockRules = []string{
	RuleImpact,
	"s5.error_hiding",
	"s5.test_weakening",
	"s3.out_of_scope",
	"s2.oscillation",
}

// IsHardBlock uses the same list as policy inspection and documentation.
func IsHardBlock(rule string) bool {
	return slices.Contains(HardBlockRules, rule)
}
