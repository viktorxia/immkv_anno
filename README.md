# immkv_anno

`immkv_anno` 是基于 [immkv v0.0.9](https://github.com/viktorxia/immkv/tree/v0.0.9) 的变异注释命令行工具。它将参考 VCF 的 INFO 字段预先建成不可变的库，供后续批量注释和点查复用。匹配依据是染色体、位置、REF 和 ALT；参考和查询数据须使用同一参考组装及一致的等位基因表示。工具不会转换参考组装或自动规范化等位基因。

## 编译

在仓库根目录使用 Go 1.26 或更新版本编译：

```sh
./build.sh
bin/immkv_anno --version
bin/immkv_anno --help
```

构建产物为 `bin/immkv_anno`。`CGO_ENABLED=1 ./build.sh` 需要 C 编译器，可启用 immkv 库内的 `libzstd` 压缩和解压路径；`CGO_ENABLED=0 ./build.sh` 可构建纯 Go 版本。VCF 输入的 gzip/BGZF 解压和输出的 BGZF 压缩均使用 Go 实现。

## 快速开始

假设当前目录有一个包含 `AF` 和 `AN` 表头声明的 BGZF 参考文件 `reference.vcf.gz`，以及待注释文件 `query.vcf.gz`。先建库并检查字段：

```sh
bin/immkv_anno build -o reference.lib -f AF,AN reference.vcf.gz
bin/immkv_anno info reference.lib
```

在当前目录使用以下 `anno.json` 配置，将两个字段输出为 `ref_AF` 和 `ref_AN`：

```json
{
  "databases": [
    {
      "path": "reference.lib",
      "prefix": "ref",
      "fields": ["AF", "AN"]
    }
  ]
}
```

```sh
bin/immkv_anno get -c anno.json -q chr1:1000 --json
bin/immkv_anno anno -c anno.json -i query.vcf.gz -o annotated.vcf.gz -O z -t 4 --dry-run
bin/immkv_anno anno -c anno.json -i query.vcf.gz -o annotated.vcf.gz -O z -t 4 --timing
```

## 子命令

四个子命令均支持 `-h` / `--help` 和 `--version`。

### `build`：从参考 VCF 建库

```text
immkv_anno build -o <库目录> [-f <字段1,字段2>] [--pack-kb <N>] <源VCF>...
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `<源VCF>...` | 是 | 一个或多个普通文件。`.gz` / `.bgz` 文件须使用 BGZF 压缩；其他后缀须为未压缩 VCF。不支持 BCF 和标准输入。 |
| `-o <库目录>` | 是 | 要创建的库目录。即使是空目录，也不能已经存在。 |
| `-f <字段列表>` | 否 | 逗号分隔的 INFO 字段名，无空格、无重复；每个字段都须在源 VCF 表头声明。省略时选择所有 INFO 字段，库内字段按源表头声明顺序排列。 |
| `--pack-kb <N>` | 否 | 默认 `-1`：按记录值独立成帧，样本充足时训练 zstd 字典，适合 SSD 上的稀疏查询。`0` 使用引擎默认的 64 KiB 打包；正整数指定打包帧的目标未压缩大小（KiB）。 |

省略 `--pack-kb` 时，如果样本无法形成有效的 zstd 字典，程序会在标准错误提示并用 64 KiB 打包重试。显式指定 `--pack-kb -1` 时，字典训练错误会直接报告。

单文件可以包含多条染色体；同一染色体的数据须连续，位置非递减。传多个文件时，每个文件须只包含一条受支持的染色体，各文件的染色体不得重复，`##fileformat` 及 `##INFO` 声明须一致。

支持 `Flag` 的 `Number=0`，以及 `Integer`、`Float`、`String` 的 `Number=1/A/.`。`Integer` 和 `Float` 还支持 `Number=R/G`，由引擎投影到单 ALT；`String` 的 `Number=R/G` 不支持。源文件有不支持的字段时，用 `-f` 选出需要且受支持的字段。

建库成功会在库目录写入 `immkv_anno.build.json`。移动或复制整个库时一并保留该文件；查询数值 `Number=R/G` 字段时，程序会核对它与库清单是否匹配。

### `info`：查看库信息

```text
immkv_anno info [--json] <库目录>
```

必须传入一个库目录。默认输出文本概览、各染色体分片的记录数和文件大小、字段清单，以及数值 R/G 投影状态。`--json` 将结果以 JSON 输出到标准输出，字段列表中的 `name` 可直接用作配置里的 `fields` 和 `aliases` 的源字段名。

### `get`：按位置或等位基因查询

```text
immkv_anno get -c <配置.json> -q <chr:pos[:ref:alt]> [--json]
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `-c <配置.json>` | 是 | 指定查哪些库、返回哪些字段。格式见下文。 |
| `-q <查询>` | 是 | `chr1:1000` 查询该 1-based 位置的所有已收录等位基因；`chr1:1000:A:G` 只精确匹配这对 REF/ALT。精确查询只接收单个 ALT。 |
| `--json` | 否 | 输出 JSON 数组，每条记录含 `chrom`、`pos`、`ref`、`alt`、`info`。默认每条命中输出一行 `REF>ALT`，后接制表符和 INFO 文本。 |

没有命中仍返回成功，标准错误会显示 `no hit`；文本模式不输出数据行，JSON 模式输出 `[]`。

### `anno`：批量注释 VCF

```text
immkv_anno anno -c <配置.json> -i <输入VCF> -o <输出路径> -O <v|z> [-t <N>] [--compress-level <N>] [--dry-run] [--timing]
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `-c <配置.json>` | 是 | 指定注释库、字段和输出命名。 |
| `-i <输入VCF>` | 是 | 普通文件，支持未压缩 VCF、普通 gzip 和 BGZF，按文件内容识别。不支持 BCF 或用 `-` 读取标准输入。 |
| `-o <输出路径>` | 是 | 新 VCF 文件路径，父目录须存在。已有普通文件不会被覆盖。也可写 `/dev/null` 或 Linux 上的已有 FIFO；不支持用 `-` 输出到标准输出。 |
| `-O <v\|z>` | 是 | `v` 输出未压缩 VCF；`z` 输出 BGZF。输出格式由这个参数决定。 |
| `-t <N>` | 否 | 工作线程数，范围 `1–32`，默认 `1`。 |
| `--compress-level <N>` | 否 | BGZF 压缩级别，范围 `1–9`，默认 `1`。仅可在 `-O z` 时显式指定。 |
| `--dry-run` | 否 | 检查配置、库、输入表头及输出类型，打印计划，不处理完整数据行，也不写输出。 |
| `--timing` | 否 | 在标准错误额外输出 `write_ready`（从启动到写完缓冲输出）和 `file_sync`（普通文件最终刷盘耗时；直写目标为零）。 |

受支持染色体上的查询记录须按染色体自然顺序、位置非递减排列。未命中、未知 contig 和多 ALT 行保留且不追加注释；要给多 ALT 行注释，可先用 `bcftools norm -m -any` 拆分，并保证拆分后仍有序。输出保留输入行顺序，仅追加选中的 INFO 声明和命中后有值的 INFO 字段。

写普通文件时，程序先写同目录的临时文件，完成写入及同步后再发布成品。默认运行摘要在标准错误中报告处理行数、命中数、实际追加注释的行数、多 ALT 行数和耗时。

## `-c`：注释配置

`get` 和 `anno` 使用相同的 UTF-8 JSON 格式。顶层必须是包含非空 `databases` 数组的对象，键名区分大小写。配置拒绝未知键、重复键、`null`、注释和尾随逗号。

| 每个库的键 | 必填 | 说明 |
| --- | --- | --- |
| `path` | 是 | 库目录。绝对路径可在任意工作目录使用；相对路径以启动命令时的工作目录为基准。 |
| `prefix` | 否 | 普通输出名为 `prefix_原字段名`；省略或填空字符串则保留原字段名。非空前缀仅允许 ASCII 字母、数字、下划线和点，首尾不能是下划线。 |
| `fields` | 否 | 按数组顺序选库中的原字段名。省略或填 `[]` 表示按库字段顺序全选。字段名区分大小写，不能重复。 |
| `aliases` | 否 | 从已选原字段名到完整输出 INFO 名的映射。别名替代整个输出名，程序不会再给它加前缀。 |

以下配置先从 gnomAD 库输出 `population_af` 和 `gnomad_AN`，再从 ClinVar 库输出 `clinvar_CLNSIG`：

```json
{
  "databases": [
    {
      "path": "/data/libs/gnomad",
      "prefix": "gnomad",
      "fields": ["AF", "AN"],
      "aliases": {"AF": "population_af"}
    },
    {
      "path": "/data/libs/clinvar",
      "prefix": "clinvar",
      "fields": ["CLNSIG"]
    }
  ]
}
```

最终输出名必须匹配 `[A-Za-z_][A-Za-z0-9_.]*`，也允许特例 `1000G`，并且在所有选中字段中唯一。`anno` 还会检查查询 VCF 中已有的 INFO 名，发现冲突时停止。若旧库的数值 `Number=R/G` 字段缺少可验证的建库来源，用 `fields` 排除这些字段，或用当前 CLI 从源 VCF 重建。

更多实现约定见 [v1 设计文档](docs/v1-design-re3.md)。

## 许可证

本项目采用 [PolyForm Noncommercial License 1.0.0](LICENSE)，详见 `LICENSE`。

Copyright (c) 2026 Tian Xia.
