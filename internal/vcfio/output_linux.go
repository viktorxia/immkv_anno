package vcfio

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const supportsFIFO = true

// openDirect 用非阻塞方式打开目标，管道没有读端时可取消等待。
func (t Target) openDirect(ctx context.Context) (*os.File, io.Writer, error) {
	fifo := t.info.Mode()&os.ModeNamedPipe != 0
	for {
		if err := context.Cause(ctx); err != nil {
			return nil, nil, err
		}
		fd, err := unix.Open(t.Path, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if fifo && err == unix.ENXIO {
			select {
			case <-ctx.Done():
			case <-time.After(25 * time.Millisecond):
			}
			continue
		}
		if err != nil {
			return nil, nil, &os.PathError{Op: "open", Path: t.Path, Err: err}
		}
		f := os.NewFile(uintptr(fd), t.Path)
		if err := t.checkDirect(f); err != nil {
			return nil, nil, errors.Join(err, f.Close())
		}
		if fifo {
			return f, fifoWriter{ctx, fd}, nil
		}
		if err := unix.SetNonblock(fd, false); err != nil {
			return nil, nil, errors.Join(err, f.Close())
		}
		return f, f, nil
	}
}

type fifoWriter struct {
	ctx context.Context
	fd  int
}

// Write 写满这段数据；管道已满时短暂等待，并检查是否取消。
func (w fifoWriter) Write(p []byte) (written int, err error) {
	for len(p) != 0 {
		if err := context.Cause(w.ctx); err != nil {
			return written, err
		}
		n, err := unix.Write(w.fd, p)
		switch err {
		case nil:
			if n == 0 {
				return written, io.ErrShortWrite
			}
			written += n
			p = p[n:]
		case unix.EINTR:
		case unix.EAGAIN:
			poll := [1]unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLOUT}}
			if _, err := unix.Poll(poll[:], 25); err != nil && err != unix.EINTR {
				return written, err
			}
		default:
			return written, err
		}
	}
	return written, nil
}
