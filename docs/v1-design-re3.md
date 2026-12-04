# immkv_anno v1 设计文档（re3）

- 状态：v1 实现依据；功能和使用示例见 [README](../README.md)。
- 引擎基线：`github.com/viktorxia/immkv v0.0.9`（`617f258`）；Go 1.26，BGZF 写入依赖 `github.com/biogo/hts v1.4.5`。
- 前稿与审核：[re2 设计](v1-design-re2.md)、[re2 复审](v1-design-re2-review.md)。本文独立定义 v1 行为。

## 1. 目标与边界

`immkv_anno` 是面向人类基因组 VCF 的本地注释工具。参考库可达数百 GB，查询只触及少量坐标，且常只需要部分 INFO 字段。建库将 INFO 转成 typed record，并为每条染色体生成记录序和列存两种布局；批查由 `immkv` 按批次、选列和介质成本选路，CLI 负责元数据、VCF 读写和多库合并。

v1 提供 `build`、`anno`、`info` 和 `get`。不做 BCF 读写、区间注释、表达式过滤、外部排序、参考组装转换或变异规范化。输入和库必须使用同一参考组装和一致的等位基因表示；`VarKey` 不编码组装版本，REF/ALT 按字节匹配，大小写也必须一致。CLI 不根据 `##reference` 推断等价性。

保持三个已定行为：`anno` 的查询多 ALT 行用整列 ALT 匹配，不拆分，不注释；读到结构损坏的记录时，格式化阶段保留未捕获 panic（退出码 `2`）；`anno -o` 不覆盖已有普通文件。

发布固定依赖 `immkv v0.0.9`；本地联调可临时 `replace` 到 `../immkv`，发版不带本地替换。`BuildFromVCFs` 负责建库，`OpenStreaming` / `GetBatch` 负责批查，`OpenEager` / `DB.Get` / `DB.GetPrefix` 负责点查，`ReadSchema` / `ReadManifest` 提供库元数据。v1 无需改引擎源码；默认和 `CGO_ENABLED=0` 均须可构建与运行，不引入 htslib。

## 2. 命令行契约

```text
immkv_anno build -o <库目录> [-f <字段1,字段2>] [--pack-kb <N>] <源VCF>...
immkv_anno anno -c <anno.json> -i <查询VCF> -o <输出VCF> -O <v|z> [--compress-level <N>] [-t <N>] [--dry-run]
immkv_anno info [--json] <库目录>
immkv_anno get -c <anno.json> -q <chr:pos[:ref:alt]> [--json]
immkv_anno [<子命令>] --version
```

全局和各子命令支持 `-h` 与 `--version`。单独使用 `--version` 时向 stdout 打印程序版本并退出，无须提供子命令的其他参数。无 `annotate` 别名，不支持用 `-` 代表 stdin 或 stdout。`build`、`anno` 的进度与统计、所有诊断写 stderr；`info`、`get` 的结果写 stdout。

### 2.1 `build`

`-o` 必填，目录必须不存在（包括空目录）。传给 `immkv.BuildFromVCFs` 的 `prefix` 固定为空。省略 `-f` 表示选择全部 INFO；指定时仅接受逗号分隔的非空字段名，拒绝重复名与未声明字段。字段在盘上始终按源 `##INFO` 声明顺序。`--pack-kb` 默认 `-1`，每值独立成帧，由引擎在样本充足时训练 zstd 字典；显式传 `0` 使用引擎默认的 64 KiB 打包模式，正整数乘以 1024 后传给 `BuildOptions.PackTarget`；小于 `-1` 或乘法溢出是参数错误。无 `--force`、`-t` 或 `@文件`。

省略 `--pack-kb` 时，遇到样本无法形成有效字典的训练错误，CLI 在引擎清理失败产物后提示并使用 64 KiB 打包重试一次；显式指定 `-1` 时直接报告错误。

单文件可含多条染色体：同一染色体的可建库行须连续，块内 POS 非递减；同坐标内 REF/ALT 顺序任意，整个文件至少须产出一条库记录。多文件模式每个文件只允许一条染色体，第一条非空数据行须是 `immkv.ChromID` 认可的染色体，且每个文件至少须产出一条库记录；跨文件染色体不得重复，`##fileformat` 与全部 `##INFO` 声明（含顺序）须一致。CLI 按源文件大小降序提交，构建并行度沿用引擎，用户可用 `GOMAXPROCS` 控制。

