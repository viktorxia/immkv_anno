# immkv_anno

`immkv_anno` 使用 [immkv](https://github.com/viktorxia/immkv) 将参考 VCF 的 INFO 字段建成库，供批量注释和单点查询使用。

**版本号：** `immkv_anno` 与 `immkv` 的版本号数字部分保持一致。`immkv_anno` 的预发布版本可以带 `-rc.1` 等后缀。

## 编译

在仓库根目录使用 Go 1.26 或更新版本编译：

```sh
./build.sh
bin/immkv_anno --version
```

<details>
<summary>CGO 与纯 Go 构建</summary>

`CGO_ENABLED=1 ./build.sh` 需要 C 编译器，可启用 immkv 库内的 `libzstd` 压缩和解压路径；`CGO_ENABLED=0 ./build.sh` 可构建纯 Go 版本。VCF 输入的 gzip/BGZF 解压和输出的 BGZF 压缩均使用 Go 实现。

</details>

## 输入 VCF 要求

- **参考组装：** 参考和查询 VCF 必须使用同一参考组装（如 GRCh37）。程序不检查组装版本，也不转换坐标。
- **染色体名：** 支持 `1`–`22`、`X`、`Y`、`M` / `MT`，可带 `chr` 或 `CHR` 前缀。`1` 和 `chr1` 等价，`chrM` 和 `MT` 等价。
- **等位基因：** `REF` 和 `ALT` 按字节匹配，区分大小写。如需规范化，请在建库和注释前处理。

| 用途 | 输入文件 | 输入顺序 |
| --- | --- | --- |
| `build`：参考 VCF | `.gz` 或 `.bgz` 文件须为 BGZF；其他后缀须为未压缩 VCF。 | 单文件中，同一染色体的可入库记录须连续，`POS` 不能倒退；染色体块的先后不限。多文件建库时，每个文件须对应不同的受支持染色体，且文件内 `POS` 不能倒退；文件参数的先后不限。 |
| `anno`：查询 VCF | 未压缩、普通 gzip 或 BGZF VCF，按内容识别。 | 输入中的受支持染色体须按 `1, 2, …, 22, X, Y, M/MT` 排列，染色体内按 `POS` 升序排列，允许相同位置。 |

`anno` 不会自动排序。遇到乱序时报告行号并退出；成功时保留输入行序。多 ALT 查询行保留，但不加注释。要注释这些行，可先拆成单 ALT，再检查顺序：

```sh
bcftools norm -m -any -Oz -o query.split.vcf.gz query.vcf.gz
```

参考 VCF 的多 ALT 行可以直接建库，每个可入库的 ALT 生成一条记录。

<details>
<summary>表头、压缩完整性和其他校验</summary>

- 输入须为普通文件，支持 VCF 4.1–4.3。不接受 BCF、标准输入或输入 FIFO。首行须声明 `##fileformat`；列标题须以制表符分隔，前八列依次为 `#CHROM`、`POS`、`ID`、`REF`、`ALT`、`QUAL`、`FILTER`、`INFO`，可以带 FORMAT 和样本列。
- BGZF 文件必须有标准 EOF 块。`build` 在建库前完整检查 BGZF；`anno` 在读取过程中检查各块。`anno --dry-run` 会检查表头和 BGZF 尾标记，但不扫描数据行，无法确认排序或整个压缩流是否完整。
- 多文件建库时，各输入的 `##fileformat` 和全部 `##INFO` 声明（包括顺序）须一致。每个输入至少要产出一条库记录。`REF=.`、空 ALT、以 `<`、`*`、`.` 开头的 ALT 和含 `[` 或 `]` 的断点 ALT 不入库。
- 未知 contig（如 `chrUn_*`）：单文件建库时跳过，多文件建库时报错；`anno` 原样保留，并在排序检查中跳过。受支持染色体上的多 ALT 行仍须有序。同一位置的记录可按任意 REF、ALT 顺序排列。
- `anno` 要求数据行至少八列，`CHROM`、`REF`、`ALT` 非空且不含 NUL，`POS` 为十进制无符号 32 位整数（允许 `0`）。CLI 读取的单行内容和累计表头最多各 64 MiB；输出数据行也有 64 MiB 上限。

</details>

## 实例：用 gnomAD Genomes 注释 HG001

下面用 **gnomAD Genomes v2.1.1（GRCh37）** 注释 **HG001（NA12878）**。命令从仓库根目录运行，示例假定参考 VCF 在 `data/gnomad/`，查询文件为 `data/hg001.grch37.split.vcf.gz`。

**1. 建库。** 把 22 个常染色体 VCF 一次传给 `build`，收录 `AC`（ALT 计数）、`AN`（总等位基因数）和 `AF`（ALT 频率）。不需要 `.tbi` 索引。

```sh
bin/immkv_anno build -o gnomad-genomes-v2.1.1.lib -f AC,AN,AF data/gnomad/gnomad.genomes.r2.1.1.sites.*.vcf.bgz
```

**2. 查看字段。** `info` 输出末尾是字段表。配置中的字段名取自 `name` 列。

```sh
bin/immkv_anno info gnomad-genomes-v2.1.1.lib
```

**3. 写配置。** 在 `anno.json` 中选 `AF` 和 `AN`。`AF` 使用别名 `gnomad_global_af`；`AN` 使用前缀，输出为 `gnomad_AN`。

```json
{
  "databases": [
    {
      "path": "gnomad-genomes-v2.1.1.lib",
      "prefix": "gnomad",
      "fields": ["AF", "AN"],
      "aliases": {"AF": "gnomad_global_af"}
    }
  ]
}
```

**4. 点查并注释。** 先查一个已知变异，再用同一份配置注释 HG001。示例查询 VCF 已拆成单 ALT 并提前排好序；核对自己的文件时，见[输入 VCF 要求](#输入-vcf-要求)。

```sh
bin/immkv_anno get -c anno.json -q chr1:720240:T:C --json
bin/immkv_anno anno -c anno.json -i data/hg001.grch37.split.vcf.gz -o hg001.gnomad.vcf.gz -O z -t 4
```

成功后得到压缩 VCF `hg001.gnomad.vcf.gz`。想先看看会输出哪些字段，可以给这条 `anno` 命令加 `--dry-run`。

## 子命令

四个子命令均支持 `-h` / `--help` 和 `--version`。

### `build`：从参考 VCF 建库

用 `-o` 指定尚不存在的库目录，用 `-f` 选择入库字段。之后可用配置里的 `fields` 从库中选取本次需要的字段。

<details>
<summary>build 参数、输入要求和支持的字段类型</summary>

```text
immkv_anno build -o <库目录> [-f <字段1,字段2>] [--pack-kb <N>] <源VCF>...
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `<源VCF>...` | 是 | 一个或多个普通文件。`.gz` / `.bgz` 文件须使用 BGZF 压缩；其他后缀须为未压缩 VCF。不支持 BCF 和标准输入。 |
| `-o <库目录>` | 是 | 要创建的库目录。即使是空目录，也不能已经存在。 |
| `-f <字段列表>` | 否 | 逗号分隔的 INFO 字段名，无空格、无重复；每个字段都须在源 VCF 表头声明。省略时选择所有 INFO 字段，库内字段按源表头声明顺序排列。 |
| `--pack-kb <N>` | 否 | 默认 `-1`：按记录值独立成帧，样本充足时训练 zstd 字典，适合 SSD 上的稀疏查询。`0` 使用引擎默认的 64 KiB 打包；正整数指定打包帧的目标未压缩大小（KiB）。 |

省略 `--pack-kb` 时，如果字典训练报告没有字面量或没有可用序列，程序会在标准错误提示并用 64 KiB 打包重试一次。显式指定 `--pack-kb -1` 时，字典训练错误会直接报告。

```sh
# 只用 chr1 和 chr2 试建，显式选择 64 KiB 打包
bin/immkv_anno build -o gnomad-chr1-chr2.lib -f AC,AN,AF --pack-kb 0 data/gnomad/gnomad.genomes.r2.1.1.sites.1.vcf.bgz data/gnomad/gnomad.genomes.r2.1.1.sites.2.vcf.bgz
```

多文件建库按文件并行，可用 `GOMAXPROCS` 调整并发。建库保留原字段名；查询时用配置指定前缀和别名。

| 源 VCF 的 INFO `Type` | 接受的 `Number` | 如何保存 |
| --- | --- | --- |
| `Flag` | `0` | 只保存是否存在。 |
| `Integer`、`Float`、`String` | `1`、`A`、`.` | `1` 为单值；`A` 为每个 ALT 取对应值；`.` 为可变长度，例如数值列表。 |
| `Integer`、`Float` | `R`、`G` | 每个 ALT 各存一条记录。`R` 保留 REF 和当前 ALT 的值；`G` 仅保留由 REF 和当前 ALT 组成的基因型对应的值，不重新归一化。 |

源 VCF 含有不支持的字段（如 `String` 的 `R/G`、`Character` 或 `Number=2`）时，用 `-f` 列出要收录的字段。

建库成功会在库目录写入 `immkv_anno.build.json`。移动或复制整个库时一并保留该文件；查询数值 `Number=R/G` 字段时，程序会核对它与库清单是否匹配。

</details>

### `info`：查看库信息

```text
immkv_anno info [--json] <库目录>
```

传入一个库目录。默认以文本显示分片的记录数、文件大小、字段表和数值 `R/G` 的来源状态；加 `--json` 可输出 JSON。

```sh
bin/immkv_anno info gnomad-genomes-v2.1.1.lib
bin/immkv_anno info --json gnomad-genomes-v2.1.1.lib
```

上面构建的 gnomAD 库会在文本输出最后列出这张**字段表**：

```text
column  name  type     number  query_limit
0       AC    Integer  A       -
1       AN    Integer  1       -
2       AF    Float    A       -
```

| 列 | 含义 |
| --- | --- |
| `column` | 库内从 `0` 开始的列号。配置用 `name`，不填列号。 |
| `name` | 库中的原始 INFO ID，例如 `AF`。用于填写 `fields` 的元素和 `aliases` 的键。 |
| `type` | 值类型，如 `Float`、`Integer`、`String` 或 `Flag`。 |
| `number` | 源 VCF 声明的 `Number`，如 `A` 表示每个 ALT 一个值。 |
| `query_limit` | `-` 表示这里没有额外限制；`rebuild or exclude using fields` 表示数值 R/G 的建库来源未验证；`exclude using fields` 表示该 String R/G 字段不能用于查询。 |

<details>
<summary>info 的 JSON 字段和 R/G 校验状态</summary>

在 JSON 输出中，对应字段清单是 `fields[]`，每项含 `column`、`name`、`type`、`number`；数值 R/G 的来源状态另见 `numeric_rg_projection`。`verified` 表示来源记录与库清单匹配；`unverified` 表示库里有数值 R/G，但来源未能验证；`not_applicable` 表示没有数值 R/G 字段。`info` 可以检查这些库的结构和字段表，但不会扫描所有记录。

</details>

### `get`：按位置或等位基因查询

```text
immkv_anno get -c <配置.json> -q <chr:pos[:ref:alt]> [--json]
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `-c <配置.json>` | 是 | 指定查哪些库、返回哪些字段。格式见下文。 |
| `-q <查询>` | 是 | `chr1:720240` 查询该 VCF 位置的所有已收录等位基因；`chr1:720240:T:C` 只精确匹配这对 REF/ALT。直接用 VCF 的 POS，不减 1。精确查询只接收单个 ALT。 |
| `--json` | 否 | 输出 JSON 数组，每条记录含 `chrom`、`pos`、`ref`、`alt`、`info`。默认每条命中输出一行 `REF>ALT`，后接制表符和 INFO 文本。 |

没有命中仍返回成功，标准错误会显示 `no hit`；文本模式不输出数据行，JSON 模式输出 `[]`。

```sh
# 看这个位置收录了哪些等位基因
bin/immkv_anno get -c anno.json -q chr1:720240
# 只查 T>C，并返回机器可读的结果
bin/immkv_anno get -c anno.json -q chr1:720240:T:C --json
```

用上面的 gnomAD 配置，精确查询返回：

```json
[{"chrom":"chr1","pos":720240,"ref":"T","alt":"C","info":{"gnomad_AN":31364,"gnomad_global_af":0.977076}}]
```

<details>
<summary>get 的多库查询与缺失值</summary>

位置查询从所有配置库收集 REF/ALT，去重后按 REF、ALT 排序。相同变异可带回多个库的字段；缺失字段省略，命中但没有可输出值时 `info` 为 `{}`。JSON 中 Flag 为 `true`，数值列表为数组、其中的缺失元素为 `null`，String 仍是一个字符串。

</details>

### `anno`：批量注释 VCF

查询 VCF 须满足上面的[输入 VCF 要求](#输入-vcf-要求)。未命中的行保留，不追加注释。

<details>
<summary>anno 参数、输出行为和计时</summary>

```text
immkv_anno anno -c <配置.json> -i <输入VCF> -o <输出路径> -O <v|z> [-t <N>] [--compress-level <N>] [--dry-run] [--timing]
```

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `-c <配置.json>` | 是 | 指定注释库、字段和输出命名。 |
| `-i <输入VCF>` | 是 | 普通文件，支持未压缩 VCF、普通 gzip 和 BGZF，按文件内容识别。不支持 BCF 或用 `-` 读取标准输入。 |
| `-o <输出路径>` | 是 | 新 VCF 文件路径，父目录须存在。已有普通文件不会被覆盖。也可写 `/dev/null` 或 Linux 上的已有 FIFO；不支持用 `-` 输出到标准输出。 |
| `-O <v\|z>` | 是 | `v` 输出未压缩 VCF；`z` 输出 BGZF。输出格式由这个参数决定。 |
| `-t <N>` | 否 | 并发参数，范围 `1–32`，默认 `1`。控制引擎批查的解压并发、格式化 worker 和 BGZF 写入并发；不等于整个进程的线程数。 |
| `--compress-level <N>` | 否 | BGZF 压缩级别，范围 `1–9`，默认 `1`。仅可在 `-O z` 时显式指定。 |
| `--dry-run` | 否 | 检查配置、库、输入表头及输出类型，打印计划，不处理完整数据行，也不写输出。 |
| `--timing` | 否 | 在标准错误额外输出 `write_ready`（从启动到写完缓冲输出）和 `file_sync`（普通文件最终刷盘耗时；直写目标为零）。 |

```sh
# 需要普通文本时改用 -O v
bin/immkv_anno anno -c anno.json -i data/hg001.grch37.split.vcf.gz -o hg001.gnomad.vcf -O v
```

例如查询中的 `chr1:720240:T:C` 已有 `DP=12`，命中后其 INFO 可变为 `DP=12;gnomad_global_af=0.977076;gnomad_AN=31364`。原 INFO 是 `.` 或空串时直接写入新字段；缺失的注释字段不写。新 `##INFO` 声明放在 `#CHROM` 之前，输入的数据行顺序、其他列以及 FORMAT 和样本内容都保留。

普通文件先写入同目录的临时文件，同步完成后才出现在目标路径。运行摘要写到标准错误，包含处理行数、命中数、注释行数、多 ALT 行数和耗时。

`hits` 统计至少命中一个库的行，`annotated` 统计实际追加字段的行；如果命中记录的所选字段全都缺失，前者增加，后者不增加。`--dry-run` 不扫描数据行，因此不保证输入有序，也不能发现只出现在数据行中的 INFO 冲突。

</details>

## `-c`：注释配置

`get` 和 `anno` 共用同一份 JSON 配置。`databases` 里每个对象对应一个库，至少要填一个。

| 每个库的键 | 必填 | 说明 |
| --- | --- | --- |
| `path` | 是 | 库目录。相对路径从启动命令的工作目录解析。 |
| `prefix` | 否 | 给没有别名的字段加前缀，例如 `gnomad` 让 `AF` 输出为 `gnomad_AF`。省略或写 `""` 则不加前缀。 |
| `fields` | 否 | 按数组顺序选库中的原字段名。省略或填 `[]` 表示按库字段顺序全选。字段名区分大小写，不能重复。 |
| `aliases` | 否 | 给已选字段指定完整输出名。键用库中原名，值用最终名称，例如 `{"AF":"gnomad_global_af"}`。有别名的字段不加前缀。 |

<details>
<summary>全选、选列和单字段改名的写法</summary>

下表每行是一个可放入 `databases` 数组的 gnomAD 库配置。

| 需求 | 库配置对象 | 输出字段 |
| --- | --- | --- |
| 全选，保留原名 | `{"path":"gnomad-genomes-v2.1.1.lib"}` | `AC`、`AN`、`AF`（库顺序） |
| 全选，统一加前缀 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":[]}` | `gnomad_AC`、`gnomad_AN`、`gnomad_AF` |
| 只取两列，按指定顺序输出 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":["AF","AN"]}` | `gnomad_AF`、`gnomad_AN` |
| 只给一个字段改名 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":["AF","AN"],"aliases":{"AF":"gnomad_global_af"}}` | `gnomad_global_af`、`gnomad_AN` |

若 `fields` 只有 `["AN"]`，给 `AF` 配别名会报错。要排除字段，在 `fields` 中列出要保留的字段。

</details>

<details>
<summary>一次查多个库</summary>

假设另有一个同为 GRCh37、也收录 `AF` 的人群频率库 `cohort-grch37.lib`。以下配置可用 `-c` 一起查询，输出 `gnomad_global_af`、`gnomad_AN` 和 `cohort_AF`：

```json
{
  "databases": [
    {
      "path": "gnomad-genomes-v2.1.1.lib",
      "prefix": "gnomad",
      "fields": ["AF", "AN"],
      "aliases": {"AF": "gnomad_global_af"}
    },
    {
      "path": "cohort-grch37.lib",
      "prefix": "cohort",
      "fields": ["AF"]
    }
  ]
}
```

VCF 的新增声明和 INFO 字段先按 `databases` 排列，再按各库的字段顺序排列。某个库未命中时，其他库的注释仍会写入。`get --json` 的 `info` 是无序对象。

</details>

<details>
<summary>配置校验和常见报错</summary>

配置须为 UTF-8 JSON，顶层是包含非空 `databases` 数组的对象。键名区分大小写；未知键、重复键、`null`、注释、尾随逗号和对象后的内容都会报错。非空 `prefix` 仅允许 ASCII 字母、数字、下划线和点，首尾不能是下划线；加前缀后的最终名称仍须通过 INFO ID 校验。

| 问题 | 怎么改 |
| --- | --- |
| `fields` 中的 `gnomad_AF` 找不到 | 用 `info` 查库中是否有原名 `AF`。前缀和别名都只影响输出。 |
| `aliases` 的源字段未选中 | 将原名加入 `fields`，或删掉对应别名。 |
| 两个库都输出 `AF`，或两个字段用了同一个别名 | 用不同的 `prefix` 或不同的最终别名。输出名必须在所有已选字段中唯一。 |
| 注释名与查询 VCF 的 INFO 重复 | 改前缀或别名。`--dry-run` 只检查表头冲突。 |
| 输出名非法 | 最终名字须匹配 `[A-Za-z_][A-Za-z0-9_.]*`，也允许特例 `1000G`。例如 `AF-global` 非法，`AF_global` 合法。 |
| 相对库路径找不到 | 从启动命令的目录解析 `path`，也可改用绝对路径。 |
| 旧库选到来源未验证的数值 `Number=R/G` | 用 `fields` 明确列出其余字段，或从源 VCF 重建。String R/G 只能排除。 |

</details>

更多实现约定见 [v1 设计文档](docs/v1-design-re3.md)。

## 许可证

本项目采用 [PolyForm Noncommercial License 1.0.0](LICENSE)，详见 `LICENSE`。

Copyright (c) 2026 Tian Xia.
