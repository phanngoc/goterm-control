package main

import "testing"

func TestParsePR(t *testing.T) {
	for _, tc := range []struct {
		pr, repo, origin string
		want             string
		n                int
		bad              bool
	}{
		{pr: "420", origin: "o/r", want: "o/r", n: 420},
		{pr: "#420", repo: "x/y", origin: "o/r", want: "x/y", n: 420},
		{pr: "https://github.com/a/b/pull/7", origin: "o/r", want: "a/b", n: 7},
		{pr: "https://github.com/a/b/pull/7/files", want: "a/b", n: 7},
		{pr: "https://github.com/a/b/pull/7", repo: "o/r", bad: true},
		{pr: "https://gitlab.com/a/b/pull/7", bad: true},
		{pr: "420", bad: true},
		{pr: "feat/x", origin: "o/r", bad: true},
		{pr: "0", origin: "o/r", bad: true},
		{pr: "", origin: "o/r", bad: true},
	} {
		repo, n, err := parsePR(tc.pr, tc.repo, tc.origin)
		if (err != nil) != tc.bad || (!tc.bad && (repo != tc.want || n != tc.n)) {
			t.Errorf("parsePR(%q, %q, %q) = %q, %d, %v", tc.pr, tc.repo, tc.origin, repo, n, err)
		}
	}
}

// The watcher merges with the operator's GitHub login.
func TestCIIsNotOfferedToASandboxedTurn(t *testing.T) {
	if remoteCommands["ci"] != nil {
		t.Error("`bomclaw ci` is offered to customers' turns")
	}
}
