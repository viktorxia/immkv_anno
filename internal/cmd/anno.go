package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/viktorxia/immkv_anno/internal/anno"
	"github.com/viktorxia/immkv_anno/internal/config"
	"github.com/viktorxia/immkv_anno/internal/meta"
	"github.com/viktorxia/immkv_anno/internal/vcfio"
)

// runAnno 检查配置和查询头，执行注释并在成功后发布输出。
func runAnno(cmd *cobra.Command, args []string) (err error) {
	if len(args) != 0 {
		return argumentError(fmt.Errorf("anno does not take positional arguments"))
	}
	paths := make(map[string]string)
	for _, name := range []string{"c", "i", "o", "O"} {
		value, err := required(cmd, name)
		if err != nil {
			return err
		}
		paths[name] = value
	}
	format := paths["O"]
	threads, _ := cmd.Flags().GetInt("t")
	level, _ := cmd.Flags().GetInt("compress-level")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	if (format != "v" && format != "z") || threads < 1 || threads > 32 || level < 1 || level > 9 || (format == "v" && cmd.Flags().Changed("compress-level")) {
		return argumentError(fmt.Errorf("expected -O v or z, -t 1–32, and --compress-level 1–9 only with -O z"))
	}
	started := time.Now()
	ctx, cancel, commit, stop := annotationContext(cmd.Context())
	defer func() { // 先处理剩余信号，再判断要返回的退出码。
		stop()
		if sig, ok := errors.AsType[interrupted](context.Cause(ctx)); ok {
			if _, alreadyReported := errors.AsType[interrupted](err); !alreadyReported {
				err = errors.Join(sig, err)
			}
		}
	}()
	cfg, err := config.Load(paths["c"])
	if err != nil {
		return err
	}
	in, err := vcfio.OpenInput(paths["i"])
	if err != nil {
		return err
	}
	inputOpen := true
	defer func() { // 正常路径会在提交之前关闭输入。
		if inputOpen {
			err = errors.Join(err, in.Close())
		}
	}()
	h, err := meta.ReadHeader(in.Reader)
	if err != nil {
		return fmt.Errorf("%s: %w", paths["i"], err)
	}
	keys := make(map[string]bool, len(h.Info))
	for key := range h.Info {
		keys[key] = true
	}
	libs, err := anno.Select(cfg, keys)
	if err != nil {
		return err
	}
	fields := make([][]string, len(cfg.Databases))
	for i, db := range cfg.Databases {
		fields[i] = db.Fields
	}
	streams, err := anno.OpenStreams(libs, fields, threads)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, anno.CloseStreams(streams)) }() // 失败时也关闭已打开的库。
	target, err := vcfio.CheckTarget(paths["o"])
	if err != nil {
		return err
	}
	log := cmd.ErrOrStderr()
	if dryRun {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		fmt.Fprintf(log, "dry run: %s -> %s (%s, format=%s, workers=%d, compression_level=%d)\n", paths["i"], target.Path, target.Description(), format, threads, level)
		for _, lib := range libs {
			var names []string
			for _, field := range lib.Fields {
				names = append(names, field.OutputKey)
			}
			fmt.Fprintf(log, "library %s: %s\n", lib.Meta.Path, strings.Join(names, ", "))
		}
		return nil
	}
	out, err := target.Open(ctx, format, level, threads)
	if err != nil {
		return err
	}
	defer func() { // 先唤醒可能正在等管道的写入，再清理未发布的输出。
		if err != nil {
			cancel(err)
		}
		err = errors.Join(err, out.Close())
	}()
	for i, line := range h.Lines {
		if i == len(h.Lines)-1 {
			for _, lib := range libs {
				for _, field := range lib.Fields {
					name := lib.Meta.Schema[field.Column].Name
					if _, err := fmt.Fprintln(out.Writer, lib.Meta.Header.Info[name].WithID(field.OutputKey)); err != nil {
						return err
					}
				}
			}
		}
		if _, err := fmt.Fprintln(out.Writer, line); err != nil {
			return err
		}
	}
	stats, err := anno.Pipeline(ctx, cancel, in.Reader, out.Writer, libs, streams, threads, len(h.Lines))
	if err != nil {
		return fmt.Errorf("annotation of %s: %w", paths["i"], err)
	}
	closeErr := errors.Join(in.Close(), anno.CloseStreams(streams))
	inputOpen, streams = false, nil
	if closeErr != nil {
		return closeErr
	}
	var timing *vcfio.PublishTiming
	if enabled, _ := cmd.Flags().GetBool("timing"); enabled {
		timing = &vcfio.PublishTiming{}
	}
	if err := out.Publish(commit, timing); err != nil {
		return err
	}
	elapsed := time.Since(started)
	if timing != nil {
		fmt.Fprintf(log, "write_ready=%s file_sync=%s\n", timing.ReadyAt.Sub(started).Round(time.Microsecond), timing.Sync.Round(time.Microsecond))
	}
	percent := 0.0
	if stats.Lines > 0 {
		percent = 100 * float64(stats.Hits) / float64(stats.Lines)
	}
	fmt.Fprintf(log, "rows=%d hits=%d (%.2f%%) annotated=%d multi_alt=%d elapsed=%s\n", stats.Lines, stats.Hits, percent, stats.Annotated, stats.MultiALT, elapsed.Round(time.Millisecond))
	if stats.MultiALT != 0 {
		fmt.Fprintln(log, "split multi-ALT rows with bcftools norm -m -any before annotation")
	}
	return nil
}

// annotationContext 让信号取消和最终提交互斥；提交后不撤回成品。
func annotationContext(parent context.Context) (context.Context, context.CancelCauseFunc, func(func() error) error, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	finished := make(chan struct{})
	type request struct {
		publish func() error
		result  chan error
	}
	requests := make(chan request)
	// 由同一个工作者处理信号和提交，避免两边同时修改结果。
	go func() {
		defer close(finished)
		published := false
		// 提交或退出前先处理已经排队的信号。
		checkSignal := func() {
			select {
			case sig := <-signals:
				if !published {
					cancel(interrupted{sig.(syscall.Signal)})
				}
			default:
			}
		}
		for {
			select {
			case sig := <-signals:
				if !published {
					cancel(interrupted{sig.(syscall.Signal)})
				}
			case req := <-requests:
				checkSignal()
				err := context.Cause(ctx)
				if err == nil {
					err = req.publish()
					published = err == nil
				}
				req.result <- err
			case <-done:
				checkSignal()
				return
			}
		}
	}()
	// 交给信号接收者提交，并等它返回最终结果。
	commit := func(publish func() error) error {
		result := make(chan error, 1)
		requests <- request{publish, result}
		return <-result
	}
	// 命令结束后注销信号监听，等待接收者退出。
	stop := func() {
		signal.Stop(signals)
		close(done)
		<-finished
		cancel(nil)
	}
	return ctx, cancel, commit, stop
}
