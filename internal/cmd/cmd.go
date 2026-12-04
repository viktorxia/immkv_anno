package cmd

import (
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/viktorxia/immkv_anno/internal/config"
)

type usageError struct{ error }

// argumentError 把错误标记为参数错误，命令会以状态码 2 退出。
func argumentError(err error) error { return usageError{err} }

type interrupted struct{ signal syscall.Signal }

// Error 报告触发取消的信号。
func (e interrupted) Error() string { return "interrupted by " + e.signal.String() }

// newRootCommand 登记程序支持的子命令，以及每个命令能接收的选项。
func newRootCommand() *cobra.Command {
	// 版本号随程序一起编译进来；没有版本号时显示 (devel)。
	version := "(devel)"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	root := &cobra.Command{
		Use:           "immkv_anno",
		Short:         "Annotate VCF files with immkv libraries",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		// 没有子命令时，可以查看版本；其他情况下提示用户选择命令。
		RunE: func(cmd *cobra.Command, _ []string) error {
			showVersion, err := cmd.Flags().GetBool("version")
			if err != nil {
				return err
			}
			if showVersion {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), cmd.Name(), version)
				return err
			}
			fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
			return argumentError(errors.New("a command is required"))
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	// 在根命令上登记一次，四个子命令也能使用 --version。
	root.PersistentFlags().Bool("version", false, "Print the program version")
	root.SetVersionTemplate("immkv_anno {{.Version}}\n")

	build := subcommand("build [flags] <source.vcf>...", "Build an annotation library", version, runBuild)
	build.Flags().StringP("o", "o", "", "Output library directory (required)")
	build.Flags().StringP("f", "f", "", "Comma-separated INFO fields to include")
	build.Flags().Int("pack-kb", 0, "Value pack size in KiB (0 uses the engine default, -1 for one frame per value)")

	anno := subcommand("anno [flags]", "Annotate a VCF file", version, runAnno)
	anno.Flags().StringP("c", "c", "", "Annotation config path (required)")
	anno.Flags().StringP("i", "i", "", "Input VCF path (required)")
	anno.Flags().StringP("o", "o", "", "Output VCF path (required)")
	anno.Flags().StringP("O", "O", "", "Output format: v for VCF, z for BGZF (required)")
	anno.Flags().Int("compress-level", 1, "BGZF compression level (1-9)")
	anno.Flags().IntP("t", "t", 1, "Worker count (1-32)")
	anno.Flags().Bool("dry-run", false, "Validate inputs and print the plan")
	anno.Flags().Bool("timing", false, "Report time to finish writing and time spent syncing regular file output")

	info := subcommand("info [flags] <library>", "Inspect library metadata", version, runInfo)
	info.Flags().Bool("json", false, "Output JSON")

	get := subcommand("get [flags]", "Query a variant or position", version, runGet)
	get.Flags().StringP("c", "c", "", "Annotation config path (required)")
	get.Flags().StringP("q", "q", "", "Query as chr:pos[:ref:alt] (required)")
	get.Flags().Bool("json", false, "Output JSON")

	root.AddCommand(build, anno, info, get)
	return root
}

type runError struct{ error }

// Unwrap 保留原始错误，退出时仍能识别取消和配置错误。
func (e runError) Unwrap() error { return e.error }

// subcommand 登记子命令，并区分 Cobra 自己的解析错误和执行错误。
func subcommand(use, short, version string, run func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:     use,
		Short:   short,
		Version: version,
		// Cobra 先处理帮助和版本，只有真正执行命令才调用 run。
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := run(cmd, args); err != nil {
				return runError{err}
			}
			return nil
		},
	}
}

// required 读取必填选项，拒绝用 - 表示标准输入或输出。
func required(cmd *cobra.Command, name string) (string, error) {
	value, _ := cmd.Flags().GetString(name)
	if value == "" || value == "-" {
		return "", argumentError(fmt.Errorf("-%s requires a value other than '-'", name))
	}
	return value, nil
}

// Run 执行命令。返回 0 表示成功，1 表示执行失败，2 表示命令或选项写错。
func Run(args []string, stdout, stderr io.Writer) int {
	root := newRootCommand()
	if args == nil {
		// 明确传入空列表，否则 Cobra 会去读启动程序时的参数。
		args = []string{}
	}
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.Execute()
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "immkv_anno: %v\n", err)
	if sig, ok := errors.AsType[interrupted](err); ok {
		return 128 + int(sig.signal)
	}
	if _, invalid := errors.AsType[usageError](err); invalid || errors.Is(err, config.ErrInvalid) {
		return 2
	}
	if _, failed := errors.AsType[runError](err); failed {
		return 1
	}
	return 2
}
