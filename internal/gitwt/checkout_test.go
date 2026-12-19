package gitwt

import (
	"slices"
	"testing"
)

func TestCheckoutBranchArgsWorkOnOlderGit(t *testing.T) {
	// older git (seen with 2.43) reads --end-of-options after checkout as a pathspec, so
	// the branch must be passed plainly and option-like names refused.
	args, err := checkoutBranchArgs("main")
	if err != nil || !slices.Equal(args, []string{"checkout", "main"}) {
		t.Fatalf("args = %v, err = %v", args, err)
	}
	for _, bad := range []string{"", "-q", "--orphan=x"} {
		if _, err := checkoutBranchArgs(bad); err == nil {
			t.Fatalf("branch %q was accepted", bad)
		}
	}
}