未知 contig、`REF=.` 及无可建 ALT 的行不入库。空 ALT、以 `<`、`*`、`.` 开头的 ALT 和含 `[` 或 `]` 的 breakend 不建键；源行中每个可建 ALT 对应一条库记录。跳过的 ALT 仍参与 A/R/G 的源下标和长度计算。引擎不返回跳过行统计，`build` 不报告该计数。

创建输出目录前，CLI 检查源文件格式、表头、选列和 §3 的 BGZF 完整性。输入须为普通文件，`.gz` / `.bgz` 要求 BGZF，其他后缀要求纯文本；普通 gzip 只支持作 `anno` 输入。所选字段必须能映射到格式版本 3：`Integer`、`Float`、`String` 支持 `1/A/R/G/.`（String 的 R/G 另见 §4），`Flag` 要求 `Number=0`；`Character` 或固定 `Number=2` 等声明可以存在于源文件，但 v1 不收录，须用 `-f` 排除。CLI 不把不匹配的 `Type` / `Number` 默默改写为 Flag。

引擎独占创建 `-o`，直接写库。引擎返回错误时负责清理本次目录；引擎成功后由 CLI 写 §4 的构建来源文件，CLI 阶段失败则清理自己这次创建的库目录，并保留原始错误和清理错误。只有命令成功退出后才能开放库使用，构建期间不能替换源文件或改动输出目录；信号强制终止或断电可能留下待清理目录。已经存在的目录永远不由本次命令删除。

### 2.2 `anno` 与 `anno.json`

`-c`、`-i`、`-o`、`-O` 均必填。`-i` 按内容识别纯文本、BGZF 和普通 gzip；`-O v` 写纯文本，`-O z` 写 BGZF，不从输出后缀推断。仅 `-O z` 可指定 `--compress-level`（`1–9`，默认 `1`）。`-t` 默认 `1`，接受 `1–32`；控制每个库的 `StreamOptions.Threads`、格式化 worker 数及 BGZF 写入并发度，不代表总线程数。`--dry-run` 读取并校验配置、库结构、查询头和目标类型，执行启动期冲突检查，向 stderr 打印计划；不扫描数据行、不验证压缩流的剩余成员、不打开输出目标写入。BGZF 打开时仍检查物理尾标记。

```json
{
  "databases": [
    {
      "path": "/data/lib/gnomad",
      "prefix": "gnomad",
      "fields": ["AF", "AN", "AC"],
      "aliases": {"AF": "gnomad_af"}
    },
    {"path": "/data/lib/clinvar", "prefix": "clinvar"}
  ]
}
```

| 键 | 类型与规则 |
|---|---|
| `databases` | 必填非空对象数组；数组顺序即库段输出顺序。 |
| `path` | 必填非空字符串；相对路径按当前工作目录解析。 |
| `prefix` | 可选字符串；空串表示不加前缀；非空时必须匹配 `[A-Za-z0-9_.]+`，且首尾不能是 `_`。 |
| `fields` | 可选字符串数组；非空时按数组顺序输出，不允许空名、重复名或未知字段；省略或空数组表示按 schema 顺序全选。 |
| `aliases` | 可选字符串到字符串的对象；源名须在所选字段中，目标是完整输出名，不再叠加前缀。 |

JSON 必须是单个对象，拒绝未知键、重复键、大小写不符的结构键、任何位置的 `null` 及尾随内容。最终键取别名、`prefix + "_" + 源名` 或原名（按此优先级），并匹配 VCF 4.3 的 `^([A-Za-z_][0-9A-Za-z_.]*|1000G)$`。`get` 共享该配置。

启动期汇总并拒绝全部单库内、跨库和输入表头 INFO ID 冲突，报告键名及来源；`get` 只检查前两类。`anno` 运行时还逐行按分号和第一个等号识别原 INFO 键；即使未命中、未知 contig 或多 ALT，只要与计划写出的键碰撞就报行号和键名。`--dry-run` 只做表头级冲突检查。

### 2.3 `info`

检查库结构并展示所有分片，未确保 R/G 构建来源或含不支持的 String R/G 也可查看；显示其查询限制。文本依次输出库概览、按自然染色体序的分片及合计、按 schema 序的字段表。JSON 字段如下：

