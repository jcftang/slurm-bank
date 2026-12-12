package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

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
		svc := newTestService()
		_ = MainWithService(context.Background(), args, svc, &out, &errOut)
	})
}
