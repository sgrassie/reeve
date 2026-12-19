package gitwt

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckoutBranchArgsWorkOnOlderGit(t *testing.T) {
	// older git (seen with 2.43) reads --end-of-options after checkout as a pathspec, so
	// the branch must be passed plainly and option-like names refused.
	args, err := checkoutBranchArgs("main")
	if err != nil || !slices.Equal(args, []string{"checkout", "main", "--"}) {
		t.Fatalf("args = %v, err = %v", args, err)
	}
	for _, bad := range []string{"", "-q", "--orphan=x"} {
		if _, err := checkoutBranchArgs(bad); err == nil {
			t.Fatalf("branch %q was accepted", bad)
		}
	}
}

// A file or directory named like the branch must not make the checkout
// ambiguous.
func TestCheckoutIsNotConfusedByAFileNamedLikeTheBranch(t *testing.T) {
	ctx := context.Background()
	dir := initTestRepo(t)
	if _, err := runGit(ctx, dir, nil, "checkout", "-q", "-b", "other"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, nil, "add", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, gitAuthorEnv(), "commit", "-q", "-m", "file named main"); err != nil {
		t.Fatal(err)
	}
	args, err := checkoutBranchArgs("main")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := runGit(ctx, dir, nil, args...); err != nil {
		t.Fatalf("checkout: %v (%s)", err, out)
	}
	head, _ := runGit(ctx, dir, nil, "symbolic-ref", "--short", "HEAD")
	if strings.TrimSpace(head) != "main" {
		t.Fatalf("HEAD = %q", head)
	}
}