| 层级 | 字段 |
|---|---|
| 根 | `library`、`format`（`immkv-v003`）、`version`（`3`）、`build_id`、`schema_hash`、`bin_width`、`total_records`、`total_keys_bytes`、`total_vals_bytes`、`total_col_bytes`、`field_counts`（按四种 Type 计数）、`numeric_rg_projection`（`verified`、`unverified` 或 `not_applicable`） |
| `shards[]` | `chrom`（如 `chr1`）、`records`（manifest 的 `record_count`）、`keys_bytes`、`vals_bytes`、`col_bytes`、`non_finite_floats` |
| `fields[]` | `column`（零起）、`name`、`type`、`number` |

`verified` 指构建来源记录匹配，不代表扫描或验证过记录内容。仅 String R/G 时，`numeric_rg_projection` 为 `not_applicable`，字段表仍可见这些字段的 `Type` / `Number`。

### 2.4 `get`

`chr:pos:ref:alt` 通过 `DB.Get(VarKey)` 精确查询；`chr:pos` 通过 `DB.GetPrefix(PosKey)` 枚举各库该位置的 REF/ALT。染色体用 `immkv.ChromID` 解析；POS 按无符号十进制 `uint32` 解析，允许 `0`，与 `anno` 一致。精确查询拒绝空 REF/ALT、含 NUL 的等位基因和含逗号的 ALT。位置查询在回调内解析 `[cid][pos 大端 uint32][ref][0x00][alt]`，拒绝缺分隔字节、空 REF/ALT、含 NUL 或多 ALT 的键；需要保留的键或等位基因必须在回调内复制。将各库发现的 REF/ALT 去重，按 `(REF, ALT)` 字节序排序，再做逐库精确点查，以沿用 `DB.Get` 的重复键取首条语义。点查缓存固定 `cacheMB=0`。

文本每命中一个变异输出一行 `REF>ALT<TAB>key=value;FLAG`，无可输出字段时 INFO 写 `.`。JSON 返回 `[{"chrom":"chr1","pos":1000,"ref":"A","alt":"G","info":{"gnomad_af":0.2531}}]` 形状的数组；Flag 为 `true`，有值的数值数组为 JSON 数组，缺元素为 `null`，String 保留逗号和百分号转义、作为一个 JSON 字符串。非法 UTF-8 的 String 不能无损表示为 JSON，`--json` 遇到它报错。缺字段省略，全部缺失输出空对象。未命中时文本 stdout 为空或 JSON 输出 `[]`，stderr 打印 `no hit`，退出 `0`。用 `immkv.NewRecord` 完整校验值；坏记录作为普通运行错误。

## 3. VCF 输入与 BGZF 完整性

1. 共用带缓冲的输入探测。用 `Peek` 检查 gzip 魔数和压缩方法；读 `FEXTRA`、小端 `XLEN`，按子字段边界解析 `BC`（`SLEN=2`）识别 BGZF。后续读取接手同一缓冲读，避免丢掉已预读的文件头。检测原始输入或解压后首部的 `BCF\x02\x02`，提示用 `bcftools view` 转为 VCF。
2. BGZF 输入要求以标准 28 字节 EOF 块结束。使用 `ReadAt` 查尾标记只作打开时检查；完整读取时按成员边界验证全文件。读取每个成员的完整 gzip 头（含可选区）、唯一 `BC` 和 `BSIZE`；`BSIZE+1` 必须容得下完整头、DEFLATE 数据和 8 字节 gzip 尾部。每成员最多 64 KiB，按声明长度读足成员，并用 `compress/gzip` 的单成员模式验证 DEFLATE、CRC32 和 ISIZE；核对成员没有剩余字节、解压长度不超过 64 KiB。空数据成员可以通过，标准 EOF 块只能出现在物理末尾；其后有任何字节、提前遇到物理 EOF 或成员验证失败均报错，包含文件名和压缩偏移。只有验证到物理末尾才向 VCF 读取器报告正常 EOF。并发解压可在有界队列中实现，但成员结果须按物理顺序交付。
3. `build` 的 BGZF 预检完整走一遍成员验证并丢弃数据，随后引擎按原路径重读构建。额外的一遍读和解压是建库成本；源文件从预检到构建结束须保持不变，文件身份/大小/时间戳复查只用于发现常见替换，不能保证发现原地改写。`anno` 正常运行将验证与读取合为一遍；普通 gzip 则由标准库读到真实 EOF 并传播校验和、截断错误。
4. VCF 头要求首行是 `##fileformat`，以制表符分隔的八个固定列名顺序正确，可带 FORMAT 与样本列。v1 支持 VCF 4.1–4.3 文本；保留查询文件声明的版本，新增 INFO 键使用 §2.2 的规则。解析 INFO 结构化声明时只在引号外切分逗号，处理引号内的反斜杠转义；拒绝重复 ID、重复属性、未闭合引号和缺少必需属性。其他 `##` 行保留。CLI 校验自己使用的结构和字段，不充当全量 VCF 合规检查器。
5. CLI 读取的每行内容最多 64 MiB（不含换行），累计表头最多 64 MiB（含行结束符）；建库数据行另受引擎 Scanner 的 64 MiB 缓冲上限约束。支持 LF、CRLF 与无末行换行的输入；输出统一 LF。`anno` 数据行至少八列；CHROM、REF、ALT 不得为空或含 NUL，POS 必须是无符号十进制 `uint32`，允许端粒 `0`，不按参考序列长度检查另一端粒坐标。FORMAT 和样本数据不解析、不重写。

