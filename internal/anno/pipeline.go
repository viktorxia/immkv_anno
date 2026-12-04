package anno

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/vcfio"
)

const (
	softRows    = 4096
	maxRows     = 16384
	maxRecords  = 64 << 20
	maxRendered = 128 << 20
)

type Stats struct{ Lines, Hits, Annotated, MultiALT int64 }

type row struct {
	text             string
	infoFrom, infoTo int
	key              []byte
	multi            bool
}

type window struct {
	index, firstLine int
	rows             []row
	bytes            int
	records          [][][]byte // 先按库，再按行取记录。
}

type renderedWindow struct {
	index int
	data  []byte
	stats Stats
}

// OpenStreams 打开批查所需的库；其中一个失败时关闭已打开的库。
func OpenStreams(libs []Library, fields [][]string, threads int) ([]*immkv.StreamDB, error) {
	streams := make([]*immkv.StreamDB, 0, len(libs))
	for i, lib := range libs {
		stream, err := lib.openStream(fields[i], threads)
		if err != nil {
			return nil, errors.Join(err, CloseStreams(streams))
		}
		streams = append(streams, stream)
	}
	return streams, nil
}

// CloseStreams 在所有批查结束后关闭库文件。
func CloseStreams(streams []*immkv.StreamDB) (err error) {
	for _, stream := range streams {
		err = errors.Join(err, stream.Close())
	}
	return err
}

