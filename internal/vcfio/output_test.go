package vcfio

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPublishKeepsExistingFile 检查别人抢先创建目标时，发布不会覆盖它。
func TestPublishKeepsExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.vcf")
	output := openTestOutput(t, path)
	if err := os.WriteFile(path, []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	temp := output.temp
	if err := output.Publish(performCommit, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish: %v, want file-exists error", err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "first\n" {
		t.Fatalf("destination: %q, %v", data, err)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file was not cleaned up: %v", err)
	}
}

// TestPublishReportsCleanupFailure 模拟发布后删除临时链接失败，检查成品仍可读取。
func TestPublishReportsCleanupFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.vcf")
	output := openTestOutput(t, path)
	temp := output.temp
	// 用非空目录挡住清理，让测试不依赖当前用户的文件权限。
	err := output.Publish(func(publish func() error) error {
		if err := publish(); err != nil {
			return err
		}
		if err := os.Remove(temp); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(temp, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(temp, "keep"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		return nil
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "published, but temporary file cleanup failed") {
		t.Fatalf("publish: %v, want cleanup error", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new\n" {
		t.Fatalf("destination: %q, %v", data, err)
	}
}

// openTestOutput 写入一段测试文本，并安排测试结束时关闭输出。
func openTestOutput(t *testing.T, path string) *Output {
	t.Helper()
	target, err := CheckTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	output, err := target.Open(context.Background(), "v", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 即使检查中途失败，也要清理临时文件。
	t.Cleanup(func() {
		if err := output.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := io.WriteString(output.Writer, "new\n"); err != nil {
		t.Fatal(err)
	}
	return output
}

// performCommit 直接执行提交，测试不需要监听系统信号。
func performCommit(publish func() error) error { return publish() }
