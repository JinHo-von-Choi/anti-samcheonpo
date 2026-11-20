package live

import (
	"context"
	"os/exec"
	"sync"
	"time"
)

// TrackedLookup answers whether the project's tracked files carry a string,
// with git grep in the project folder. An answer is kept for the session; a
// folder that is not a repository, or a search that fails or runs too
// long, counts as not carried, so the detail is still shown.
func TrackedLookup(root string) func(string) bool {
	var mu sync.Mutex
	seen := map[string]bool{}
	return func(s string) bool {
		if root == "" || s == "" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if v, ok := seen[s]; ok {
			return v
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "grep", "-q", "-F", "-I", "-e", s, "--")
		cmd.Dir = root
		found := cmd.Run() == nil
		seen[s] = found
		return found
	}
}