// Pipeline 逐窗读取、批查和并行格式化，再按输入顺序写出。
func Pipeline(ctx context.Context, cancel context.CancelCauseFunc, r *bufio.Reader, out io.Writer, libs []Library, streams []*immkv.StreamDB, threads, headerLines int) (Stats, error) {
	keys := make(map[string]bool)
	for _, lib := range libs {
		for _, field := range lib.Fields {
			keys[field.OutputKey] = true
		}
	}
	slots := make(chan struct{}, min(4, 2*threads+2)) // 1 GiB 总额，每窗预留 256 MiB。
	jobs := make(chan *window)
	results := make(chan renderedWindow)
	var workers sync.WaitGroup
	for range threads {
		// 每个工作者只处理自己收到的窗口，不直接写文件。
		workers.Go(func() {
			for w := range jobs {
				result, err := w.render(ctx, libs)
				if err != nil {
					cancel(err)
					return
				}
				select {
				case results <- result:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	finished := make(chan Stats, 1)
	// 写出一窗后才归还名额，先完成的后续窗口不能越过它。
	go func() { finished <- collect(ctx, cancel, out, results, slots) }()
	// 读入和查库都在同一个地方进行，同一时刻只查询一个库。
	err := readWindows(ctx, r, keys, headerLines, slots, func(w *window) error {
		if err := w.lookup(ctx, streams, libs); err != nil {
			return err
		}
		select {
		case jobs <- w:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	})
	if err != nil {
		cancel(err)
	}
	close(jobs)
	workers.Wait()
	close(results)
	return <-finished, context.Cause(ctx)
}

// collect 暂存先完成的后续窗口，直到轮到它们写出。
func collect(ctx context.Context, cancel context.CancelCauseFunc, out io.Writer, results <-chan renderedWindow, slots chan struct{}) (total Stats) {
	pending := make(map[int]renderedWindow)
	next := 0
	for {
		select {
		case <-ctx.Done():
			return total
		case result, ok := <-results:
			if !ok {
				return total
			}
			pending[result.index] = result
		}
		for result, exists := pending[next]; exists; result, exists = pending[next] {
			if ctx.Err() != nil {
				return total
			}
			if _, err := out.Write(result.data); err != nil {
				cancel(err)
				return total
			}
			total.Lines += result.stats.Lines
			total.Hits += result.stats.Hits
			total.Annotated += result.stats.Annotated
			total.MultiALT += result.stats.MultiALT
			delete(pending, next)
			next++
			<-slots
		}
	}
}

// readWindows 校验每行，遇到坐标推进或达到硬上限时提交一窗。
func readWindows(ctx context.Context, r *bufio.Reader, keys map[string]bool, headerLines int, slots chan struct{}, submit func(*window) error) error {
	w := &window{firstLine: headerLines + 1}
	var lastChrom string
	var lastID uint8
	var lastPos uint32
	for lineNo := headerLines + 1; ; lineNo++ {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if len(w.rows) == 0 {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		text, err := vcfio.ReadLine(r)
		if err == io.EOF {
			if len(w.rows) != 0 {
				return submit(w)
			}
			<-slots
			return nil
		}
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNo, err)
		}
		entry, chrom, pos, err := parseRow(text, keys)
		if err != nil {
			return fmt.Errorf("line %d: %w", lineNo, err)
		}
		id, known := immkv.ChromID(chrom)
		advanced := false
		if known {
			if lastChrom != "" && (id < lastID || (id == lastID && pos < lastPos)) {
				return fmt.Errorf("line %d: %w: %s:%d follows %s:%d", lineNo, immkv.ErrUnsorted, chrom, pos, lastChrom, lastPos)
			}
			advanced = lastChrom == "" || id != lastID || pos != lastPos
			lastChrom, lastID, lastPos = chrom, id, pos
		}
		if len(w.rows) == maxRows || w.bytes+len(text) > vcfio.MaxLine || (len(w.rows) >= softRows && advanced) {
			if err := submit(w); err != nil {
				return err
			}
			// 等旧窗口归还名额时，只额外保留这一条待入窗的行。
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			w = &window{index: w.index + 1, firstLine: lineNo}
		}
		w.rows = append(w.rows, entry)
		w.bytes += len(text)
	}
}

// parseRow 找出固定列和 INFO 的位置，检查原有字段名会不会相撞。
func parseRow(text string, keys map[string]bool) (row, string, uint32, error) {
	var cols [8]string
	more := true
	rest := text
	for i := range cols {
		if !more {
			return row{}, "", 0, fmt.Errorf("expected at least eight VCF columns")
		}
		cols[i], rest, more = strings.Cut(rest, "\t")
	}
	chrom, ref, alt := cols[0], cols[3], cols[4]
	for _, name := range []string{chrom, ref, alt} {
		if name == "" || strings.ContainsRune(name, 0) {
			return row{}, "", 0, fmt.Errorf("CHROM, REF and ALT must be non-empty and contain no NUL")
		}
	}
	pos, err := vcfio.ParsePos(cols[1])
	if err != nil {
		return row{}, "", 0, err
	}
	for segment := range strings.SplitSeq(cols[7], ";") {
		key, _, _ := strings.Cut(segment, "=")
		if keys[key] {
			return row{}, "", 0, fmt.Errorf("existing INFO key %q conflicts with annotation", key)
		}
	}
	end := len(text)
	if more {
		end -= len(rest) + 1
	}
	entry := row{text: text, infoFrom: end - len(cols[7]), infoTo: end, multi: strings.Contains(alt, ",")}
	if id, ok := immkv.ChromID(chrom); ok && !entry.multi {
		entry.key = immkv.VarKey(id, pos, ref, alt)
	}
	return entry, chrom, pos, nil
}

// lookup 按键排序后逐库批查，再按原来的行号放回结果。
func (w *window) lookup(ctx context.Context, streams []*immkv.StreamDB, libs []Library) error {
	indices := make([]int, 0, len(w.rows))
	for i, row := range w.rows {
		if len(row.key) != 0 {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		return nil
	}
	slices.SortFunc(indices, func(a, b int) int { // 同坐标的键也要按 REF 和 ALT 排序。
		return bytes.Compare(w.rows[a].key, w.rows[b].key)
	})
	keys := make([][]byte, len(indices))
	for i, index := range indices {
		keys[i] = w.rows[index].key
	}
	budget := maxRecords
	w.records = make([][][]byte, len(streams))
	for i, stream := range streams {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		values, err := stream.GetBatch(keys)
		if err != nil {
			return fmt.Errorf("library %q, window starting at line %d: %w", libs[i].Meta.Path, w.firstLine, err)
		}
		byRow := make([][]byte, len(w.rows))
		for j, raw := range values {
			budget -= len(raw)
			if budget < 0 {
				return fmt.Errorf("line %d: window query results exceed 64 MiB", w.firstLine)
			}
			byRow[indices[j]] = raw
		}
		w.records[i] = byRow
	}
	return nil
}

// render 写回每行，只在确实有新字段时追加 INFO。
func (w *window) render(ctx context.Context, libs []Library) (renderedWindow, error) {
	result := renderedWindow{index: w.index, stats: Stats{Lines: int64(len(w.rows))}}
	buf := textBuffer{capacityLimit: maxRendered}
	var values []immkv.Value
	for _, lib := range libs {
		if len(lib.Meta.Schema) > len(values) {
			values = make([]immkv.Value, len(lib.Meta.Schema))
		}
	}
	for i, row := range w.rows {
		if err := context.Cause(ctx); err != nil {
			return renderedWindow{}, err
		}
		start := len(buf.data)
		buf.limit = min(maxRendered, start+vcfio.MaxLine)
		hit, added := false, false
		original := row.text[row.infoFrom:row.infoTo]
		for j, records := range w.records {
			raw := records[i]
			if raw == nil {
				continue
			}
			hit = true
			lib := libs[j]
			// 完整遍历才能发现损坏记录；渲染出错也不能提前停在半条记录上。
			lib.values(immkv.NewTrustedRecord(lib.Meta.Schema, raw), values[:len(lib.Meta.Schema)])
			for _, field := range lib.Fields {
				value := values[field.Column]
				if value.Type == 0 {
					continue
				}
				keep := original != "" && original != "."
				if !added {
					buf.add(row.text[:row.infoFrom])
					if keep {
						buf.add(original)
					}
				}
				buf.addField(field.OutputKey, value, added || keep)
				added = true
			}
		}
		if row.multi {
			result.stats.MultiALT++
		}
		if hit {
			result.stats.Hits++
		}
		if added {
			result.stats.Annotated++
			buf.add(row.text[row.infoTo:])
		} else {
			buf.add(row.text)
		}
		buf.limit = maxRendered
		buf.add("\n")
		if buf.err != nil {
			return renderedWindow{}, fmt.Errorf("line %d: %w", w.firstLine+i, buf.err)
		}
	}
	result.data = buf.data
	return result, nil
}
