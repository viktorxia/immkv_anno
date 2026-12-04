package cmd

import (
	"bytes"
	"strings"
	"testing"
)

// TestRun 检查不同命令会显示什么，以及退出码是否符合预期。
func TestRun(t *testing.T) {
	for _, tc := range []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{nil, 2, "", "Usage:"},
		{[]string{"-h"}, 0, "Commands:", ""},
		{[]string{"version"}, 2, "", `unknown command "version"`},
		{[]string{"--version"}, 0, "immkv_anno ", ""},
		{[]string{"build", "--version"}, 0, "immkv_anno ", ""},
		{[]string{"anno", "--version"}, 0, "immkv_anno ", ""},
		{[]string{"info", "--version"}, 0, "immkv_anno ", ""},
		{[]string{"get", "--version"}, 0, "immkv_anno ", ""},
		{[]string{"anno", "-t", "4", "--version"}, 0, "immkv_anno ", ""},
		{[]string{"unknown", "--version"}, 2, "", `unknown command "unknown"`},
		{[]string{"annotate"}, 2, "", "unknown command"},
		{[]string{"build"}, 2, "", "-o requires"},
		{[]string{"anno"}, 2, "", "-c requires"},
		{[]string{"info"}, 2, "", "expected one library directory"},
		{[]string{"get"}, 2, "", "-c requires"},
		{[]string{"build", "-h"}, 0, "immkv_anno build [flags]", ""},
		{[]string{"anno", "-h"}, 0, "immkv_anno anno [flags]", ""},
		{[]string{"info", "-h"}, 0, "immkv_anno info [flags]", ""},
		{[]string{"get", "-h"}, 0, "immkv_anno get [flags]", ""},
		{[]string{"build", "-o", "lib", "source.vcf"}, 1, "", "source.vcf"},
		{[]string{"anno", "-t", "invalid"}, 2, "", "invalid argument"},
		{[]string{"get", "--unknown"}, 2, "", "unknown flag"},
	} {
		// 把正常输出和错误输出分别收起来，检查消息有没有写到正确的地方。
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := Run(tc.args, &stdout, &stderr); got != tc.code {
				t.Errorf("exit code %d, want %d", got, tc.code)
			}
			for _, output := range []struct{ name, got, want string }{
				{"stdout", stdout.String(), tc.stdout}, {"stderr", stderr.String(), tc.stderr},
			} {
				if (output.want == "" && output.got != "") || !strings.Contains(output.got, output.want) {
					t.Errorf("%s = %q, want %q", output.name, output.got, output.want)
				}
			}
		})
	}
}
