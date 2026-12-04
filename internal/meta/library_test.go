package meta

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viktorxia/immkv"
)

const afDeclaration = `##INFO=<Description="frequency,ID=fake",Number=A,ID=AF,Type=Float>`

// writeTestFile 写入测试所需的文件，失败就停止当前测试。
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// buildLibrary 用给定的 INFO 声明和数据行建一个小库，返回库目录。
func buildLibrary(t *testing.T, declarations, rows string) string {
	t.Helper()
	dir := t.TempDir()
	source, lib := filepath.Join(dir, "source.vcf"), filepath.Join(dir, "lib")
	writeTestFile(t, source, fileFormat+declarations+"\n"+chromLine+"\n"+rows)
	if err := immkv.BuildFromVCFs(lib, []string{source}, nil, "", immkv.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	return lib
}

// openLibrary 确认库能打开，关闭读取用的文件，只留下测试需要的库信息。
func openLibrary(t *testing.T, path string) *Library {
	t.Helper()
	lib, stream, err := Open(path, immkv.StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	return lib
}

// rejectLibrary 确认坏库不能打开，并检查错误消息有没有指出预期的问题。
func rejectLibrary(t *testing.T, dir, diagnostic string) {
	t.Helper()
	_, stream, err := Open(dir, immkv.StreamOptions{})
	if err == nil {
		stream.Close()
		t.Fatal("invalid library was accepted")
	}
	if !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("got %v, want %q", err, diagnostic)
	}
}

// TestOpenChecksShardUnion 检查四种分片文件无论缺哪几种，都能发现不完整的分片。
func TestOpenChecksShardUnion(t *testing.T) {
	for _, ext := range []string{".keys", ".vals", ".col", ".manifest"} {
		// 每次只放一种文件，验证程序仍能发现这条染色体的分片。
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "chrM"+ext), "")
			rejectLibrary(t, dir, "incomplete chrM shard: found chrM"+ext)
		})
	}
	// 一个分片都没有，整个库不能使用。
	t.Run("empty", func(t *testing.T) {
		rejectLibrary(t, t.TempDir(), "no chromosome shards")
	})
	// 名字一样的目录也不能代替分片文件。
	t.Run("non-regular", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "chr1.keys"), 0o700); err != nil {
			t.Fatal(err)
		}
		rejectLibrary(t, dir, "expected a regular file")
	})
}

