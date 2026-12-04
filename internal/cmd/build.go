package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/meta"
	"github.com/viktorxia/immkv_anno/internal/vcfio"
)

// runBuild 检查源文件，调用引擎建库，再保存建库来源。
func runBuild(cmd *cobra.Command, paths []string) error {
	out, err := required(cmd, "o")
	if err != nil {
		return err
	}
	pack, _ := cmd.Flags().GetInt("pack-kb")
	if len(paths) == 0 || slices.Contains(paths, "-") || pack < -1 || pack > math.MaxInt/1024 {
		return argumentError(fmt.Errorf("expected source file paths and --pack-kb from -1 to %d", math.MaxInt/1024))
	}
	if pack > 0 {
		pack *= 1024
	}
	var fields []string
	if cmd.Flags().Changed("f") {
		text, _ := cmd.Flags().GetString("f")
		fields = strings.Split(text, ",")
		seen := make(map[string]bool)
		for _, field := range fields {
			if field == "" || strings.ContainsAny(field, " \t\r\n") || seen[field] {
				return argumentError(fmt.Errorf("invalid or repeated -f field %q", field))
			}
			seen[field] = true
		}
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s already exists; use a new directory", out)
	}
	engine := engineVersion()
	type source struct {
		path string
		stat os.FileInfo
	}
	sources := make([]source, 0, len(paths))
	var first meta.Header
	for i, path := range paths {
		h, stat, err := preflightSource(path, fields, engine, len(paths) > 1)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if i == 0 {
			first = h
		} else if first.Lines[0] != h.Lines[0] || !slices.Equal(infoLines(first), infoLines(h)) {
			return fmt.Errorf("%s: ##fileformat or ##INFO declarations differ from %s", path, paths[0])
		}
		sources = append(sources, source{path, stat})
	}
	slices.SortStableFunc(sources, func(a, b source) int { // 优先提交大文件。
		return cmp.Compare(b.stat.Size(), a.stat.Size())
	})
	ordered := make([]string, len(sources))
	for i, src := range sources {
		st, err := os.Stat(src.path)
		if err != nil {
			return err
		}
		if !sameSource(src.stat, st) {
			return fmt.Errorf("%s: source changed after validation", src.path)
		}
		ordered[i] = src.path
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "building %s from %d source file(s)\n", out, len(ordered))
	err = immkv.BuildFromVCFs(out, ordered, fields, "", immkv.BuildOptions{PackTarget: pack})
	if err != nil && !cmd.Flags().Changed("pack-kb") && dictionaryTrainingFailed(err) {
		fmt.Fprintf(cmd.ErrOrStderr(), "zstd dictionary training failed (%v); retrying with 64 KiB value packs\n", err)
		err = immkv.BuildFromVCFs(out, ordered, fields, "", immkv.BuildOptions{})
	}
	if err != nil {
		return err
	}
	// 到这里才确定目录是本次建库创建的。
	for _, src := range sources {
		st, err := os.Stat(src.path)
		if err == nil && !sameSource(src.stat, st) {
			err = fmt.Errorf("%s: source changed during build", src.path)
		}
		if err != nil {
			return errors.Join(err, os.RemoveAll(out))
		}
	}
	lib, err := meta.ReadLibrary(out)
	if err == nil {
		err = lib.WriteBuildSource(engine)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(out))
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "built %s: %d shard(s)\n", out, len(lib.Shards))
	return nil
}

var noDictionarySequences = regexp.MustCompile(`^[0-9]+ blocks, [0-9]+ sequences found$`)

// immkv v0.0.9 wraps these sample-related zstd errors without a typed cause.
func dictionaryTrainingFailed(err error) bool {
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(err) {
		err = cause
	}
	return err.Error() == "0 literals found" || noDictionarySequences.MatchString(err.Error())
}

