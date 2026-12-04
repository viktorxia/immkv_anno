package vcfio

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const MaxLine = 64 << 20

const (
	Plain = iota
	Gzip
	BGZF
)

var bgzfEOF = []byte{31, 139, 8, 4, 0, 0, 0, 0, 0, 255, 6, 0, 66, 67, 2, 0, 27, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0}

type Input struct {
	Reader *bufio.Reader
	File   *os.File
	Kind   int
	gzip   *gzip.Reader
}

// OpenInput 识别输入格式，返回可以继续读表头和数据的读取器。
func OpenInput(path string) (_ *Input, err error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	in := &Input{File: f}
	defer func() { // 探测失败时关闭已经打开的文件。
		if err != nil {
			err = fmt.Errorf("%s: %w", path, errors.Join(err, in.Close()))
		}
	}()
	// 保留探测时预读的字节，交给同一个读取器继续使用。
	r := bufio.NewReaderSize(f, 65536+12)
	in.Reader = r
	magic, _ := r.Peek(2)
	if bytes.Equal(magic, []byte{31, 139}) {
		h, err := r.Peek(10)
		if err != nil {
			return nil, fmt.Errorf("incomplete gzip header: %w", err)
		}
		if h[2] != 8 {
			return nil, fmt.Errorf("invalid gzip compression method")
		}
		in.Kind = Gzip
		if h[3]&4 != 0 {
			extra, err := r.Peek(12)
			if err != nil {
				return nil, err
			}
			h, err = r.Peek(12 + int(binary.LittleEndian.Uint16(extra[10:])))
			if err != nil {
				return nil, err
			}
			size, err := blockSize(h[12:])
			if err != nil {
				return nil, fmt.Errorf("BGZF offset 0: %w", err)
			}
			if size != 0 {
				in.Kind = BGZF
			}
		}
		if in.Kind == BGZF {
			var tail [28]byte
			if st.Size() < 28 {
				return nil, fmt.Errorf("missing BGZF EOF marker")
			}
			if _, err := f.ReadAt(tail[:], st.Size()-28); err != nil {
				return nil, err
			}
			if !bytes.Equal(tail[:], bgzfEOF) {
				return nil, fmt.Errorf("missing BGZF EOF marker at offset %d", st.Size()-28)
			}
			// 解压读取器每次只交付一个成员，探测时不需要扫描剩余成员。
			in.Reader = bufio.NewReaderSize(&bgzfReader{source: r}, 64<<10)
		} else {
			gz, err := gzip.NewReader(r)
			if err != nil {
				return nil, err
			}
			in.gzip = gz
			in.Reader = bufio.NewReader(gz)
		}
	}
	magic, err = in.Reader.Peek(5)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if bytes.Equal(magic, []byte("BCF\x02\x02")) {
		return nil, fmt.Errorf("BCF is not supported; use bcftools view to convert it to VCF")
	}
	return in, nil
}

// Close 关闭解压器和输入文件。
func (in *Input) Close() error {
	var err error
	if in.gzip != nil {
		err = in.gzip.Close()
	}
	return errors.Join(err, in.File.Close())
}

// blockSize 从 gzip 附加区找出唯一的 BC，并返回压缩成员总长度。
func blockSize(extra []byte) (int, error) {
	size := 0
	for len(extra) > 0 {
		if len(extra) < 4 {
			return 0, fmt.Errorf("truncated gzip extra subfield")
		}
		n := int(binary.LittleEndian.Uint16(extra[2:4]))
		if n > len(extra)-4 {
			return 0, fmt.Errorf("truncated gzip extra subfield value")
		}
		if extra[0] == 'B' && extra[1] == 'C' {
			if n != 2 || size != 0 {
				return 0, fmt.Errorf("invalid or duplicate BGZF BC subfield")
			}
			size = int(binary.LittleEndian.Uint16(extra[4:6])) + 1
		}
		extra = extra[4+n:]
	}
	return size, nil
}

type bgzfReader struct {
	source     *bufio.Reader
	offset     int64
	data       []byte
	done       bool
	compressed bytes.Reader
	gzip       gzip.Reader
	decoded    [65537]byte
}

