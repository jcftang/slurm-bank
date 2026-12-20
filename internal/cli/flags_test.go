package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestFlagSetStringAndIntForms(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		args     []string
		wantAcct string
		wantTime int64
		wantArgs []string
	}{
		{
			name:     "long space",
			args:     []string{"--account", "proj-a", "--time", "42"},
			wantAcct: "proj-a",
			wantTime: 42,
		},
		{
			name:     "long equals",
			args:     []string{"--account=proj-b", "--time=10"},
			wantAcct: "proj-b",
			wantTime: 10,
		},
		{
			name:     "short space",
			args:     []string{"-a", "proj-c", "-t", "5"},
			wantAcct: "proj-c",
			wantTime: 5,
		},
		{
			name:     "short attached",
			args:     []string{"-aproj-d", "-t7"},
			wantAcct: "proj-d",
			wantTime: 7,
		},
		{
			name:     "short equals",
			args:     []string{"-a=proj-e", "-t=9"},
			wantAcct: "proj-e",
			wantTime: 9,
		},
		{
			name:     "empty string value",
			args:     []string{"-a", "", "-t", "0"},
			wantAcct: "",
			wantTime: 0,
		},
		{
			name:     "negative int and leading-dash value",
			args:     []string{"-a", "-evil", "-t", "-3"},
			wantAcct: "-evil",
			wantTime: -3,
		},
		{
			name:     "positional args and bare dash",
			args:     []string{"pos1", "-a", "proj-f", "-", "pos2"},
			wantAcct: "proj-f",
			wantTime: 0,
			wantArgs: []string{"pos1", "-", "pos2"},
		},
		{
			name:     "double-dash terminator preserves flag-like positionals",
			args:     []string{"-a", "proj-g", "--", "-t", "99", "--unknown"},
			wantAcct: "proj-g",
			wantTime: 0,
			wantArgs: []string{"-t", "99", "--unknown"},
		},
		{
			name:     "long-only flag",
			args:     []string{"--reason", "quarterly grant"},
			wantAcct: "default",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFlagSet("sbank test")
			acct := fs.String("account", 'a', "default", "specify an account")
			timeVal := fs.Int("time", 't', 0, "specify time")
			reason := fs.String("reason", 0, "", "optional reason")

			var errOut bytes.Buffer
			if err := fs.parse(tc.args, false, &errOut); err != nil {
				t.Fatalf("parse(%v) unexpected error: %v", tc.args, err)
			}
			if *acct != tc.wantAcct {
				t.Errorf("account = %q, want %q", *acct, tc.wantAcct)
			}
			if *timeVal != tc.wantTime {
				t.Errorf("time = %d, want %d", *timeVal, tc.wantTime)
			}
			if tc.name == "long-only flag" && *reason != "quarterly grant" {
				t.Errorf("reason = %q, want %q", *reason, "quarterly grant")
			}
			if len(fs.args) != len(tc.wantArgs) {
				t.Fatalf("args = %v, want %v", fs.args, tc.wantArgs)
			}
			for i := range tc.wantArgs {
				if fs.args[i] != tc.wantArgs[i] {
					t.Errorf("args[%d] = %q, want %q", i, fs.args[i], tc.wantArgs[i])
				}
			}
			if errOut.Len() != 0 {
				t.Errorf("unexpected stderr: %q", errOut.String())
			}
		})
	}
}

func TestFlagSetBoolSemantics(t *testing.T) {
	t.Parallel()

	t.Run("bundled short bools toggle from false default", func(t *testing.T) {
		t.Parallel()
		fs := newFlagSet("sbank balance statement")
		all := fs.Bool("all", 'A', false, "all accounts")
		userOnly := fs.Bool("useronly", 'U', false, "current user only")

		var errOut bytes.Buffer
		if err := fs.parse([]string{"-AU"}, false, &errOut); err != nil {
			t.Fatalf("parse(-AU) error: %v", err)
		}
		if !*all || !*userOnly {
			t.Fatalf("got all=%v userOnly=%v, want true, true", *all, *userOnly)
		}
	})

	t.Run("bundled bool before string flag consumes remainder", func(t *testing.T) {
		t.Parallel()
		fs := newFlagSet("sbank test")
		all := fs.Bool("all", 'A', false, "all accounts")
		acct := fs.String("account", 'a', "", "account")

		var errOut bytes.Buffer
		if err := fs.parse([]string{"-Aaproj"}, false, &errOut); err != nil {
			t.Fatalf("parse(-Aaproj) error: %v", err)
		}
		if !*all || *acct != "proj" {
			t.Fatalf("got all=%v acct=%q, want true, %q", *all, *acct, "proj")
		}
	})

	t.Run("defBool true toggles to false like project useradd -s", func(t *testing.T) {
		t.Parallel()
		fs := newFlagSet("sbank project useradd")
		setDefault := fs.Bool("setdefault", 's', true, "toggle setting DefaultAccount")

		var errOut bytes.Buffer
		if err := fs.parse([]string{"-s"}, false, &errOut); err != nil {
			t.Fatalf("parse(-s) error: %v", err)
		}
		if *setDefault {
			t.Fatalf("got setDefault=true after -s, want false")
		}

		// Passing twice still yields !defBool (shFlags behavior).
		fs2 := newFlagSet("sbank project useradd")
		setDefault2 := fs2.Bool("setdefault", 's', true, "toggle setting DefaultAccount")
		if err := fs2.parse([]string{"-s", "--setdefault"}, false, &errOut); err != nil {
			t.Fatalf("parse(-s --setdefault) error: %v", err)
		}
		if *setDefault2 {
			t.Fatalf("got setDefault2=true after -s --setdefault, want false")
		}
	})

	t.Run("long no-prefix negates bool flag", func(t *testing.T) {
		t.Parallel()
		fs := newFlagSet("sbank project useradd")
		setDefault := fs.Bool("setdefault", 's', true, "toggle setting DefaultAccount")

		var errOut bytes.Buffer
		if err := fs.parse([]string{"--nosetdefault"}, false, &errOut); err != nil {
			t.Fatalf("parse(--nosetdefault) error: %v", err)
		}
		if *setDefault {
			t.Fatalf("got setDefault=true after --nosetdefault, want false")
		}
	})

	t.Run("long bool explicit values", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			arg  string
			want bool
		}{
			{"--setdefault=true", true},
			{"--setdefault=false", false},
			{"--setdefault=1", true},
			{"--setdefault=0", false},
		} {
			fs := newFlagSet("sbank project useradd")
			setDefault := fs.Bool("setdefault", 's', true, "toggle setting DefaultAccount")
			var errOut bytes.Buffer
			if err := fs.parse([]string{tc.arg}, false, &errOut); err != nil {
				t.Fatalf("parse(%s) error: %v", tc.arg, err)
			}
			if *setDefault != tc.want {
				t.Errorf("%s: got %v, want %v", tc.arg, *setDefault, tc.want)
			}
		}
	})

	t.Run("long no-prefix on non-bool flag is unknown", func(t *testing.T) {
		t.Parallel()
		fs := newFlagSet("sbank test")
		_ = fs.String("account", 'a', "", "account")

		var errOut bytes.Buffer
		err := fs.parse([]string{"--noaccount"}, false, &errOut)
		if err == nil || !strings.Contains(err.Error(), "unknown option: --noaccount") {
			t.Fatalf("got err=%v, want unknown option: --noaccount", err)
		}
	})
}

