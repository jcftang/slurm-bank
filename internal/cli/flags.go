package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

var errHelp = errors.New("help requested")

type flagKind int

const (
	kindString flagKind = iota
	kindInt
	kindBool
)

type flagDef struct {
	long    string
	short   byte
	kind    flagKind
	desc    string
	strPtr  *string
	intPtr  *int64
	boolPtr *bool
	defBool bool
}

type flagSet struct {
	parent  string
	defs    []*flagDef
	byLong  map[string]*flagDef
	byShort map[byte]*flagDef
	args    []string
}

func newFlagSet(parent string) *flagSet {
	return &flagSet{
		parent:  parent,
		byLong:  make(map[string]*flagDef),
		byShort: make(map[byte]*flagDef),
	}
}

func (fs *flagSet) String(long string, short byte, def, desc string) *string {
	v := def
	d := &flagDef{long: long, short: short, kind: kindString, desc: desc, strPtr: &v}
	fs.add(d)
	return &v
}

func (fs *flagSet) Int(long string, short byte, def int64, desc string) *int64 {
	v := def
	d := &flagDef{long: long, short: short, kind: kindInt, desc: desc, intPtr: &v}
	fs.add(d)
	return &v
}

func (fs *flagSet) Bool(long string, short byte, def bool, desc string) *bool {
	v := def
	d := &flagDef{long: long, short: short, kind: kindBool, desc: desc, boolPtr: &v, defBool: def}
	fs.add(d)
	return &v
}

func (fs *flagSet) add(d *flagDef) {
	fs.defs = append(fs.defs, d)
	if d.long != "" {
		fs.byLong[d.long] = d
	}
	if d.short != 0 {
		fs.byShort[d.short] = d
	}
}

func (fs *flagSet) printHelp(w io.Writer) {
	fmt.Fprintf(w, "USAGE: %s [flags] args\nflags:\n", fs.parent)
	for _, d := range fs.defs {
		if d.short != 0 {
			fmt.Fprintf(w, "  -%c,--%s:  %s\n", d.short, d.long, d.desc)
		} else {
			fmt.Fprintf(w, "  --%s:  %s\n", d.long, d.desc)
		}
	}
	fmt.Fprintf(w, "  -h,--help:  show this help\n")
}

// parse parses flags. If stopAtFirstNonFlag is true (POSIXLY_CORRECT mode for
// top-level sbank), parsing stops at the first non-flag argument.
func (fs *flagSet) parse(args []string, stopAtFirstNonFlag bool, errOut io.Writer) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			fs.args = append(fs.args, args[i+1:]...)
			return nil
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			if stopAtFirstNonFlag {
				fs.args = append(fs.args, args[i:]...)
				return nil
			}
			fs.args = append(fs.args, arg)
			continue
		}

		if strings.HasPrefix(arg, "--") {
			name := arg[2:]
			val := ""
			hasVal := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				val = name[eq+1:]
				name = name[:eq]
				hasVal = true
			}
			if name == "help" {
				fs.printHelp(errOut)
				return errHelp
			}
			// Support shFlags --no<boolflag> negation
			if !hasVal && strings.HasPrefix(name, "no") {
				if d, ok := fs.byLong[name[2:]]; ok && d.kind == kindBool {
					*d.boolPtr = false
					continue
				}
			}
			d, ok := fs.byLong[name]
			if !ok {
				return fmt.Errorf("unknown option: --%s", name)
			}
			if d.kind == kindBool {
				if hasVal {
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("invalid boolean value for --%s: %s", name, val)
					}
					*d.boolPtr = b
				} else {
					// Match shFlags: passing a boolean flag toggles its default.
					*d.boolPtr = !d.defBool
				}
				continue
			}
			if !hasVal {
				if i+1 >= len(args) {
					return fmt.Errorf("option --%s requires an argument", name)
				}
				i++
				val = args[i]
			}
			if err := fs.assignValue(d, val); err != nil {
				return err
			}
			continue
		}

		// Short flag(s): -a val, -aval, -a=val, or bundled bools -AU
		shorts := arg[1:]
		for j := 0; j < len(shorts); j++ {
			ch := shorts[j]
			if ch == 'h' {
				fs.printHelp(errOut)
				return errHelp
			}
			d, ok := fs.byShort[ch]
			if !ok {
				return fmt.Errorf("unknown option: -%c", ch)
			}
			if d.kind == kindBool {
				*d.boolPtr = !d.defBool
				continue
			}
			// String or int short flag consumes rest of token or next arg
			var val string
			if j+1 < len(shorts) {
				rest := shorts[j+1:]
				rest = strings.TrimPrefix(rest, "=")
				val = rest
			} else {
				if i+1 >= len(args) {
					return fmt.Errorf("option -%c requires an argument", ch)
				}
				i++
				val = args[i]
			}
			if err := fs.assignValue(d, val); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func (fs *flagSet) assignValue(d *flagDef, val string) error {
	switch d.kind {
	case kindString:
		*d.strPtr = val
		return nil
	case kindInt:
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid integer value for --%s: %s", d.long, val)
		}
		*d.intPtr = n
		return nil
	default:
		return nil
	}
}
