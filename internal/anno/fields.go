package anno

import (
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/config"
	"github.com/viktorxia/immkv_anno/internal/meta"
)

type Library struct {
	Meta    *meta.Library
	Fields  []config.SelectedField
	columns map[string]int
}

// Select 读取库资料，确定输出字段并检查这些字段能否查询。
func Select(cfg config.Config, header map[string]bool) ([]Library, error) {
	libs := make([]Library, len(cfg.Databases))
	schemas := make([]immkv.Schema, len(libs))
	for i, db := range cfg.Databases {
		lib, err := meta.ReadLibrary(db.Path)
		if err != nil {
			return nil, err
		}
		libs[i].Meta, schemas[i] = lib, lib.Schema
		libs[i].columns = make(map[string]int, len(lib.Schema))
		for col, field := range lib.Schema {
			libs[i].columns[field.Name] = col
		}
	}
	selected, err := cfg.ResolveWithHeader(schemas, header)
	if err != nil {
		return nil, err
	}
	for i, lib := range libs {
		cols := make([]int, 0, len(selected[i]))
		for _, field := range selected[i] {
			cols = append(cols, field.Column)
		}
		if err := lib.Meta.ValidateSelection(cols); err != nil {
			return nil, err
		}
		libs[i].Fields = selected[i]
	}
	return libs, nil
}

// values 读完整条记录，按库字段的位置保存有值的字段。
func (l Library) values(record immkv.Record, dst []immkv.Value) {
	clear(dst)
	for field, value := range record.Values() {
		dst[l.columns[field.Name]] = value
	}
}

type textBuffer struct {
	data          []byte
	limit         int
	capacityLimit int
	err           error
}

// add 在扩容前检查剩余空间，超过上限后记下错误。
func (b *textBuffer) add(text string) {
	if b.err != nil {
		return
	}
	n := len(b.data) + len(text)
	if n > b.limit {
		b.err = fmt.Errorf("output exceeds byte limit (%d)", b.limit)
		return
	}
	if n > cap(b.data) {
		capacity := min(b.capacityLimit, max(n, max(4096, cap(b.data)*2)))
		buf := make([]byte, len(b.data), capacity)
		copy(buf, b.data)
		b.data = buf
	}
	b.data = append(b.data, text...)
}

// addField 写入一个有值的 INFO 字段，并在需要时加上分号。
func (b *textBuffer) addField(key string, value immkv.Value, separate bool) {
	if separate {
		b.add(";")
	}
	b.add(key)
	if value.Type == immkv.TypeFlag {
		return
	}
	b.add("=")
	if value.Elems == nil {
		b.addScalar(value)
		return
	}
	if len(value.Elems) == 0 {
		b.add(".")
	}
	for i, elem := range value.Elems {
		if b.err != nil {
			break
		}
		if i > 0 {
			b.add(",")
		}
		b.addScalar(elem)
	}
}

// addScalar 将数值转成 VCF 文本，字符串照原样写出。
func (b *textBuffer) addScalar(value immkv.Value) {
	var scratch [32]byte
	switch value.Type {
	case immkv.TypeInteger:
		b.add(string(strconv.AppendInt(scratch[:0], value.Int, 10)))
	case immkv.TypeFloat:
		b.add(string(strconv.AppendFloat(scratch[:0], value.Float, 'g', -1, 64)))
	case immkv.TypeString:
		b.add(string(value.Bytes))
	default:
		b.add(".")
	}
}

// jsonValue 将字段转成 JSON 可表示的值，保留数组中的缺项。
func jsonValue(value immkv.Value) (any, error) {
	if value.Elems != nil {
		items := make([]any, len(value.Elems))
		for i, elem := range value.Elems {
			item, err := jsonValue(elem)
			if err != nil {
				return nil, err
			}
			items[i] = item
		}
		return items, nil
	}
	switch value.Type {
	case immkv.TypeInteger:
		return value.Int, nil
	case immkv.TypeFloat:
		return value.Float, nil
	case immkv.TypeFlag:
		return true, nil
	case immkv.TypeString:
		if !utf8.Valid(value.Bytes) {
			return nil, fmt.Errorf("invalid UTF-8 in String value")
		}
		return string(value.Bytes), nil
	default:
		return nil, nil
	}
}

// openStream 打开流式查询文件，同时让引擎核对各文件是否配套。
func (l Library) openStream(names []string, threads int) (*immkv.StreamDB, error) {
	stream, err := immkv.OpenStreaming(l.Meta.Path, immkv.StreamOptions{Fields: names, Threads: threads})
	if err != nil {
		return nil, fmt.Errorf("library %q: %w", l.Meta.Path, err)
	}
	return stream, nil
}