// TestOpenRejectsIndependentlyReplacedCol 检查来自另一次建库的 .col 文件不能混用。
func TestOpenRejectsIndependentlyReplacedCol(t *testing.T) {
	const row = "chr1\t10\t.\tA\tT\t.\t.\tAF=0.25\n"
	first := buildLibrary(t, afDeclaration, row)
	second := buildLibrary(t, afDeclaration, row)
	openLibrary(t, first)
	openLibrary(t, second)
	raw, err := os.ReadFile(filepath.Join(second, "chr1.col"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(first, "chr1.col"), string(raw))
	rejectLibrary(t, first, "build id")
}

// TestOpenChecksAllShardManifests 检查各染色体的清单会相互比对。
func TestOpenChecksAllShardManifests(t *testing.T) {
	dir := buildLibrary(t, afDeclaration, "chr1\t10\t.\tA\tT\t.\t.\tAF=0.25\nchrX\t20\t.\tG\tA\t.\t.\tAF=0.5\n")
	lib := openLibrary(t, dir)
	if len(lib.Shards) != 2 || lib.Shards[0].Base != "chr1" || lib.Shards[1].Base != "chrX" {
		t.Fatalf("unexpected shards: %+v", lib.Shards)
	}
	manifest := *lib.Shards[1]
	manifest.BinWidth++
	if err := immkv.WriteManifest(filepath.Join(dir, "chrX.manifest"), &manifest); err != nil {
		t.Fatal(err)
	}
	rejectLibrary(t, dir, "chr1 and chrX manifests disagree")
}

// TestOpenUsesOriginalHeader 检查新声明会保留原来的描述，字段类型和取值个数也会核对。
func TestOpenUsesOriginalHeader(t *testing.T) {
	dir := buildLibrary(t, afDeclaration, "chr1\t10\t.\tA\tT\t.\t.\tAF=0.25\n")
	lib := openLibrary(t, dir)
	const want = `##INFO=<Description="frequency,ID=fake",Number=A,ID=derived_AF,Type=Float>`
	if got := lib.Header.Info["AF"].WithID("derived_AF"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, tc := range []struct{ from, to string }{
		{"Type=Float", "Type=Integer"},
		{"Number=A", "Number=1"},
	} {
		writeTestFile(t, filepath.Join(dir, "vcf.raw.header"), fileFormat+strings.Replace(afDeclaration, tc.from, tc.to, 1)+"\n"+chromLine+"\n")
		rejectLibrary(t, dir, "schema requires Type=Float, Number=A")
	}
}

// TestNumericRGProjection 检查旧库能查普通字段，数值 R/G 字段则必须有匹配的建库记录。
func TestNumericRGProjection(t *testing.T) {
	declarations := afDeclaration + "\n" +
		`##INFO=<ID=AD,Number=R,Type=Integer,Description="depth">` + "\n" +
		`##INFO=<ID=GL,Number=G,Type=Float,Description="likelihood">`
	dir := buildLibrary(t, declarations, "chr1\t10\t.\tA\tC,T\t.\t.\tAF=0.25,0.5;AD=10,3,7;GL=0,1,2,3,4,5\n")
	lib := openLibrary(t, dir)
	if lib.NumericRGProjection != ProjectionUnverified {
		t.Fatalf("missing build source: %s", lib.NumericRGProjection)
	}
	if err := lib.ValidateSelection(nil); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("selecting all fields should fail on missing build source: %v", err)
	}
	selected, stream, err := Open(dir, immkv.StreamOptions{Fields: []string{"AF"}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := selected.ValidateSelection([]int{lib.Schema.Index("AF")}); err != nil {
		t.Fatalf("selecting only AF: %v", err)
	}
	got, err := stream.GetBatch([][]byte{immkv.VarKey(0, 10, "A", "C")})
	if err != nil || len(got) != 1 || got[0] == nil {
		t.Fatalf("querying old library for AF: %v, %v", got, err)
	}
	m := lib.Shards[0]
	valid := fmt.Sprintf(`{"version":1,"engine_version":"v0.0.9","build_id":%q,"schema_hash":%q}`, m.BuildID, m.SchemaHash)
	for _, tc := range []struct{ name, source, want string }{
		{"wrong build", strings.Replace(valid, m.BuildID, strings.Repeat("0", 32), 1), "build_id"},
		{"wrong schema", strings.Replace(valid, m.SchemaHash, strings.Repeat("0", 16), 1), "schema_hash"},
		{"unknown engine", strings.Replace(valid, "v0.0.9", "unknown", 1), "engine_version"},
		{"unknown version", strings.Replace(valid, `"version":1`, `"version":2`, 1), "source record version"},
		{"malformed", valid + `{}`, "trailing content"},
		{"verified", valid, ""},
	} {
		// 每次只更换建库记录，检查它会怎样影响数值 R/G 字段的查询许可。
		t.Run(tc.name, func(t *testing.T) {
			writeTestFile(t, filepath.Join(dir, buildSourceFile), tc.source)
			lib := openLibrary(t, dir)
			err := lib.ValidateSelection([]int{lib.Schema.Index("GL"), lib.Schema.Index("AD")})
			if tc.want == "" {
				if err != nil || lib.NumericRGProjection != ProjectionVerified {
					t.Fatalf("matching source record: %s, %v", lib.NumericRGProjection, err)
				}
			} else if lib.NumericRGProjection != ProjectionUnverified || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %s, %v, want unverified with %q", lib.NumericRGProjection, err, tc.want)
			}
		})
	}
}

// TestStringRGProjection 检查含文字 R/G 字段的库能打开，但不能选择这些字段查询。
func TestStringRGProjection(t *testing.T) {
	declarations := `##INFO=<ID=SR,Number=R,Type=String,Description="string array">` + "\n" +
		`##INFO=<ID=SG,Number=G,Type=String,Description="string array">`
	dir := buildLibrary(t, declarations, "chr1\t10\t.\tA\tT\t.\t.\tSR=a,b;SG=a,b,c\n")
	lib := openLibrary(t, dir)
	if lib.NumericRGProjection != ProjectionNotApplicable {
		t.Fatalf("unexpected numeric status: %s", lib.NumericRGProjection)
	}
	for _, cols := range [][]int{nil, {0}, {1}} {
		if err := lib.ValidateSelection(cols); err == nil || !strings.Contains(err.Error(), "exclude it using fields") {
			t.Errorf("columns %v: unexpected error: %v", cols, err)
		}
	}
}