// sameSource 检查文件身份、大小和修改时间有没有变化。
func sameSource(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// infoLines 按原顺序取出 INFO 声明，供多文件建库比对。
func infoLines(h meta.Header) []string {
	lines := make([]string, 0, len(h.Info))
	for _, line := range h.Lines {
		if strings.HasPrefix(line, "##INFO=") {
			lines = append(lines, line)
		}
	}
	return lines
}

// preflightSource 检查文件格式、表头和选列；BGZF 还要读到文件末尾。
func preflightSource(path string, fields []string, engine string, singleChrom bool) (_ meta.Header, _ os.FileInfo, err error) {
	in, err := vcfio.OpenInput(path)
	if err != nil {
		return meta.Header{}, nil, err
	}
	defer func() { err = errors.Join(err, in.Close()) }() // 关闭文件失败也算预检失败。
	st, err := in.File.Stat()
	if err != nil {
		return meta.Header{}, nil, err
	}
	ext := filepath.Ext(path)
	compressed := ext == ".gz" || ext == ".bgz"
	if (compressed && in.Kind != vcfio.BGZF) || (!compressed && in.Kind != vcfio.Plain) {
		return meta.Header{}, nil, fmt.Errorf("build requires BGZF for .gz/.bgz and plain VCF otherwise")
	}
	h, err := meta.ReadHeader(in.Reader)
	if err != nil {
		return meta.Header{}, nil, err
	}
	if len(fields) == 0 {
		fields = make([]string, 0, len(h.Info))
		for name := range h.Info {
			fields = append(fields, name)
		}
		slices.Sort(fields)
	}
	if len(fields) == 0 {
		return meta.Header{}, nil, fmt.Errorf("no INFO fields to build")
	}
	for _, name := range fields {
		d, ok := h.Info[name]
		if !ok {
			return meta.Header{}, nil, fmt.Errorf("undeclared INFO field %q", name)
		}
		if err := checkBuildField(d, engine); err != nil {
			return meta.Header{}, nil, err
		}
	}
	if singleChrom {
		if err := checkSourceChrom(in, len(h.Lines)); err != nil {
			return meta.Header{}, nil, err
		}
	} else if compressed {
		if _, err := io.Copy(io.Discard, in.Reader); err != nil {
			return meta.Header{}, nil, err
		}
	}
	return h, st, nil
}

// checkSourceChrom 核对多文件模式中的单个文件只使用一条已知染色体。
func checkSourceChrom(in *vcfio.Input, headerLines int) error {
	var first uint8
	haveFirst := false
	for lineNo := headerLines + 1; ; lineNo++ {
		line, err := vcfio.ReadLine(in.Reader)
		if err == io.EOF {
			return nil // 是否有可建记录由引擎检查。
		}
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNo, err)
		}
		if line == "" {
			continue
		}
		chrom, _, _ := strings.Cut(line, "\t")
		id, known := immkv.ChromID(chrom)
		if !known || (haveFirst && id != first) {
			return fmt.Errorf("line %d: unexpected chromosome %q in single-chromosome source", lineNo, chrom)
		}
		first, haveFirst = id, true
	}
}

// checkBuildField 判断字段是否能按当前引擎的格式保存。
func checkBuildField(d meta.InfoDeclaration, engine string) error {
	switch d.Type {
	case "Flag":
		if d.Number == "0" {
			return nil
		}
	case "Integer", "Float", "String":
		switch d.Number {
		case "1", "A", ".":
			return nil
		case "R", "G":
			if d.Type == "String" {
				break
			}
			if engine != "v0.0.9" {
				return fmt.Errorf("field %q requires a verified immkv engine for Number=%s", d.ID, d.Number)
			}
			return nil
		}
	}
	return fmt.Errorf("unsupported field %q (Type=%s, Number=%s); exclude it using -f", d.ID, d.Type, d.Number)
}

// engineVersion 只承认编译信息中没有被替换的已知引擎版本。
func engineVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/viktorxia/immkv" && dep.Replace == nil && dep.Version == "v0.0.9" {
				return dep.Version
			}
		}
	}
	return "unknown"
}
