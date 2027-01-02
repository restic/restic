package backend

import (
	"reflect"
	"testing"
)

func TestShellSplitter(t *testing.T) {
	var tests = []struct {
		data string
		args []string
	}{
		{
			`foo`,
			[]string{"foo"},
		},
		{
			`'foo'`,
			[]string{"foo"},
		},
		{
			`foo bar baz`,
			[]string{"foo", "bar", "baz"},
		},
		{
			`foo 'bar' baz`,
			[]string{"foo", "bar", "baz"},
		},
		{
			`'bar box' baz`,
			[]string{"bar box", "baz"},
		},
		{
			`"bar 'box'" baz`,
			[]string{"bar 'box'", "baz"},
		},
		{
			`'bar "box"' baz`,
			[]string{`bar "box"`, "baz"},
		},
		{
			`\"bar box baz`,
			[]string{`"bar`, "box", "baz"},
		},
		{
			`"bar/foo/x" "box baz"`,
			[]string{"bar/foo/x", "box baz"},
		},
		{
			`C:\Temp\restic_sftp.bat`,
			[]string{`C:\Temp\restic_sftp.bat`},
		},
		{
			`foo\bar.bat`,
			[]string{`foo\bar.bat`},
		},
		{
			`plink -v -s -P 22 -l backup -i C:\Users\user\Documents\backup_rsa.ppk 192.0.2.1 sftp`,
			[]string{"plink", "-v", "-s", "-P", "22", "-l", "backup", "-i", `C:\Users\user\Documents\backup_rsa.ppk`, "192.0.2.1", "sftp"},
		},
		{
			`\\server\share\plink.exe -i \\server\share\key.ppk`,
			[]string{`\\server\share\plink.exe`, "-i", `\\server\share\key.ppk`},
		},
		{
			`cmd C:\dir\ arg`,
			[]string{"cmd", `C:\dir\`, "arg"},
		},
		{
			`cmd C:\dir\`,
			[]string{"cmd", `C:\dir\`},
		},
		{
			`"C:\Program Files\PuTTY\plink.exe" -i "\\server\share\my keys\id.ppk"`,
			[]string{`C:\Program Files\PuTTY\plink.exe`, "-i", `\\server\share\my keys\id.ppk`},
		},
		{
			`"C:\Program Files\\" arg`,
			[]string{`C:\Program Files\`, "arg"},
		},
		{
			`'C:\Program Files\' arg`,
			[]string{`C:\Program Files\`, "arg"},
		},
		{
			`"foo\"bar" baz`,
			[]string{`foo"bar`, "baz"},
		},
		{
			`"foo\\\"bar"`,
			[]string{`foo\"bar`},
		},
		{
			`"foo\'bar"`,
			[]string{`foo\'bar`},
		},
		{
			`foo\"bar`,
			[]string{`foo"bar`},
		},
		{
			`\'bar baz`,
			[]string{`'bar`, "baz"},
		},
		{
			`foo\'bar`,
			[]string{`foo'bar`},
		},
		{
			`C:\Users\\"my dir"`,
			[]string{`C:\Users\my dir`},
		},
		{
			`-o ProxyCommand="ssh -W %h:%p bastion"`,
			[]string{"-o", "ProxyCommand=ssh -W %h:%p bastion"},
		},
		{
			`foo'bar'baz`,
			[]string{"foobarbaz"},
		},
		{
			`'it'\''s'`,
			[]string{"it's"},
		},
		{
			`cmd "" '' arg`,
			[]string{"cmd", "", "", "arg"},
		},
	}

	for _, test := range tests {
		t.Run("", func(t *testing.T) {
			args, err := SplitShellStrings(test.data)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(args, test.args) {
				t.Fatalf("wrong args returned, want:\n  %#v\ngot:\n  %#v",
					test.args, args)
			}
		})
	}
}

func TestShellSplitterInvalid(t *testing.T) {
	var tests = []struct {
		data string
		err  string
	}{
		{
			"foo'",
			"single-quoted string not terminated",
		},
		{
			`foo"`,
			"double-quoted string not terminated",
		},
		{
			"foo 'bar",
			"single-quoted string not terminated",
		},
		{
			`foo "bar`,
			"double-quoted string not terminated",
		},
		{
			"",
			"command string is empty",
		},
		{
			"   \t\n",
			"command string is empty",
		},
		{
			`"foo\"`,
			"double-quoted string not terminated",
		},
		{
			`foo\\"`,
			"double-quoted string not terminated",
		},
		{
			`foo\\'`,
			"single-quoted string not terminated",
		},
	}

	for _, test := range tests {
		t.Run("", func(t *testing.T) {
			args, err := SplitShellStrings(test.data)
			if err == nil {
				t.Fatalf("expected error not found: %v", test.err)
			}

			if err.Error() != test.err {
				t.Fatalf("expected error not found, want:\n  %q\ngot:\n  %q", test.err, err.Error())
			}

			if len(args) > 0 {
				t.Fatalf("splitter returned fields from invalid data: %v", args)
			}
		})
	}
}
