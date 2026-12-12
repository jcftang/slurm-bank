package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jcftang/slurm-bank/internal/bank"
	"github.com/jcftang/slurm-bank/internal/slurm"
)

type stubRunner struct{}

func (stubRunner) LookPath(file string) (string, error) { return "/usr/bin/" + file, nil }
func (stubRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	return nil, nil, nil
}

func newTestService() *bank.Service {
	return &bank.Service{
		Slurm: &slurm.Client{
			Runner:   stubRunner{},
			Sacctmgr: "sacctmgr",
			Sshare:   "sshare",
			Scontrol: "scontrol",
			Sinfo:    "sinfo",
			Sreport:  "sreport",
			Sacct:    "sacct",
			Sbatch:   "sbatch",
		},
	}
}

func TestCLIDispatchAndFlags(t *testing.T) {
	svc := newTestService()
	var out, errOut bytes.Buffer

	if rc := MainWithService(context.Background(), nil, svc, &out, &errOut); rc != 1 {
		t.Fatalf("empty args rc = %d, want 1", rc)
	}
	if !strings.Contains(out.String(), "Available commands are:") {
		t.Fatalf("missing top usage")
	}

	out.Reset()
	errOut.Reset()
	if rc := MainWithService(context.Background(), []string{"version"}, svc, &out, &errOut); rc != 0 {
		t.Fatalf("version rc = %d, want 0", rc)
	}
	if strings.TrimSpace(out.String()) != Version {
		t.Fatalf("version = %q, want %q", out.String(), Version)
	}

	out.Reset()
	errOut.Reset()
	if rc := MainWithService(context.Background(), []string{"time", "estimate", "-h"}, svc, &out, &errOut); rc != 0 {
		t.Fatalf("time estimate -h rc = %d, want 0", rc)
	}
	if !strings.Contains(errOut.String(), "USAGE: sbank time estimate") {
		t.Fatalf("expected USAGE in stderr, got %q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if rc := MainWithService(context.Background(), []string{"deposit", "-c", "cluster-a", "-a", "-evil", "-t", "1"}, svc, &out, &errOut); rc != 1 {
		t.Fatalf("leading-dash account rc = %d, want 1", rc)
	}
	if !strings.Contains(errOut.String(), "must not start with '-'") {
		t.Fatalf("expected leading-dash error, got %q", errOut.String())
	}

	// Verify help output for new and updated subcommands
	for _, args := range [][]string{
		{"transfer", "help"},
		{"audit", "help"},
		{"project", "help"},
		{"user", "help"},
		{"cluster", "help"},
		{"balance", "help"},
		{"refund", "help"},
	} {
		out.Reset()
		errOut.Reset()
		if rc := MainWithService(context.Background(), args, svc, &out, &errOut); rc != 0 {
			t.Fatalf("%v rc = %d, want 0", args, rc)
		}
		if out.Len() == 0 {
			t.Fatalf("%v produced empty help output", args)
		}
	}
}
