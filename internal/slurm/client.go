package slurm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Runner executes external Slurm commands. It is the single seam used for
// mocking Slurm in unit tests.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)
	LookPath(file string) (string, error)
}

// ExecRunner runs real Slurm commands via os/exec.
type ExecRunner struct {
	Debug  bool
	LogOut io.Writer
}

func (r *ExecRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (r *ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	if r.Debug && r.LogOut != nil {
		fmt.Fprintf(r.LogOut, "DEBUG: exec %s %s\n", name, strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Client wraps Slurm CLI binaries with explicit argument slices and zero shell interpolation.
type Client struct {
	Runner   Runner
	Sacctmgr string
	Sshare   string
	Scontrol string
	Sinfo    string
	Sreport  string
	Sacct    string
	Sbatch   string
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// NewClient creates a Client backed by ExecRunner and environment binary overrides.
func NewClient(debug bool, logOut io.Writer) *Client {
	return &Client{
		Runner:   &ExecRunner{Debug: debug, LogOut: logOut},
		Sacctmgr: envOr("SACCTMGR_BIN", "sacctmgr"),
		Sshare:   envOr("SSHARE_BIN", "sshare"),
		Scontrol: envOr("SCONTROL_BIN", "scontrol"),
		Sinfo:    envOr("SINFO_BIN", "sinfo"),
		Sreport:  envOr("SREPORT_BIN", "sreport"),
		Sacct:    envOr("SACCT_BIN", "sacct"),
		Sbatch:   envOr("SBATCH_BIN", "sbatch"),
	}
}

func (c *Client) RunSacctmgr(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sacctmgr, args...)
}

func (c *Client) RunSshare(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sshare, args...)
}

func (c *Client) RunScontrol(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Scontrol, args...)
}

func (c *Client) RunSinfo(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sinfo, args...)
}

func (c *Client) RunSreport(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sreport, args...)
}

func (c *Client) RunSacct(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sacct, args...)
}

func (c *Client) RunSbatch(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return c.Runner.Run(ctx, c.Sbatch, args...)
}

func (c *Client) RequireBinary(bin, reason string) error {
	if _, err := c.Runner.LookPath(bin); err != nil {
		if reason != "" {
			return fmt.Errorf("unable to find %s; %s", bin, reason)
		}
		return fmt.Errorf("unable to find %s. Is slurm installed?", bin)
	}
	return nil
}
