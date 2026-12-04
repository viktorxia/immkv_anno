package cmd

import (
	"errors"
	"fmt"
	"io"
	"runtime/debug"

	"github.com/spf13/cobra"
)

var errNotImplemented = errors.New("not implemented")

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
			return errors.New("a command is required")
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	// 在根命令上登记一次，四个子命令也能使用 --version。
	root.PersistentFlags().Bool("version", false, "Print the program version")
	root.SetVersionTemplate("immkv_anno {{.Version}}\n")

	build := placeholder("build [flags] <source.vcf>...", "Build an annotation library", version)
	build.Flags().StringP("o", "o", "", "Output library directory (required)")
	build.Flags().StringP("f", "f", "", "Comma-separated INFO fields to include")
	build.Flags().Int("pack-kb", 0, "Value pack size in KiB (0 uses the engine default, -1 for one frame per value)")

	anno := placeholder("anno [flags]", "Annotate a VCF file", version)
	anno.Flags().StringP("c", "c", "", "Annotation config path (required)")
	anno.Flags().StringP("i", "i", "", "Input VCF path (required)")
	anno.Flags().StringP("o", "o", "", "Output VCF path (required)")
	anno.Flags().StringP("O", "O", "", "Output format: v for VCF, z for BGZF (required)")
	anno.Flags().Int("compress-level", 1, "BGZF compression level (1-9)")
	anno.Flags().IntP("t", "t", 1, "Worker count (1-32)")
	anno.Flags().Bool("dry-run", false, "Validate inputs and print the plan")

	info := placeholder("info [flags] <library>", "Inspect library metadata", version)
	info.Flags().Bool("json", false, "Output JSON")

	get := placeholder("get [flags]", "Query a variant or position", version)
	get.Flags().StringP("c", "c", "", "Annotation config path (required)")
	get.Flags().StringP("q", "q", "", "Query as chr:pos[:ref:alt] (required)")
	get.Flags().Bool("json", false, "Output JSON")

	root.AddCommand(build, anno, info, get)
	return root
}

// placeholder 创建一个可以查看帮助和版本、暂时不能执行实际工作的子命令。
func placeholder(use, short, version string) *cobra.Command {
	// 让 Cobra 先处理帮助、版本和选项。真正执行命令时才提示尚未实现。
	return &cobra.Command{
		Use:     use,
		Short:   short,
		Version: version,
		// 直接运行这条命令时，告诉用户它还没实现。
		RunE: func(cmd *cobra.Command, _ []string) error {
			return fmt.Errorf("%s is %w", cmd.Name(), errNotImplemented)
		},
	}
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
	if errors.Is(err, errNotImplemented) {
		return 1
	}
	return 2
}
