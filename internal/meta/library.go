package meta

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/viktorxia/immkv"
)

type Library struct {
	Path                string
	Schema              immkv.Schema
	Shards              []*immkv.Manifest // 按 chr1 到 chr22，再到 chrX、chrY、chrM 排列。
	Header              Header
	NumericRGProjection ProjectionStatus
	projectionErr       error
}

// Open 检查库文件是否齐全、能否配套读取。用完后须对返回的 stream 调用 Close。
// 能打开的库不一定每个字段都能查，选好字段后再用 ValidateSelection 检查。
func Open(path string, opts immkv.StreamOptions) (*Library, *immkv.StreamDB, error) {
	lib, err := ReadLibrary(path)
	if err != nil {
		return nil, nil, err
	}
	stream, err := immkv.OpenStreaming(path, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("library %q: %w", path, err)
	}
	return lib, stream, nil
}

// ReadLibrary 读取库的信息，供打开查询文件前选择字段。
func ReadLibrary(path string) (*Library, error) {
	lib, err := readLibrary(path)
	if err != nil {
		return nil, fmt.Errorf("library %q: %w", path, err)
	}
	return lib, nil
}

// readLibrary 检查分片文件是否齐全，再读取每条染色体的清单、字段表和原始 VCF 表头。
func readLibrary(path string) (*Library, error) {
	lib := &Library{Path: path}
	for id := uint8(0); id < 25; id++ {
		base := "chr" + immkv.ChromName(id)
		var present, missing []string
		for _, ext := range []string{".keys", ".vals", ".col", ".manifest"} {
			name := base + ext
			exists, err := regularFile(filepath.Join(path, name))
			if err != nil {
				return nil, err
			}
			if exists {
				present = append(present, name)
			} else {
				missing = append(missing, name)
			}
		}
		// 四种文件都没有，才算这条染色体没有建库。只缺一部分就报错。
		if len(present) == 0 {
			continue
		}
		if len(missing) != 0 {
			return nil, fmt.Errorf("incomplete %s shard: found %s; missing %s", base, strings.Join(present, ", "), strings.Join(missing, ", "))
		}
		m, err := immkv.ReadManifest(filepath.Join(path, base+".manifest"))
		if err != nil {
			return nil, err
		}
		if len(lib.Shards) > 0 {
			first := lib.Shards[0]
			if m.BuildID != first.BuildID || !strings.EqualFold(m.SchemaHash, first.SchemaHash) || m.BinWidth != first.BinWidth {
				return nil, fmt.Errorf("%s and %s manifests disagree on build_id, schema_hash or bin_width", first.Base, base)
			}
		}
		lib.Shards = append(lib.Shards, m)
	}
	if len(lib.Shards) == 0 {
		return nil, fmt.Errorf("no chromosome shards")
	}
	schema, err := immkv.ReadSchema(path)
	if err != nil {
		return nil, err
	}
	lib.Schema = schema
	// 用建库时保存的原始表头核对库字段，避免使用引擎重新生成的声明。
	headerPath := filepath.Join(path, "vcf.raw.header")
	if exists, err := regularFile(headerPath); err != nil {
		return nil, err
	} else if !exists {
		return nil, fmt.Errorf("missing %s", headerPath)
	}
	f, err := os.Open(headerPath)
	if err != nil {
		return nil, err
	}
	h, err := ReadHeader(bufio.NewReader(f))
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, fmt.Errorf("%s: %w", headerPath, err)
	}
	for _, field := range schema {
		d, ok := h.Info[field.Name]
		if !ok {
			return nil, fmt.Errorf("%s: missing ##INFO ID %q", headerPath, field.Name)
		}
		if d.Type != field.Type.String() || d.Number != field.Number {
			return nil, fmt.Errorf("%s: ##INFO %q has Type=%s, Number=%s; schema requires Type=%s, Number=%s", headerPath, field.Name, d.Type, d.Number, field.Type, field.Number)
		}
	}
	lib.Header = h
	lib.readProjection()
	return lib, nil
}

// regularFile 先看这个名字是否存在，再看软链接指向哪里。
// 软链接可以指向普通文件；有链接但找不到它指向的文件时要报错。
func regularFile(path string) (bool, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		st, err = os.Stat(path)
		if err != nil {
			return false, err
		}
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("%s: expected a regular file", path)
	}
	return true, nil
}
