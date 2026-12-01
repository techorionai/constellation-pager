package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/techorionai/constellation-platform-go/secrets"
)

// U11 (plan 003): the arguments of rewrap-secrets. A valid call exits 0 and prints
// the counts only. A batch size out of range or an argument without a flag gives 2.
// A failed record gives 1.
func TestU11_RewrapSecrets(t *testing.T) {
	var gotBatch int
	ok := func(_ context.Context, n int) (secrets.RewrapResult, error) {
		gotBatch = n
		return secrets.RewrapResult{Rewrapped: 3}, nil
	}
	var stdout, stderr bytes.Buffer
	if got := runRewrapSecrets([]string{"--batch-size", "50"}, &stdout, &stderr, ok); got != 0 || gotBatch != 50 {
		t.Fatalf("exit code = %d, batch = %d, stderr = %s", got, gotBatch, stderr.String())
	}
	if out := stdout.String(); out != "rewrapped=3 conflicts=0 failed=0\n" || strings.Contains(out+stderr.String(), "whsec_") {
		t.Fatalf("stdout = %q", out)
	}
	for _, args := range [][]string{{"--batch-size", "0"}, {"--batch-size", "1001"}, {"extra"}, {"--nope"}} {
		stdout.Reset()
		stderr.Reset()
		if got := runRewrapSecrets(args, &stdout, &stderr, ok); got != 2 {
			t.Errorf("%v: exit code = %d, want 2", args, got)
		}
	}
	failed := func(context.Context, int) (secrets.RewrapResult, error) { return secrets.RewrapResult{Failed: 1}, nil }
	if got := runRewrapSecrets(nil, &stdout, &stderr, failed); got != 1 {
		t.Errorf("failed record: exit code = %d, want 1", got)
	}
	broken := func(context.Context, int) (secrets.RewrapResult, error) {
		return secrets.RewrapResult{}, errors.New("no database")
	}
	if got := runRewrapSecrets(nil, &stdout, &stderr, broken); got != 1 {
		t.Errorf("error: exit code = %d, want 1", got)
	}
}
