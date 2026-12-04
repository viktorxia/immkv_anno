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

## 实例：用 gnomAD Genomes 注释 HG001

下面用 **gnomAD Genomes v2.1.1（GRCh37）** 的 22 个常染色体 BGZF VCF，从建库开始注释 **HG001（NA12878）**。假设参考文件放在 `data/gnomad/`，文件名形如 `gnomad.genomes.r2.1.1.sites.1.vcf.bgz`；查询文件是同一组装、已拆成单 ALT 并按染色体和位置排序的 `data/hg001.grch37.split.vcf.gz`。以下命令均从仓库根目录运行。`.vcf.bgz` 和 BGZF 压缩的 `.vcf.gz` 都可以建库；不需要传 `.tbi` 索引。

**1. 一次传入所有染色体 VCF，构建一个库。** Shell 展开文件名通配符，把各文件作为独立参数交给 `build`。这里选 `AC`、`AN`、`AF` 三个原始 INFO 字段：

```sh
bin/immkv_anno build -o gnomad-genomes-v2.1.1.lib -f AC,AN,AF data/gnomad/gnomad.genomes.r2.1.1.sites.*.vcf.bgz
```

**2. 查看库收录了什么。** 在输出末尾的字段表里，从 `name` 列取 `AC`、`AN`、`AF`，用来写配置：

```sh
bin/immkv_anno info gnomad-genomes-v2.1.1.lib
```

**3. 写 `anno.json`，决定这次输出哪些字段、各叫什么。** 这里从三个已入库字段中选 `AF` 和 `AN`；用 `aliases` 把 `AF` 命名为 `gnomad_global_af`，`AN` 沿用前缀规则，输出为 `gnomad_AN`。`AC` 仍在库里，下次可在配置里选回来：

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

**4. 先点查一条，再预检和批量注释。** 三条命令共用同一份配置：

```sh
bin/immkv_anno get -c anno.json -q chr1:720240:T:C --json
bin/immkv_anno anno -c anno.json -i data/hg001.grch37.split.vcf.gz -o hg001.gnomad.vcf.gz -O z -t 4 --dry-run
bin/immkv_anno anno -c anno.json -i data/hg001.grch37.split.vcf.gz -o hg001.gnomad.vcf.gz -O z -t 4 --timing
```

## 子命令

四个子命令均支持 `-h` / `--help` 和 `--version`。

| 要做什么 | 用哪个命令 |
| --- | --- |
| 手上是参考 VCF，还没有库 | `build`：决定哪些 INFO 字段进库。 |
| 手上已有库，不知道收录了哪些字段 | `info`：查原始字段名、类型和数量，再据此填写 `-c`。 |
| 想核对某个位置或某个具体变异 | `get`：按 `-c` 查库，直接看返回的字段和值。 |
| 要注释整份 VCF | `anno`：用同一份 `-c` 生成带注释的 VCF。 |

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

省略 `--pack-kb` 时，如果字典训练报告没有字面量或没有可用序列，程序会在标准错误提示并用 64 KiB 打包重试一次。显式指定 `--pack-kb -1` 时，字典训练错误会直接报告。

单文件可以包含多条染色体；同一染色体的数据须连续，位置非递减。传多个文件时，每个文件须只包含一条受支持的染色体，各文件的染色体不得重复，`##fileformat` 及 `##INFO` 声明须一致。

```sh
# 只用 chr1 和 chr2 试建，显式选择 64 KiB 打包
bin/immkv_anno build -o gnomad-chr1-chr2.lib -f AC,AN,AF --pack-kb 0 data/gnomad/gnomad.genomes.r2.1.1.sites.1.vcf.bgz data/gnomad/gnomad.genomes.r2.1.1.sites.2.vcf.bgz
```

多文件建库不要求文件名按染色体排序，程序从数据行识别染色体，并按文件并行构建。文件名通配符应只匹配同一版参考数据的 VCF；不要把同一染色体的多个片段当成不同文件传入。CLI 没有建库用的 `-t` 参数；可通过 `GOMAXPROCS` 调整引擎的文件级并发。也可以只传一个染色体文件；此时库只覆盖该输入包含的记录。

`-f` 决定库里**存什么**；配置中的 `fields` 决定本次**查什么**。如果建库时没存 `AC`，之后不能靠配置把 `AC` 查出来。建库时写入原始字段名，输出前缀和别名留到查询时设置。同一份库可以配多份配置。