## 4. 库校验、字段声明与 R/G 迁移

### 4.1 结构与表头

1. 对 `chr1`–`chr22`、`chrX/Y/M` 按 `.keys`、`.vals`、`.col`、`.manifest` 的并集枚举。四者全缺才是缺失染色体，查该染色体按未命中；部分存在、非普通文件或文件无法访问均报错，至少须有一个分片。
2. 用 `immkv.ReadManifest` 校验各分片，并比较 `build_id`、`schema_hash`、`bin_width`；用 `ReadSchema` 得到权威字段表。三个读命令都执行 `OpenStreaming` 的打开期配对检查，覆盖列存头与 manifest 的 build ID、schema、大小和记录数等。`anno` 复用该句柄查询；`get`、`info` 完成结构校验后关闭流式句柄，`get` 再开 `OpenEager`。检查不扫描全部 record，也无法仅凭 manifest 证明同尺寸、同记录数的 `.keys/.vals` 来自同一构建。读命令运行期间库目录须保持不变。
3. 从 `vcf.raw.header` 解析源 INFO 声明；允许其中含未收录字段，每个 schema 字段必须能按原名匹配**同一个** `ID`、`Type`、`Number`。v1 支持未加引擎前缀的 VCF 库，不从名称猜测、剥离库内前缀。`vcf.immkv.header` 是引擎渲染参考，不作声明来源：引擎即使使用空前缀，也可能在真正的 ID 前误改引号内的 `,ID=`。在输出 VCF 的 `#CHROM` 行前，按库和选列顺序新增 `##INFO` 声明。每条新声明以库的源声明为模板，`ID` 使用 §2.2 确定的输出键，其余内容逐字节保留。查询 VCF 原有的 `##INFO` 声明保持不变。

### 4.2 库兼容矩阵

引擎发布版本 `v0.0.9` 与盘上格式版本 `3` 是不同维度。v0.0.9 未改魔数、记录编码或 manifest 版本，也未新增可识别投影语义的字段。

| 库字段 | `build` | `anno` / `get` |
|---|---|---|
| 无 `R/G` | 正常收录 | 库结构和表头通过即可使用；已有格式版本 3 库无需为此重建。 |
| `Integer` / `Float` 的 `R/G` | 引擎按单 ALT 投影 | 选中时必须有匹配的 CLI 构建来源记录；只选其他字段时允许继续使用旧库。已有库来源无法验证时，用本版 `build` 从源 VCF 重建。 |
| `String` 的 `R/G` | v1 拒绝收录，使用 `-f` 排除 | 已有库显式或隐式选到该字段均给出诊断，要求设置 `fields` 排除；`info` 仍可查看。重建不会使 String R/G 获得投影能力。 |

`build` 在引擎成功后读取各分片 manifest，核对 ID 和 schema 一致，在库根目录用独占临时文件写、关闭后改名为 `immkv_anno.build.json`：

