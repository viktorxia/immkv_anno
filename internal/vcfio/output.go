package vcfio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/biogo/hts/bgzf"
)

type Target struct {
	Path string
	info os.FileInfo
}

// CheckTarget 检查目标类型；这个步骤不打开文件写入。
func CheckTarget(path string) (Target, error) {
	target := Target{Path: path}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return target, nil
	}
	if err != nil {
		return Target{}, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		st, err = os.Stat(path)
		if err != nil {
			return Target{}, err
		}
	}
	if st.Mode()&os.ModeCharDevice == 0 && (st.Mode()&os.ModeNamedPipe == 0 || !supportsFIFO) {
		return Target{}, fmt.Errorf("%s: existing output is not a supported character device or FIFO", path)
	}
	target.info = st
	return target, nil
}

// Description 说明输出会直接写入，还是写好后再发布。
func (t Target) Description() string {
	if t.info != nil {
		return "direct write"
	}
	return "publish new file"
}

type Output struct {
	Writer       io.Writer
	file         *os.File
	target, temp string
	finish       func() error
	compressed   *bgzfOutput
}

type bgzfOutput struct {
	writer *bgzf.Writer
	sink   *outputSink
}

type outputSink struct {
	mu  sync.Mutex
	dst io.Writer
	err error
}

// Write 记住底层错误，让压缩器继续收完队列，避免关闭时卡住。
func (s *outputSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dst != nil && s.err == nil {
		n, err := s.dst.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		s.err = err
	}
	return len(p), nil
}

// Write 把数据交给压缩器，并传回已经发生的底层写入错误。
func (b *bgzfOutput) Write(p []byte) (int, error) {
	n, err := b.writer.Write(p)
	b.sink.mu.Lock()
	defer b.sink.mu.Unlock()
	return n, errors.Join(err, b.sink.err)
}

// finish 等压缩队列全部写完，再报告底层写入错误。
func (b *bgzfOutput) finish() error {
	err := b.writer.Close()
	b.sink.mu.Lock()
	defer b.sink.mu.Unlock()
	return errors.Join(err, b.sink.err)
}

// discard 停止写入底层文件，把剩余压缩结果丢弃。
func (b *bgzfOutput) discard() {
	b.sink.mu.Lock()
	b.sink.dst = nil
	b.sink.mu.Unlock()
	_ = b.writer.Close()
}

// Open 创建本次输出用的临时文件，或打开已核对过的设备。
func (t Target) Open(ctx context.Context, format string, level, threads int) (_ *Output, err error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	o := &Output{target: t.Path}
	var writer io.Writer
	if t.info == nil {
		tmp := fmt.Sprintf("%s.tmp.%d", t.Path, os.Getpid())
		o.file, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
		if err != nil {
			return nil, err
		}
		o.temp = tmp
		writer = o.file
	} else {
		o.file, writer, err = t.openDirect(ctx)
		if err != nil {
			return nil, err
		}
	}
	defer func() { // 初始化失败时归还本次打开的文件。
		if err != nil {
			err = errors.Join(err, o.Close())
		}
	}()
	if format == "z" {
		sink := &outputSink{dst: writer}
		bg, err := bgzf.NewWriterLevel(sink, level, threads)
		if err != nil {
			return nil, err
		}
		o.compressed = &bgzfOutput{writer: bg, sink: sink}
		o.Writer, o.finish = o.compressed, o.compressed.finish
	} else {
		buf := bufio.NewWriterSize(writer, 64<<10)
		o.Writer, o.finish = buf, buf.Flush
	}
	return o, nil
}

type PublishTiming struct {
	ReadyAt time.Time
	Sync    time.Duration
}

// Publish 写完压缩或文本缓冲，再关闭文件并发布正式路径。
// commit 负责让取消和最终提交按顺序判定。
func (o *Output) Publish(commit func(func() error) error, timing *PublishTiming) error {
	err := o.finish()
	o.compressed = nil
	if err != nil {
		return err
	}
	if timing != nil {
		timing.ReadyAt = time.Now()
	}
	if o.temp != "" {
		err := o.file.Sync()
		if timing != nil {
			timing.Sync = time.Since(timing.ReadyAt)
		}
		if err != nil {
			return err
		}
	}
	err = o.file.Close()
	o.file = nil
	if err != nil {
		return err
	}
	if o.temp == "" {
		return commit(func() error { return nil }) // 直写已结束，只需确认没有取消。
	}
	if err := commit(func() error { return os.Link(o.temp, o.target) }); err != nil {
		return err
	}
	err = os.Remove(o.temp)
	if err != nil {
		err = fmt.Errorf("%s: published, but temporary file cleanup failed: %w", o.target, err)
	}
	o.temp = ""
	return err
}

// Close 关闭本次输出；没有发布的临时文件会被删除。
func (o *Output) Close() error {
	var err error
	if o.file != nil {
		if o.compressed != nil {
			o.compressed.discard()
			o.compressed = nil
		}
		err = o.file.Close()
		o.file = nil
	}
	if o.temp != "" {
		err = errors.Join(err, os.Remove(o.temp))
		o.temp = ""
	}
	return err
}

// checkDirect 核对打开的对象仍是预检时看到的设备或管道。
func (t Target) checkDirect(file *os.File) error {
	st, err := file.Stat()
	if err != nil {
		return err
	}
	if st.Mode().Type() != t.info.Mode().Type() || !os.SameFile(st, t.info) {
		return fmt.Errorf("%s: output target changed after validation", t.Path)
	}
	return nil
}