| 源 VCF 的 INFO `Type` | 接受的 `Number` | 如何保存 |
| --- | --- | --- |
| `Flag` | `0` | 只保存是否存在。 |
| `Integer`、`Float`、`String` | `1`、`A`、`.` | `1` 为单值；`A` 为每个 ALT 取对应值；`.` 为可变长度，例如数值列表。 |
| `Integer`、`Float` | `R`、`G` | 每个 ALT 各存一条记录。`R` 保留 REF 和当前 ALT 的值；`G` 仅保留由 REF 和当前 ALT 组成的基因型对应的值，不重新归一化。 |

`String` 的 `R/G`、`Character` 和固定 `Number=2` 等组合不收录。有这类声明的参考文件仍可建库，用 `-f` 显式选择支持的字段即可。参考记录若有多个 ALT，引擎会为每个可入库的 ALT 单独建键；这和 `anno` 对查询文件中的多 ALT 行原样保留是两回事。

建库成功会在库目录写入 `immkv_anno.build.json`。移动或复制整个库时一并保留该文件；查询数值 `Number=R/G` 字段时，程序会核对它与库清单是否匹配。

### `info`：查看库信息

```text
immkv_anno info [--json] <库目录>
```

必须传入一个库目录。默认输出文本概览、各染色体分片的记录数和文件大小、字段清单，以及数值 R/G 投影状态。`--json` 将结果以 JSON 输出到标准输出，字段列表中的 `name` 可直接用作配置里的 `fields` 和 `aliases` 的源字段名。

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

| 列 | 怎么读 |
| --- | --- |
| `column` | 库内从 `0` 开始的列号。配置用 `name`，不填列号。 |
| `name` | 库中的原始 INFO ID。此例在 `fields` 写 `"AF"`，在 `aliases` 的左边也写 `"AF"`。 |
| `type` | 值类型，如 `Float`、`Integer`、`String` 或 `Flag`。 |
| `number` | 源 VCF 声明的 `Number`，如 `A` 表示每个 ALT 一个值。 |
| `query_limit` | `-` 表示这里没有额外限制；`rebuild or exclude using fields` 表示数值 R/G 的建库来源未验证；`exclude using fields` 表示该 String R/G 字段不能用于查询。 |

在 JSON 输出中，对应字段清单是 `fields[]`，每项含 `column`、`name`、`type`、`number`；数值 R/G 的来源状态另见 `numeric_rg_projection`。`verified` 表示来源记录与库清单匹配；`unverified` 表示库里有数值 R/G，但来源未能验证；`not_applicable` 表示没有数值 R/G 字段。`info` 可以检查这些库的结构和字段表，但不会扫描所有记录。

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

位置查询从所有配置库收集 REF/ALT，去重后按 REF、ALT 排序。相同变异可带回多个库的字段；缺失字段省略，命中但没有可输出值时 `info` 为 `{}`。JSON 中 Flag 为 `true`，数值列表为数组、其中的缺失元素为 `null`，String 仍是一个字符串。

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
| `-t <N>` | 否 | 并发参数，范围 `1–32`，默认 `1`。控制引擎批查的解压并发、格式化 worker 和 BGZF 写入并发；不等于整个进程的线程数。 |
| `--compress-level <N>` | 否 | BGZF 压缩级别，范围 `1–9`，默认 `1`。仅可在 `-O z` 时显式指定。 |
| `--dry-run` | 否 | 检查配置、库、输入表头及输出类型，打印计划，不处理完整数据行，也不写输出。 |
| `--timing` | 否 | 在标准错误额外输出 `write_ready`（从启动到写完缓冲输出）和 `file_sync`（普通文件最终刷盘耗时；直写目标为零）。 |

```sh
# 需要普通文本时改用 -O v
bin/immkv_anno anno -c anno.json -i data/hg001.grch37.split.vcf.gz -o hg001.gnomad.vcf -O v
```

查询记录按 `1 … 22, X, Y, M/MT` 的自然顺序排列，染色体内位置非递减；例如 `chr2` 在 `chr10` 前。`1` 和 `chr1` 匹配同一染色体，REF 和 ALT 则按字节精确匹配。未命中、未知 contig 和多 ALT 行保留且不追加注释；要给多 ALT 行注释，可先用 `bcftools norm -m -any -Oz -o query.split.vcf.gz query.vcf.gz` 拆分，并保证拆分后仍有序。

例如查询中的 `chr1:720240:T:C` 已有 `DP=12`，命中后其 INFO 可变为 `DP=12;gnomad_global_af=0.977076;gnomad_AN=31364`。原 INFO 是 `.` 或空串时直接写入新字段；缺失的注释字段不写。新 `##INFO` 声明放在 `#CHROM` 之前，输入的数据行顺序、其他列以及 FORMAT 和样本内容都保留。