// Read 交付当前成员的数据，读完后才检查下一个成员。
func (r *bgzfReader) Read(p []byte) (int, error) {
	for len(r.data) == 0 && !r.done {
		if err := r.readBlock(); err != nil {
			return 0, fmt.Errorf("BGZF offset %d: %w", r.offset, err)
		}
	}
	if r.done {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// readBlock 按 BC 指示的长度读取一个成员，验证 gzip 校验值和边界。
func (r *bgzfReader) readBlock() error {
	h, err := r.source.Peek(12)
	if err != nil {
		return fmt.Errorf("missing or incomplete BGZF member: %v", err)
	}
	if h[0] != 31 || h[1] != 139 || h[2] != 8 || h[3]&4 == 0 || h[3]&0xe0 != 0 {
		return fmt.Errorf("invalid BGZF member header")
	}
	headerLen := 12 + int(binary.LittleEndian.Uint16(h[10:12]))
	h, err = r.source.Peek(headerLen)
	if err != nil {
		return fmt.Errorf("incomplete BGZF extra field: %v", err)
	}
	size, err := blockSize(h[12:])
	if err != nil {
		return err
	}
	if size < headerLen+10 {
		return fmt.Errorf("invalid BGZF BSIZE %d", size)
	}
	member, err := r.source.Peek(size)
	if err != nil {
		return fmt.Errorf("incomplete BGZF member: %v", err)
	}
	if bytes.Equal(member, bgzfEOF) {
		_, _ = r.source.Discard(size)
		if _, err := r.source.Peek(1); err != io.EOF {
			return fmt.Errorf("expected physical EOF after BGZF EOF marker (read error: %v)", err)
		}
		r.done = true
		return nil
	}
	// 复用解压器和缓冲，不必为每个成员重新申请内存。
	r.compressed.Reset(member)
	if err := r.gzip.Reset(&r.compressed); err != nil {
		return err
	}
	r.gzip.Multistream(false)
	n := 0
	// 只有 gzip 自己返回 EOF 才表示校验完成，截断不能当成正常结束。
	for n < len(r.decoded) {
		count, err := r.gzip.Read(r.decoded[n:])
		n += count
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if n > 65536 || r.compressed.Len() != 0 {
		return fmt.Errorf("BGZF member exceeds 64 KiB or has trailing bytes")
	}
	_, _ = r.source.Discard(size)
	r.offset += int64(size)
	r.data = r.decoded[:n]
	return nil
}

// ReadLine 读取一行数据，接受 LF、CRLF 和没有换行的末行。
func ReadLine(r *bufio.Reader) (string, error) {
	var line strings.Builder
	for {
		part, err := r.ReadSlice('\n')
		if line.Len()+len(part) > MaxLine+2 {
			return "", fmt.Errorf("VCF line exceeds 64 MiB")
		}
		switch err {
		case bufio.ErrBufferFull:
			line.Write(part)
			continue
		case nil:
			part = part[:len(part)-1]
		case io.EOF:
			if len(part)+line.Len() == 0 {
				return "", io.EOF
			}
		default:
			return "", err
		}
		if err == nil {
			if len(part) == 0 && line.Len() != 0 {
				text := strings.TrimSuffix(line.String(), "\r")
				if len(text) > MaxLine {
					return "", fmt.Errorf("VCF line exceeds 64 MiB")
				}
				return text, nil
			}
			part = bytes.TrimSuffix(part, []byte{'\r'})
		}
		if line.Len()+len(part) > MaxLine {
			return "", fmt.Errorf("VCF line exceeds 64 MiB")
		}
		if line.Len() == 0 {
			return string(part), nil
		}
		line.Write(part)
		return line.String(), nil
	}
}

// ParsePos 只接受十进制数字，且不能超过 uint32 的范围。
func ParsePos(text string) (uint32, error) {
	for _, c := range text {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid POS %q", text)
		}
	}
	n, err := strconv.ParseUint(text, 10, 32)
	return uint32(n), err
}
