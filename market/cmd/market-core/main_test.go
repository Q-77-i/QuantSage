package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run([]string{"version"}, &out, &errBuf); code != 0 {
		t.Fatalf("version exit code = %d, want 0", code)
	}
	if got := strings.TrimSpace(out.String()); got != "market-core "+version {
		t.Fatalf("version output = %q", got)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", errBuf.String())
	}
}

func TestRunRoleSkeleton(t *testing.T) {
	for _, role := range []string{"ai", "surveillance"} {
		var out, errBuf bytes.Buffer
		if code := run([]string{role}, &out, &errBuf); code != 0 {
			t.Fatalf("role %s exit code = %d, want 0", role, code)
		}
		if !strings.Contains(out.String(), "skeleton only") {
			t.Fatalf("role %s output = %q", role, out.String())
		}
	}
}

func TestRunProcessRolesRequireEnv(t *testing.T) {
	t.Setenv("MARKET_DATABASE_URL", "")
	t.Setenv("JWT_SECRET", "")
	for _, role := range []string{"api", "engine", "settler", "controller", "reconciler"} {
		var out, errBuf bytes.Buffer
		if code := run([]string{role}, &out, &errBuf); code != 2 {
			t.Fatalf("role %s without env exit code = %d, want 2", role, code)
		}
		if !strings.Contains(errBuf.String(), "MARKET_DATABASE_URL is required") {
			t.Fatalf("role %s stderr = %q", role, errBuf.String())
		}
	}
}

func TestRunUnknownAndMissing(t *testing.T) {
	for _, args := range [][]string{{}, {"nope"}} {
		var out, errBuf bytes.Buffer
		if code := run(args, &out, &errBuf); code != 2 {
			t.Fatalf("args %v exit code = %d, want 2", args, code)
		}
		if errBuf.Len() == 0 {
			t.Fatalf("args %v expected usage on stderr", args)
		}
	}
}