func TestFlagSetStopAtFirstNonFlag(t *testing.T) {
	t.Parallel()

	fs := newFlagSet("sbank")
	debug := fs.Bool("debug", 'd', false, "enable debug mode")

	var errOut bytes.Buffer
	args := []string{"-d", "deposit", "-a", "proj-a", "--unknown"}
	if err := fs.parse(args, true, &errOut); err != nil {
		t.Fatalf("parse unexpected error: %v", err)
	}
	if !*debug {
		t.Errorf("debug = false, want true")
	}
	wantRest := []string{"deposit", "-a", "proj-a", "--unknown"}
	if len(fs.args) != len(wantRest) {
		t.Fatalf("rest = %v, want %v", fs.args, wantRest)
	}
	for i := range wantRest {
		if fs.args[i] != wantRest[i] {
			t.Errorf("rest[%d] = %q, want %q", i, fs.args[i], wantRest[i])
		}
	}
}

func TestFlagSetHelpAndPrintHelp(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"-h", "--help", "-Ah"} {
		arg := arg
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			fs := newFlagSet("sbank sample")
			_ = fs.Bool("all", 'A', false, "show all")
			_ = fs.String("cluster", 'c', "", "specify a cluster")
			_ = fs.String("reason", 0, "", "optional reason")

			var errOut bytes.Buffer
			err := fs.parse([]string{arg}, false, &errOut)
			if !errors.Is(err, errHelp) {
				t.Fatalf("parse(%s) err = %v, want errHelp", arg, err)
			}
			got := errOut.String()
			for _, want := range []string{
				"USAGE: sbank sample [flags] args",
				"-A,--all:  show all",
				"-c,--cluster:  specify a cluster",
				"--reason:  optional reason",
				"-h,--help:  show this help",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("help output missing %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestFlagSetErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "unknown long option",
			args:    []string{"--bogus"},
			wantErr: "unknown option: --bogus",
		},
		{
			name:    "unknown short option",
			args:    []string{"-z"},
			wantErr: "unknown option: -z",
		},
		{
			name:    "missing long string arg",
			args:    []string{"--cluster"},
			wantErr: "option --cluster requires an argument",
		},
		{
			name:    "missing short string arg",
			args:    []string{"-c"},
			wantErr: "option -c requires an argument",
		},
		{
			name:    "missing long int arg",
			args:    []string{"--time"},
			wantErr: "option --time requires an argument",
		},
		{
			name:    "invalid int value",
			args:    []string{"--time=abc"},
			wantErr: "invalid integer value for --time: abc",
		},
		{
			name:    "invalid short int value",
			args:    []string{"-t", "1.5"},
			wantErr: "invalid integer value for --time: 1.5",
		},
		{
			name:    "invalid bool value",
			args:    []string{"--flag=maybe"},
			wantErr: "invalid boolean value for --flag: maybe",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFlagSet("sbank test")
			_ = fs.String("cluster", 'c', "", "cluster")
			_ = fs.Int("time", 't', 0, "time")
			_ = fs.Bool("flag", 'f', false, "flag")

			var errOut bytes.Buffer
			err := fs.parse(tc.args, false, &errOut)
			if err == nil {
				t.Fatalf("parse(%v) succeeded, want error containing %q", tc.args, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parse(%v) err = %q, want substring %q", tc.args, err.Error(), tc.wantErr)
			}
		})
	}
}