```json
{
  "version": 1,
  "engine_version": "v0.0.9",
  "build_id": "00112233445566778899aabbccddeeff",
  "schema_hash": "0123456789abcdef"
}
```

`engine_version` 取自构建二进制中实际链接的已知引擎版本；发布流水线验证依赖未被替换。无法确认版本的开发二进制应拒绝构建含数值 R/G 的库；构建其他库时，来源记录可写 `engine_version: "unknown"`。读端将来源记录的版本、引擎版本、`build_id`、`schema_hash` 与预期和 manifest 核对；缺失、不可读、不匹配或未知版本均属于未验证，`info` 标出状态，选到数值 R/G 时给出原因并拒绝查询。该文件用于识别构建流程，不是签名、内容校验和，也不为外部构建补写或根据观察到的数组长度推断来源。

### 4.3 建库侧投影

- `Number=A` 按原始零基 ALT 下标取一个值，适用于数值和 String；缺少对应元素则该字段缺失。
- 数值 `Number=R` 要求非缺失列表长度为 `1 + 原始 ALT 条目数`，保留 REF 位置和当前 ALT 位置。
- 数值 `Number=G` 用原始等位基因数 `n` 和列表长度推断正整数倍性 `P`（长度 `C(n+P-1,P)`）。按 VCF 基因型顺序保留只含 REF 与当前 ALT 的 `P+1` 个位置，不重新归一化数值，也不参考查询 VCF 的 GT；无匹配倍性时报建库错误。
- 整个值为 `.` 时字段缺失；数组内缺失元素保留位置。非有限浮点按引擎规则视作缺失，并计入 manifest；数值 `Number=.` 保留整个数组。Flag 只置位。

例如源记录 `REF=A, ALT=C,T, AD=10,3,7, GL=0,1,2,3,4,5`，`AD` 为 R、`GL` 为二倍体 G：`A>C` 存 `AD=10,3;GL=0,1,2`，`A>T` 存 `AD=10,7;GL=0,3,5`。查询 `ALT=C,T` 时该行仍原样透传。

## 5. `anno` 流水线与输出

### 5.1 批查和保序

主 goroutine 读取并验证数据行，按已识别 `ChromID` 的自然顺序和 POS 非递减检查；未知 contig 不更新前序坐标。乱序报错包含行号和前后两个坐标，支持 `errors.Is(err, immkv.ErrUnsorted)`。引擎仅检查单次 `GetBatch` 的完整键顺序，不能替代逐行校验。

已知 contig 每行以整列 ALT 建一个键；含逗号时该键必然未命中，可直接将其标记为未命中而省去 I/O，绝不改成逐 ALT 查询。未知 contig 不建键。窗口达到 4096 行后，在下一条已知且坐标推进的行之前软切窗；达到 16384 行或继续添加会超过字节预算时强制切窗。允许跨窗口切开同一坐标。批内键按字节序排序，调用各库 `GetBatch` 后把结果切片头逆置换回行序；返回字节由本次调用持有，无需拷贝到新的 arena。

每批按配置顺序逐库调用 `GetBatch`，同一时刻只让一个库提交批查；`StreamOptions.Fields` 传所选字段，全选时传空。引擎选记录序或列存，CLI 不固定路径。`-t` 个格式化 worker 并行处理窗口，collector 按窗口序写入；窗口预算从查询前取得，到保序写出或取消释放，不能在仅进入乱序暂存表时归还。

### 5.2 工作内存预算

| 对象 | v1 上限与处理 |
|---|---|
| 单窗输入行内容 | 64 MiB，同时受 16384 行限制；越界前切窗，最多额外保留一条待入窗行。 |
| 单窗可见批查结果 | 所有库命中 record 的 `len` 合计 64 MiB；逐库返回后记账，超限报错，后续库不再查。 |
| 单窗渲染缓冲 | 128 MiB；用有上限的 append，扩容前检查容量，超限报错；单个输出数据行内容不能超过 64 MiB。 |
| 全部已提交窗口 | 从查询前预留每窗 256 MiB，统一预算 1 GiB，同时遵守 `2*t+2` 个窗口上限，因此最多 4 个。 |

