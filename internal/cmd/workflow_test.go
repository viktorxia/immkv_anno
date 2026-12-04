package cmd

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkflow 用手算结果检查建库、点查、库信息和实际输出。
func TestWorkflow(t *testing.T) {
	dir := t.TempDir()
	lib, cfg := filepath.Join(dir, "lib"), filepath.Join(dir, "anno.json")
	const version = "##fileformat=VCFv4.3\n"
	const columns = "#CHROM\tPOS\tID\tREF\tALT\tQUAL\tFILTER\tINFO\n"
	const depth = `##INFO=<ID=AD,Number=R,Type=Integer,Description="depth,ID=other",Version="2">`
	source := version + depth + "\n" +
		"##INFO=<ID=AF,Number=A,Type=Float,Description=\"freq\">\n" +
		"##INFO=<ID=GL,Number=G,Type=Integer,Description=\"likelihood\">\n" +
		"##INFO=<ID=F,Number=0,Type=Flag,Description=\"flag\">\n" + columns +
		"chr1\t0\t.\tA\tC,*,T\t.\t.\tAF=0.25,0.125,0.5;AD=10,3,4,7;GL=0,1,2,3,4,5,6,.,8,9;F\n"
	const first = "chr1\t0\trs1\tA\tT\t.\t.\t"
	const multi = "chr1\t0\t.\tA\tC,T\t.\t.\t.\n"
	const unknown = "chrUn\t0\t.\tA\tT\t.\t.\t.\n"
	query := version + columns + first + ".\n" + multi + unknown
	// 每次检查退出码和诊断，也把 stdout 交给下面的内容检查。
	run := func(code int, diagnostic string, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if got := Run(args, &stdout, &stderr); got != code || !strings.Contains(stderr.String(), diagnostic) {
			t.Fatalf("%v: code %d, stderr %q; want code %d and %q", args, got, stderr.String(), code, diagnostic)
		}
		return stdout.String()
	}
	// 所有测试文件放在测试结束后自动删除的目录里。
	write := func(name, contents string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// 测试二进制可能没有依赖版本信息，数值 R/G 用正常构建的入口另行验证。
	fields := "AF,F"
	if engineVersion() == "v0.0.9" {
		fields = "AF,F,AD,GL"
	}
	src := write("source.vcf", source)
	run(0, "built", "build", "-o", lib, "-f", fields, src)
	run(1, "already exists", "build", "-o", lib, src)
	write("anno.json", fmt.Sprintf(`{"databases":[{"path":%q,"prefix":"db","fields":["F","AF"]},{"path":%q,"prefix":"second","fields":["AF"]}]}`, lib, lib))
	if got := run(0, "", "info", "--json", lib); !strings.Contains(got, `"total_records":2`) {
		t.Fatal(got)
	}
	want := "A>C\tdb_F;db_AF=0.25;second_AF=0.25\nA>T\tdb_F;db_AF=0.5;second_AF=0.5\n"
	if got := run(0, "", "get", "-c", cfg, "-q", "chr1:0"); got != want {
		t.Fatalf("get: %q, want %q", got, want)
	}
	if got := run(0, "no hit", "get", "-c", cfg, "-q", "chr1:5:A:T", "--json"); got != "[]\n" {
		t.Fatal(got)
	}
	if engineVersion() == "v0.0.9" {
		rg := write("rg.json", fmt.Sprintf(`{"databases":[{"path":%q,"fields":["GL","AD"]}]}`, lib))
		want := "A>T\tGL=0,6,9;AD=10,7\n"
		if got := run(0, "", "get", "-c", rg, "-q", "chr1:0:A:T"); got != want {
			t.Fatalf("get: %q, want %q", got, want)
		}
	}
	input := write("query.vcf", strings.ReplaceAll(strings.TrimSuffix(query, "\n"), "\n", "\r\n"))
	out := filepath.Join(dir, "out.bgz")
	args := []string{"anno", "-c", cfg, "-i", input, "-o", out, "-O", "z", "-t", "4"}
	run(0, "dry run", append(args, "--dry-run")...)
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("dry run created output: %v", err)
	}
	run(0, "rows=3 hits=1 (33.33%) annotated=1 multi_alt=1", args...)
	compressed, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	want = version + "##INFO=<ID=db_F,Number=0,Type=Flag,Description=\"flag\">\n" +
		"##INFO=<ID=db_AF,Number=A,Type=Float,Description=\"freq\">\n" +
		"##INFO=<ID=second_AF,Number=A,Type=Float,Description=\"freq\">\n" + columns +
		first + "db_F;db_AF=0.5;second_AF=0.5\n" + multi + unknown
	if string(text) != want {
		t.Fatalf("annotation: %q, want %q", text, want)
	}
	run(1, `"second_AF": query VCF header`, "anno", "-c", cfg, "-i", out, "-o", filepath.Join(dir, "conflict"), "-O", "v", "--dry-run")
	// 在合法表头后加上一个校验值损坏的成员，保留标准尾标记。
	const markerSize = 28
	body, marker := compressed[:len(compressed)-markerSize], compressed[len(compressed)-markerSize:]
	damaged := bytes.Clone(body)
	damaged[len(damaged)-8] ^= 1
	broken := write("broken.bgz", string(body)+string(damaged)+string(marker))
	other := write("other.json", fmt.Sprintf(`{"databases":[{"path":%q,"prefix":"other","fields":["AF"]}]}`, lib))
	brokenArgs := []string{"anno", "-c", other, "-i", broken, "-o", filepath.Join(dir, "broken-out"), "-O", "v"}
	run(0, "dry run", append(brokenArgs, "--dry-run")...)
	run(1, "invalid checksum", brokenArgs...)
	if files, _ := filepath.Glob(filepath.Join(dir, "broken-out*")); len(files) > 0 {
		t.Fatalf("invalid BGZF left output: %v", files)
	}
	bad := write("bad.vcf", version+columns+strings.Replace(unknown, "\t.\n", "\tdb_F\n", 1))
	run(1, `line 3: existing INFO key "db_F"`, "anno", "-c", cfg, "-i", bad, "-o", filepath.Join(dir, "bad-out"), "-O", "v")
	if files, _ := filepath.Glob(filepath.Join(dir, "bad-out*")); len(files) > 0 {
		t.Fatalf("failed run left output: %v", files)
	}
}
