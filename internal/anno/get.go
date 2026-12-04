package anno

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/vcfio"
)

type alleles struct{ ref, alt string }

type Query struct {
	chrom uint8
	pos   uint32
	exact *alleles
}

// ParseQuery 接受染色体和位置，也可以附上要精确匹配的 REF、ALT。
func ParseQuery(text string) (Query, error) {
	parts := strings.SplitN(text, ":", 4)
	if len(parts) != 2 && len(parts) != 4 {
		return Query{}, fmt.Errorf("expected chr:pos[:ref:alt]")
	}
	chrom, ok := immkv.ChromID(parts[0])
	if !ok {
		return Query{}, fmt.Errorf("unknown chromosome %q", parts[0])
	}
	pos, err := vcfio.ParsePos(parts[1])
	if err != nil {
		return Query{}, err
	}
	q := Query{chrom: chrom, pos: pos}
	if len(parts) == 4 {
		a := alleles{parts[2], parts[3]}
		if !a.valid() {
			return Query{}, fmt.Errorf("invalid REF or ALT")
		}
		q.exact = &a
	}
	return q, nil
}

// valid 检查两个等位基因非空，并且可以组成一个单 ALT 键。
func (a alleles) valid() bool {
	return a.ref != "" && a.alt != "" && !strings.ContainsRune(a.ref, 0) && !strings.ContainsAny(a.alt, ",\x00")
}

type hit struct {
	Chrom string         `json:"chrom"`
	Pos   uint32         `json:"pos"`
	Ref   string         `json:"ref"`
	Alt   string         `json:"alt"`
	Info  map[string]any `json:"info"`
}

// Get 查询各库并输出命中的变异，返回是否至少找到一条。
func Get(out io.Writer, libs []Library, q Query, asJSON bool) (_ bool, err error) {
	dbs := make([]*immkv.DB, 0, len(libs))
	defer func() {
		for _, db := range dbs {
			err = errors.Join(err, db.Close())
		}
	}()
	for _, lib := range libs {
		stream, err := lib.openStream(nil, 1)
		if err != nil {
			return false, err
		}
		if err := stream.Close(); err != nil {
			return false, err
		}
		db, err := immkv.OpenEager(lib.Meta.Path, 0)
		if err != nil {
			return false, fmt.Errorf("library %q: %w", lib.Meta.Path, err)
		}
		dbs = append(dbs, db)
	}
	variants, err := q.variants(dbs)
	if err != nil {
		return false, err
	}
	hits := make([]hit, 0)
	found := false
	for _, a := range variants {
		h := hit{Chrom: "chr" + immkv.ChromName(q.chrom), Pos: q.pos, Ref: a.ref, Alt: a.alt}
		if asJSON {
			h.Info = make(map[string]any)
		}
		text := textBuffer{limit: math.MaxInt, capacityLimit: math.MaxInt}
		key := immkv.VarKey(q.chrom, q.pos, a.ref, a.alt)
		matched := false
		for i, db := range dbs {
			lib := libs[i]
			raw, ok, err := db.Get(key)
			if err == nil && ok {
				matched = true
				err = lib.addHit(raw, h.Info, &text)
			}
			if err != nil {
				return false, fmt.Errorf("library %q at %s:%d:%s:%s: %w", lib.Meta.Path, h.Chrom, q.pos, a.ref, a.alt, err)
			}
		}
		if !matched {
			continue
		}
		found = true
		if asJSON {
			if !utf8.ValidString(a.ref) || !utf8.ValidString(a.alt) {
				return false, fmt.Errorf("invalid UTF-8 in REF or ALT")
			}
			hits = append(hits, h)
		} else {
			if len(text.data) == 0 {
				text.add(".")
			}
			if _, err := fmt.Fprintf(out, "%s>%s\t%s\n", a.ref, a.alt, text.data); err != nil {
				return false, err
			}
		}
	}
	if asJSON {
		return found, json.NewEncoder(out).Encode(hits)
	}
	return found, nil
}

// addHit 完整校验点查记录，再按配置顺序输出其中有值的字段。
func (l Library) addHit(raw []byte, info map[string]any, text *textBuffer) error {
	record, err := immkv.NewRecord(l.Meta.Schema, raw)
	if err != nil {
		return err
	}
	values := make([]immkv.Value, len(l.Meta.Schema))
	l.values(record, values)
	for _, field := range l.Fields {
		value := values[field.Column]
		if value.Type == 0 {
			continue
		}
		if info == nil {
			text.addField(field.OutputKey, value, len(text.data) != 0)
			continue
		}
		item, err := jsonValue(value)
		if err != nil {
			return fmt.Errorf("field %q: %w", field.OutputKey, err)
		}
		info[field.OutputKey] = item
	}
	return text.err
}

// variants 收集并排序位置上的 REF、ALT，精确查询则只返回指定的一对。
func (q Query) variants(dbs []*immkv.DB) ([]alleles, error) {
	if q.exact != nil {
		return []alleles{*q.exact}, nil
	}
	prefix := immkv.PosKey(q.chrom, q.pos)
	set := make(map[alleles]bool)
	for _, db := range dbs {
		var invalid error
		// 转成字符串后，回调结束也能继续使用 REF 和 ALT。
		err := db.GetPrefix(prefix, func(key, _ []byte) bool {
			ref, alt, ok := bytes.Cut(key[len(prefix):], []byte{0})
			a := alleles{string(ref), string(alt)}
			if !ok || !a.valid() {
				invalid = fmt.Errorf("invalid variant key at chr%s:%d", immkv.ChromName(q.chrom), q.pos)
				return false
			}
			set[a] = true
			return true
		})
		if err := errors.Join(err, invalid); err != nil {
			return nil, err
		}
	}
	variants := make([]alleles, 0, len(set))
	for a := range set {
		variants = append(variants, a)
	}
	slices.SortFunc(variants, func(a, b alleles) int { // REF 相同时才比较 ALT。
		return cmp.Or(cmp.Compare(a.ref, b.ref), cmp.Compare(a.alt, b.alt))
	})
	return variants, nil
}