以上是 CLI 对行文本、可见结果及输出缓冲的预算，另有窗口元数据、键副本、扫描缓冲和 BGZF 缓冲；它不是 RSS 上限。`GetBatch` 返回前的引擎峰值、返回切片背后较大的共享缓冲和解码数组临时分配不能由 `len` 记账约束，须在端到端压力测试中测量。收集器不另拷贝整窗，缓冲池不得无限持有废弃大缓冲。退出时取消派发、停止保序写入并回收等待窗口；`GetBatch` 无 context 参数，句柄只在调用返回后关闭。

### 5.3 行渲染与完整性

未知 contig、多 ALT、全部库未命中，或命中但所选字段均无值时，保持数据行内容不变。否则仅追加 INFO：原 INFO 是空串或 `.` 时直接替换；其余保留原内容并以 `;` 接上新字段。按库和选列的配置顺序输出有值字段，缺失字段省略。Flag 只写裸键；整数用十进制，浮点用 `strconv.AppendFloat(..., 'g', -1, 64)`，String 原字节透传；数组用逗号连接，缺失元素和空数组渲染为 `.`。输出保留输入行顺序与行数。

每条命中由 `immkv.NewTrustedRecord(schema, raw)` 解码，`Values()` 必须遍历到底，才会执行多余尾部字节检查。按配置顺序渲染可先按位号收集值，再遍历选列。即使渲染超限也不能把提前停止遍历当成记录通过校验。投影和列存装配结果已在读路径校验；全选且走记录序时，采用 `NewTrustedRecord` 是 CLI 经拍板的用法例外，记录未经 typed 预校验。该路径在构造或完整遍历读到结构损坏时保留 panic（退出 `2`，普通文件临时产物可能残留）；引擎先发现的 I/O、解压或投影错误仍是普通错误。结构校验无法识别可合法解码的内容篡改。

### 5.4 目标检查、提交和取消

- 目标不存在：在目标父目录用 `O_EXCL` 创建 `<out>.tmp.<pid>`，不创建目标的父目录。不删除已有同名临时文件。全部输入正常结束后，先检查文本 `Flush` 或 BGZF writer `Close`，再 `Sync`、`Close` 临时文件，最后 `os.Link(tmp, out)`。硬链接是提交点，目标被并发创建则原子失败，保留实际 errno；不回退到会替换目标的 `Rename`。
- 提交前失败或收到 `SIGINT` / `SIGTERM`：关闭并删除本次临时文件。提交与信号处理串行判定；提交前生效的信号退出 `130` / `143`，提交成功后不撤回成品。提交后删除临时链接失败，保留正式文件，报告「已发布，临时文件清理失败」并退出 `1`。原子性只指正式路径的可见性，不承诺父目录在断电后的持久性。
- 已有字符设备或 FIFO：允许直接写入，包括指向它们的软链接（例如 `/dev/null`），不创建临时文件、不 `Sync`；打开不带 `O_TRUNC`，打开后复核句柄类型和对象身份再写。Linux FIFO 用非阻塞打开和可取消等待，`ENXIO` 等待读端，`EAGAIN` 等待可写并检查取消，读端断开报写错误；无此实现的平台拒绝 FIFO，避免用不可取消的阻塞打开代替。直写已发送的字节无法撤回；任意字符设备和在途引擎 I/O 的取消时延不作保证。
- 已有普通文件、目录、socket、块设备和悬空软链接拒绝。先用 `Lstat` 判断路径是否不存在，再用 `Stat` 检查已有链接的指向；`--dry-run` 只做目标分类，不等待 FIFO 读端，也不尝试提交。

`anno` 成功时向 stderr 输出总行数、至少命中一个库的行数及占比（空输入为 0）、实际追加注释行数、多 ALT 行数与耗时。多 ALT 行不计入命中，若非零则提示先用 `bcftools norm -m -any` 拆分再注释。

## 6. 错误码

| 退出码 | 含义 |
|---|---|
| `0` | 成功，包括 `get` 未命中及 `--dry-run` 通过。 |
| `1` | I/O、输入或库错误；建库失败；输出目标不可用；R/G 来源不明或字段不受支持；输出键冲突；普通解码错误或提交后临时链接清理失败。 |
| `2` | 参数或配置无效，包括非法 JSON、未知 `fields`、非法 alias、非法输出名、无效点查坐标；也包括 `anno` 未捕获的坏记录 panic，stderr 有 Go 堆栈。 |
| `130` / `143` | `anno` 在普通文件提交前、或直写运行期间被 `SIGINT` / `SIGTERM` 取消。 |

