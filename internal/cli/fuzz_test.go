package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jcftang/slurm-bank/internal/bank"
	"github.com/jcftang/slurm-bank/internal/slurm"
)

func newFuzzService() *bank.Service {
	fake := slurm.NewFakeSlurm()
	fake.LocalClusterName = "c1"
	return &bank.Service{
		Backend: fake,
		Locker:  bank.NewMemoryLocker(),
		Audit:   bank.NewMemoryAuditLedger(),
		Clock:   bank.NewFixedClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)),
		Host:    bank.NewStaticHostInfo("fuzz", "fuzz", "fuzzhost"),
	}
}

func FuzzCLIDispatch(f *testing.F) {
	f.Add("deposit -c c1 -a a1 -t 1")
	f.Add("deduct -c c1 -a -evil -t 0")
	f.Add("balance statement -c c1 -a a1 -U -A")
	f.Add("time calc -t 4-00:00:00")
	f.Add("time estimate -N 2 -n 4 -t 1")
	f.Add("project useradd -c c1 -a a1 -u u1 --nosetdefault")
	f.Add("refund job -j -5")
	f.Add("-d version")
	f.Add("--help")
	f.Fuzz(func(t *testing.T, raw string) {
		args := strings.Fields(raw)
		var out, errOut bytes.Buffer
		svc := newFuzzService()
		_ = MainWithService(context.Background(), args, svc, &out, &errOut)
	})
}
