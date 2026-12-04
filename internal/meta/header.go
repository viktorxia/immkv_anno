package meta

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const maxHeaderBytes = 64 << 20

type Header struct {
	Lines []string // 保存到 #CHROM 行为止，每行不带换行符。
	Info  map[string]InfoDeclaration
}

type InfoDeclaration struct {
	ID     string
	Type   string
	Number string
	line   string
	idFrom int // ID 的值在原文里从哪里开始。
	idTo   int // ID 的值到哪里结束，不含这个位置。
}

// WithID 根据库里的声明生成一条新声明。只有字段名使用已经检查过的 key，
// 其余文字照抄，原有表头不变。
func (d InfoDeclaration) WithID(key string) string {
	return d.line[:d.idFrom] + key + d.line[d.idTo:]
}

// ReadHeader 读到 #CHROM 行就停，后面的数据行仍可从 r 继续读。
func ReadHeader(r *bufio.Reader) (Header, error) {
	h := Header{Info: make(map[string]InfoDeclaration)}
	remaining := maxHeaderBytes
	for lineNo := 1; ; lineNo++ {
		line, err := headerLine(r, &remaining)
		if err != nil {
			if err == io.EOF {
				return Header{}, fmt.Errorf("missing #CHROM line")
			}
			return Header{}, fmt.Errorf("line %d: %w", lineNo, err)
		}
		h.Lines = append(h.Lines, line)
		if lineNo == 1 {
			switch line {
			case "##fileformat=VCFv4.1", "##fileformat=VCFv4.2", "##fileformat=VCFv4.3":
				continue
			default:
				return Header{}, fmt.Errorf("line 1: expected ##fileformat declaring VCF 4.1, 4.2 or 4.3")
			}
		}
		switch {
		case strings.HasPrefix(line, "##INFO="):
			d, err := parseInfoDeclaration(line)
			if err != nil {
				return Header{}, fmt.Errorf("line %d: %w", lineNo, err)
			}
			if _, exists := h.Info[d.ID]; exists {
				return Header{}, fmt.Errorf("line %d: duplicate ##INFO ID %q", lineNo, d.ID)
			}
			h.Info[d.ID] = d
		case strings.HasPrefix(line, "##"):
		case strings.HasPrefix(line, "#CHROM"):
			fixed := []string{"#CHROM", "POS", "ID", "REF", "ALT", "QUAL", "FILTER", "INFO"}
			cols := strings.SplitN(line, "\t", len(fixed)+2)
			if len(cols) < len(fixed) || !slices.Equal(cols[:len(fixed)], fixed) ||
				(len(cols) > len(fixed) && cols[len(fixed)] != "FORMAT") {
				return Header{}, fmt.Errorf("line %d: invalid #CHROM columns", lineNo)
			}
			return h, nil
		default:
			return Header{}, fmt.Errorf("line %d: unexpected content before #CHROM", lineNo)
		}
	}
}

// headerLine 读取一行表头，去掉行尾的换行符，并更新表头还能读多少字节。
func headerLine(r *bufio.Reader, remaining *int) (string, error) {
	// 长行可以分几次读。每次都扣掉读到的字节，包括换行符。
	var line strings.Builder
	for {
		part, err := r.ReadSlice('\n')
		*remaining -= len(part)
		if *remaining < 0 {
			return "", fmt.Errorf("VCF header exceeds 64 MiB")
		}
		switch {
		case err == nil:
			line.Write(part[:len(part)-1])
			return strings.TrimSuffix(line.String(), "\r"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			line.Write(part)
		case err == io.EOF && (len(part) > 0 || line.Len() > 0):
			// 最后一行没有换行符，也要把这一行交给上面检查。
			line.Write(part)
			return line.String(), nil
		default:
			return "", err
		}
	}
}

// parseInfoDeclaration 从一条 ##INFO 声明中取出字段名、类型和取值个数，
// 并记下字段名在原文中的位置，方便之后生成新声明。
func parseInfoDeclaration(line string) (InfoDeclaration, error) {
	const prefix = "##INFO=<"
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, ">") {
		return InfoDeclaration{}, fmt.Errorf("invalid ##INFO declaration")
	}
	d := InfoDeclaration{line: line}
	seen := make(map[string]bool)
	end := len(line) - 1
	for pos := len(prefix); ; {
		keyLen := strings.IndexAny(line[pos:end], "=,\"")
		if keyLen < 0 || line[pos+keyLen] != '=' {
			return InfoDeclaration{}, fmt.Errorf("expected ##INFO attribute=value")
		}
		key := strings.TrimSpace(line[pos : pos+keyLen])
		if key == "" || strings.ContainsAny(key, " \t<>") {
			return InfoDeclaration{}, fmt.Errorf("invalid ##INFO attribute %q", key)
		}
		if seen[key] {
			return InfoDeclaration{}, fmt.Errorf("duplicate ##INFO attribute %q", key)
		}
		seen[key] = true
		pos = skipAttributeSpace(line, pos+keyLen+1, end)
		from, to, next, quoted, err := attributeValue(line, pos, end)
		if err != nil {
			return InfoDeclaration{}, fmt.Errorf("##INFO %s: %w", key, err)
		}
		value := line[from:to]
		switch key {
		case "ID":
			d.ID, d.idFrom, d.idTo = value, from, to
		case "Type":
			d.Type = value
		case "Number":
			d.Number = value
		case "Description":
			if !quoted {
				return InfoDeclaration{}, fmt.Errorf("##INFO Description must be quoted")
			}
		}
		if next == end {
			break
		}
		if line[next] != ',' {
			return InfoDeclaration{}, fmt.Errorf("expected comma after ##INFO attribute %q", key)
		}
		pos = next + 1
	}
	if d.ID == "" || d.Type == "" || d.Number == "" || !seen["Description"] {
		return InfoDeclaration{}, fmt.Errorf("##INFO requires ID, Type, Number and Description")
	}
	return d, nil
}

// skipAttributeSpace 跳过空格和制表符，返回下一个要检查的位置。
func skipAttributeSpace(line string, pos, end int) int {
	for pos < end && (line[pos] == ' ' || line[pos] == '\t') {
		pos++
	}
	return pos
}

// attributeValue 找到等号后面的值，记下值的范围、是否带引号和接着读的位置。
// 例如 Description="a,b" 的值是 a,b，读完整个引号后才找下一个逗号。
func attributeValue(line string, pos, end int) (from, to, next int, quoted bool, err error) {
	// 引号内的逗号是普通文字。遇到反斜杠就跳过紧跟的字符，
	// 避免把描述中的 \" 当作结束引号。
	if pos < end && line[pos] == '"' {
		for i := pos + 1; i < end; i++ {
			switch line[i] {
			case '\\':
				i++
			case '"':
				return pos + 1, i, skipAttributeSpace(line, i+1, end), true, nil
			}
		}
		return 0, 0, 0, false, fmt.Errorf("unclosed quote")
	}
	next = pos
	for next < end && line[next] != ',' {
		if strings.ContainsRune("\"<>", rune(line[next])) {
			return 0, 0, 0, false, fmt.Errorf("invalid unquoted value")
		}
		next++
	}
	value := strings.TrimRight(line[pos:next], " \t")
	if value == "" {
		return 0, 0, 0, false, fmt.Errorf("empty value")
	}
	return pos, pos + len(value), next, false, nil
}