同属配置解析的错误以配置位置或字段名定位；同一库内和跨库的有效输出名相撞归为运行期冲突（`1`）。`build -f` 本身的列表语法错误为 `2`，源头未声明或类型不受支持为 `1`。

## 7. 实施与验收

入口放在 `cmd/immkv_anno`，子命令在 `internal/cmd`；`internal/config` 负责严格配置，`internal/meta` 负责库、来源和 INFO 声明，`internal/vcfio` 负责输入及发布，`internal/anno` 负责批查、点查和渲染。按以下四步推进：

| 阶段 | 验收 |
|---|---|
| 1. 配置与库校验 | 拒绝重复、大小写错误、未知 JSON 键和 `null`，校验选列、别名、`1000G` 与非法 INFO 键；识别孤儿分片、只替换 `.col`、schema/源头 Type 或 Number 不符、重复声明。校验源 `Description` 含 `,ID=` 时从建库到注入保持原文。 |
| 2. `build`、`info`、`get` | 验证单文件、多文件、无可建记录、错序、输入后缀和 `-o` 拒覆盖；用独立预期值验证多 ALT 源的 A/R/G 与 Flag，覆盖跳过的 ALT、单倍体至三倍体、Integer/Float、点号和无效长度；验证来源缺失、失配、老库不选 R/G 仍可查询，以及 String R/G 的拒绝。覆盖点查 POS 0、超范围 POS、前缀去重与首条语义、JSON 数组/原文字符串和 `info` 聚合。 |
| 3. `anno` | 验证单/多库字段与行顺序、表头/数据键冲突、查询多 ALT 和空记录透传、普通 gzip 截断、BGZF 无尾标记及中间坏成员但末尾仍有标准标记。覆盖大行触发字节切窗、同坐标硬切窗、首窗慢与连续未知 contig、输出超限，记录序坏记录 panic `2`。覆盖两进程同目标、文本 Flush 与 BGZF Close 失败、提交后清理失败、直写设备软链接、Linux FIFO 无读端或写阻塞时取消。 |
| 4. 端到端与发布 | 从源 VCF 经 `build` 到 `get`、`anno` 用手工预期校验 A/R/G、Flags 和 `##INFO`，并核对引擎记录序和列存结果。已拆 ALT 的查询可与 `immkv/test/annotate` 对账，空 INFO、空命中记录等已知语义差异单列；该工具的一致性不能替代独立预期值。默认与 `CGO_ENABLED=0` 下 `go build ./...`、`go test ./...` 均通过；在 4C16G 下实测吞吐、RSS 及 cgroup 峰值，记录存储介质、缓存和压缩口径。 |

历史性能证据来自引擎工具：[v0.0.7 四核 16G 冷缓存复测](https://github.com/viktorxia/immkv/blob/v0.0.9/test/vs_immkv_hg19_hg001_4c16g_cold_slab_trusted_20261129/README.md) 的 17/540/568 字段 NVMe 中位数为 11.78/149.45/162.26 s，HDD 为 94.36/1468.21/1469.35 s，包含 BGZF 压缩、不含成品文件落盘。约 88.5 亿次字段比较是历史校验器口径（Float 容差 `1.1e-6`；对照的量化溢出和真实 `-1` 哨兵候选单列），历史 gnomAD 输入没有 R/G。数据用于选定性能复测场景，不作为 v0.0.9 或新 CLI 的实测结论。早期 10G 对比的背景和数据见 [re2 §1.3](v1-design-re2.md#13-受控对比证据与适用边界)，两套口径不直接比较。

引擎契约参考：[v0.0.9 README](https://github.com/viktorxia/immkv/blob/v0.0.9/README.cn.md)、[建库入口契约](https://github.com/viktorxia/immkv/blob/v0.0.9/docs/ingest-design.md#3-buildfromvcfs-契约)、[格式版本 3](https://github.com/viktorxia/immkv/blob/v0.0.9/docs/v0.0.3-format.md)、[A/R/G 引擎测试](https://github.com/viktorxia/immkv/blob/v0.0.9/ingest_test.go)、[VCF 4.3](https://samtools.github.io/hts-specs/VCFv4.3.pdf)。