写普通文件时，程序先写同目录的临时文件，完成写入及同步后再发布成品。默认运行摘要在标准错误中报告处理行数、命中数、实际追加注释的行数、多 ALT 行数和耗时。

`hits` 统计至少命中一个库的行，`annotated` 统计实际追加字段的行；如果命中记录的所选字段全都缺失，前者增加，后者不增加。`--dry-run` 不扫描数据行，因此不保证输入有序，也不能发现只出现在数据行中的 INFO 冲突。

## `-c`：注释配置

`get` 和 `anno` 使用相同的 UTF-8 JSON 格式。顶层必须是包含非空 `databases` 数组的对象，键名区分大小写。配置拒绝未知键、重复键、`null`、注释和尾随逗号。

| 每个库的键 | 必填 | 说明 |
| --- | --- | --- |
| `path` | 是 | 库目录。绝对路径可在任意工作目录使用；相对路径以启动命令时的工作目录为基准。 |
| `prefix` | 否 | 普通输出名为 `prefix_原字段名`；省略或填空字符串则保留原字段名。非空前缀仅允许 ASCII 字母、数字、下划线和点，首尾不能是下划线。 |
| `fields` | 否 | 按数组顺序选库中的原字段名。省略或填 `[]` 表示按库字段顺序全选。字段名区分大小写，不能重复。 |
| `aliases` | 否 | 从已选原字段名到完整输出 INFO 名的映射。别名替代整个输出名，程序不会再给它加前缀。 |

### 从字段表写配置

对前面建好的 gnomAD 库，下面每行都是 `databases` 数组中的**一个对象**。按你想要的输出选择一种：

| 需求 | 库配置对象 | 输出字段 |
| --- | --- | --- |
| 全选，保留原名 | `{"path":"gnomad-genomes-v2.1.1.lib"}` | `AC`、`AN`、`AF`（库顺序） |
| 全选，统一加前缀 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":[]}` | `gnomad_AC`、`gnomad_AN`、`gnomad_AF` |
| 只取两列，按指定顺序输出 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":["AF","AN"]}` | `gnomad_AF`、`gnomad_AN` |
| 只给一个字段改名 | `{"path":"gnomad-genomes-v2.1.1.lib","prefix":"gnomad","fields":["AF","AN"],"aliases":{"AF":"gnomad_global_af"}}` | `gnomad_global_af`、`gnomad_AN` |

**先选列，再定名字。** `fields` 和 `aliases` 的键都从 `info` 的 `name` 列抄原名，如 `AF`。`aliases` 的值才是最终名字：上例不会产生 `gnomad_gnomad_global_af`；没有别名的字段仍按 `prefix` 处理。`aliases` 不会自动选列：若 `fields` 只有 `["AN"]`，就不能再给 `AF` 配别名。省略 `fields` 或写 `[]` 都是全选；只想从多个字段中排除一个时，须把想保留的字段列出来。

### 一次查多个库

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

VCF 的新增声明和 INFO 字段按 `databases` 顺序、再按各库的选列顺序写出。某个库未命中时，仍可输出其他库命中的字段。`get --json` 用对象表示 `info`，不要依赖 JSON 对象的键顺序。

### 配置报错怎么改

| 问题 | 怎么改 |
| --- | --- |
| `fields` 中的 `gnomad_AF` 找不到 | 用 `info` 查库中是否有原名 `AF`。前缀和别名都只影响输出。 |
| `aliases` 的源字段未选中 | 将原名加入 `fields`，或删掉对应别名。 |
| 两个库都输出 `AF`，或两个字段用了同一个别名 | 用不同的 `prefix` 或不同的最终别名。输出名必须在所有已选字段中唯一。 |
| `anno` 提示与输入 VCF 的 INFO 撞名 | 改前缀或别名。表头冲突可用 `--dry-run` 查出；只出现在数据行里的冲突须实际读取该行才会发现。 |
| 输出名非法 | 最终名字须匹配 `[A-Za-z_][A-Za-z0-9_.]*`，也允许特例 `1000G`。例如 `AF-global` 非法，`AF_global` 合法。 |
| 配置文件找到了，库路径却打不开 | 相对 `path` 从运行命令的工作目录解析；它不会相对 `anno.json` 所在目录自动拼接。 |
| 旧库选到来源未验证的数值 `Number=R/G` | 用 `fields` 明确列出其余字段，或从源 VCF 重建。String R/G 只能排除。 |

更多实现约定见 [v1 设计文档](docs/v1-design-re3.md)。

## 许可证

本项目采用 [PolyForm Noncommercial License 1.0.0](LICENSE)，详见 `LICENSE`。

Copyright (c) 2026 Tian Xia.
