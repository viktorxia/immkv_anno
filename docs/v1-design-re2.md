# immkv_anno v1 设计文档

- 状态：设计定稿（尚未进入代码实现）
- 日期：2026-12-04（re2）
- 修订：re1 按独立审核报告 `docs/v1-design-review.md` 修订；re2 按复审报告 `docs/v1-design-re1-review.md` 修订。原稿与 re1 分别保留为 `docs/v1-design.md`、`docs/v1-design-re1.md`
- 用户拍板的行为：`anno` 解码到坏记录时维持 panic（退出码 `2`）；`anno -o` 目标已存在时不覆盖；`anno` 用整列 `ALT` 建键查库，多 ALT 行不注释（re2 新增，见 §5.5）
- 目标仓库：`github.com/viktorxia/immkv_anno`（`/home/tian/projects/immkv_anno`）
- 底层引擎：`github.com/viktorxia/immkv`（基线版本 `v0.0.8`，提交 `bdf748e`）
- 许可证：PolyForm Noncommercial License 1.0.0

---

## 1. 背景与动机

### 1.1 人类基因组变异注释的核心矛盾

面向全基因组（WGS）或全外显子（WES）的变异注释有一个长期存在的结构性矛盾：**参考数据库极大、样本查询位点稀疏、运行节点内存受限**。

以临床与群体分析最常用的 hg19 / gnomAD v2.1.1 全基因组 sites 库为例：原始 bgzf 压缩 VCF 体积约 444 GB，包含 568 个 `##INFO` 字段（368 个 Integer、172 个 Float、16 个 String、12 个 Flag）。单样本查询（例如 GIAB HG001 GRCh37 v4.2.1 拆分版，约 393 万行）相对参考库上亿条记录高度稀疏，同时分析任务常运行在 10G 或 4C16G 等受限容器预算下。

既有两类主流工具路径在该场景下各有瓶颈：

1. **按区间扫压缩 VCF 的路线（如 `tabix` / `vcfanno`）**：每次命中需解压整块 bgzip 数据并逐行切分、解析全部 INFO 文本，在宽表场景下 I/O 与 CPU 开销高。
2. **紧凑量化归档 + `mmap` 随机访问路线（如 `echtvar` v0.2.4）**：将浮点数乘以量化系数截断为 `i32`、将字符串放入分类字典并打包为 zip 归档，在窄字段（17 字段）和机械盘场景下体积优势明显。但 `immkv` 仓库的一系列受控对比实验与对 `echtvar v0.2.4` 源码的核查，暴露出该路线在宽表和全字段负载下的两类结构性限制：
   - **数值量化截断与溢出**：浮点量化采用 `(val * multiplier) as i32`（`multiplier = 2e6` 时 `|v| > 1073` 即溢出 `i32`），溢出值会被静默编成缺失占位；540 字段与 568 字段两个实验各记录到 808 次溢出丢失。同时 `echtvar` 使用哨兵值（默认 `-1` / `"MISSING"`）表达缺失，存在与真实值撞车的风险。
   - **高基数字符串字典内存失控**：字符串字段默认走全表驻留堆内的分类字典。在真实 gnomAD 数据上，`vep` 在 chr22 就有 305 万个唯一值，`dp_hist_all_bin_freq` 在 357 万条变异中有 326 万个唯一值，字典退化为逐条存原文。在 568 全字段负载下，10G 预算内 `echtvar` 的 4、2、1 进程三种配置全部被 OOM 杀死（无内存限制参考测试中单进程峰值 RSS 达 24.1 GB）；16G 冷缓存协议下只测了四路染色体任务这一种配置，NVMe 与 HDD 各 3 次计时尝试也全部 OOM。

### 1.2 `immkv` 存储引擎的演进脉络

`immkv`（immutable sorted KV）是为了解决上述矛盾而构建的独立存储引擎库，同时作为 `annoplex` 仓库 `storage_backend: kv-custom` 的底层引擎。其架构由三项核心设计决定：

1. **显式按需读，不信任 `mmap` 直访**：前代 `immdb`（`annoplex` 历史中的 `internal/immdb`）采用 `mmap` 直访，在「库大 + 值大 + 查询稀疏」模式下因缺页粒度与内核预读不可控而出现严重读放大。`immkv` 将读路径全部迁移到显式按需读：在 Linux 上流式查询通过 `io_uring`（512 深环、单驱动 goroutine、在途请求上限受环深约束）配合 4KB 对齐 `O_DIRECT` 读取合并后的读段，读后调用 `fadvise(DONTNEED)` 释放页缓存，避免撑爆 cgroup 限额；非 Linux 平台或不支持 `io_uring`/`O_DIRECT` 时自动降级为 `Threads` 路 `pread` 池。
2. **盘上格式按 VCF 查询形态特化**：
   - **`chrN.keys`（魔数 `IMKVK002`）**：每 64 条记录组成一个微块（micro-block），微块内仅存首条绝对值偏移 `baseValOff` 与帧长标志 `lens`（bit31 裸存、bit30 打包帧、bit29 同帧）；块索引（首键 8B 大端前缀 + 块偏移）在打开时常驻内存，查询时块间二分加块内二分。
   - **`chrN.vals`（魔数 `IMKVV003`）**：支持三种值帧——裸存（值长低于 `RawValueBelow`，默认 64B）、打包模式（packed mode，按 `PackTarget` 默认 64KB 攒组，适合 ClinVar 或窄库等小值库）、每值成帧（per-value framing，`PackTarget < 0`，构建期用首批样本训练 zstd 字典嵌入 `vals` 头，适合 gnomAD 宽表等大值库）。自 `v003` 起值不再存原始 INFO 文本，而是存储 **typed record**（存在位图 + zigzag uvarint Integer / 8B IEEE 754 Float / 原始字节 String / 无 payload Flag / 数组）。
   - **`chrN.col`（魔数 `IMKVC003`）与 `chrN.manifest`**：`immkv.BuildFromVCFs` 在记录序落盘后顺序扫一遍 `keys`/`vals`（不读第二遍 VCF），写出 1Mb-bin 粒度的列存伴生文件与 JSON manifest（含 `build_id`、`schema_hash`、权威字段表、记录数与三文件字节数），并落盘 `vcf.raw.header` 与 `vcf.immkv.header`。流式句柄 `immkv.OpenStreaming` 根据盘介质画像（`/sys/dev/block/*/queue/rotational` 区分 SSD 与机械盘）与成本模型在记录序和列存间自动选路；支持通过 `StreamOptions.Fields` 按字段名投影选列。
3. **纯 Go 为底，CGO 仅作可回退的 zstd 热路径**：字典库的压缩与解压在 CGO 可用时走 `github.com/valyala/gozstd`（libzstd CDict/DDict），打包库与 `CGO_ENABLED=0` 全路径回退至纯 Go `github.com/klauspost/compress`，两种后端保持标准 zstd 帧格式互通。

截至 `v0.0.7`（2026-11-29），引擎关键能力已全部就绪：

- `v0.0.2`–`v0.0.3`（2026-11-11/12）：落地 `BuildFromVCFs`/`BuildFromTSVs`、`v003` typed record、`chrN.col` 列存与 `chrN.manifest`；数值输出改为规范化文本，字符串保持原始字节。
- `v0.0.5`–`v0.0.6`（2026-11-15/27）：建立 4C16G 冷缓存六场景验收体系；修复 `io_uring` 在途请求限流与列存选路的跳读段数估算。
- `v0.0.7`（2026-11-29）：落地 `immkv.NewTrustedRecord`、`Record.Values` 的 64 位字级 `TrailingZeros64` 跳位遍历、`Schema.Columns` / `StreamOptions.Fields` 按字段名选列、以及 `colShard.processBin` 分块级 slab 预分配。

### 1.3 受控对比证据与适用边界

`immkv` 仓库 `test/` 下保存了两套口径不同的受控对比数据。两套口径的硬件预算、缓存隔离方式与计时边界不同，**不可跨口径直接比较**，以下分开列示（数字来源均为 `/home/tian/projects/immkv/docs/agent-index.md` 与 `docs/handoff/2026-11-29.md` 登记的各实验 `README.md` 与 `results/`）：

#### 口径 A：早期 10G cgroup 对比（`echtvar v0.2.4` 4 进程 vs `immkv` 1 进程 4 线程，禁 swap，hg19 gnomAD v2.1.1 genomes，GIAB HG001 拆分版 3,933,714 行，两轮制）

| 负载 | 介质 | `echtvar` 表现 | `immkv` 表现 | 校验结果 |
|---|---|---|---|---|
| 17 字段窄库 | NVMe | 墙钟 17.76 / 18.04s，CPU 109s | 墙钟 29.74 / 35.17s，CPU 42s（省约 2.6×） | 66,873,138 次字段比较按校验器口径 0 差异 |
| 540 数值字段 | NVMe | 全输出 6:14 / 6:52；null 轮 6:43；808 次 i32 溢出 | 全输出 5:28 / 5:15；null 轮 43 / 47s | 逐行逐字段按校验器口径 0 差异（Float 容差 `1.1e-6` 匹配对手量化误差） |
| 568 全字段（+16 String +12 Flag） | NVMe | 4/2/1 进程全部 OOM（无限制参考 24.1 GB RSS/进程） | 完整输出约 5 分钟，null 轮 38.8s，峰值 RSS 3.9 GB | 2,234,349,552 次字段比较按校验器口径 0 差异，字符串逐字节一致；对照的是无内存限制时产出的历史 echtvar 输出 |

「按校验器口径 0 差异」指 `test/verifyvalues` 的逐行逐字段比较没有额外差异：Float 在 `1.1e-6` 容差内一致，对手的 i32 溢出损失单列计数、不计为差异。

#### 口径 B：后期 4C16G 冷缓存六场景矩阵（每次运行前清页缓存；计时包含 bgzf 压缩，压缩后的字节流写向 `/dev/null`，不含输出文件落盘写 I/O；NVMe/HDD × 17/540/568）

| 场景 | `echtvar`（`cold_v005` 轮） | `immkv` `v0.0.5`（`cold_v005` 轮） | `immkv` `v0.0.7`（`slab_trusted` 轮，3 轮中位数） |
|---|---|---|---|
| NVMe 17 字段 | 32.27s | 13.20s | 11.78s |
| NVMe 540 数值 | 619.24s | 158.86s | 149.45s |
| NVMe 568 全字段 | OOM（3 次尝试全部 OOM） | 172.47s | 162.26s |
| HDD 17 字段 | 27.60s | 96.46s | 94.36s |
| HDD 540 数值 | 640.94s | 1468.32s | 1468.21s |
| HDD 568 全字段 | OOM（3 次尝试全部 OOM） | 1469.52s | 1469.35s |

6 个场景全量输出校验合计 **8,850,856,500 次字段比较，按校验器口径 0 差异**（Float 容差 `1.1e-6`；`echtvar` 的 i32 溢出损失在 540、568 场景各计 808 次，单列不计为差异；568 场景对照的是无内存限制时产出的历史 echtvar 输出，因为 16G 内的两次新鲜对照运行都 OOM），`v0.0.7` 与 `v0.0.5`/`v0.0.6` 输出 `data_sha256` 逐字节一致。

表注：`immkv v0.0.7` 列是同协议的单边复测（该轮未重跑 `echtvar`），`echtvar` 与 `immkv v0.0.5` 两列引自 `cold_v005` 轮；两者同为 4C16G 冷缓存协议但不同轮次，不是同轮配对。源文件：`test/vs_echtvar_hg19_hg001_4c16g_cold_v005_20261115/README.md`、`test/vs_immkv_hg19_hg001_4c16g_cold_slab_trusted_20261129/README.md`。

证据等级（对应 `immkv/docs/agent-index.md` §9）：

- **A（受控实测且逐字段校验）**：口径 A、口径 B 的墙钟、CPU 与内存峰值，540 与 568 两个实验各 808 次 `i32` 溢出计数，8,850,856,500 次字段比较按校验器口径 0 差异，`v0.0.5`/`v0.0.6`/`v0.0.7` 输出 `data_sha256` 一致。
- **B（实测但口径受限）**：单句柄 `Threads` 收益上限约 4（`immkv/README.md` FAQ 的结论，未给出测量的源文件）。
- **D（仓库外事实，本仓库无法复核）**：对 `echtvar v0.2.4` 源码的归因（`(val * multiplier) as i32` 量化、字符串走分类字典），`annoplex` `kv-custom` 与前代 `immdb` 的历史背景。

#### 适用边界说明

1. **优势场景**：NVMe 存储、宽表（数百字段）、含高基数字符串（如 `vep`）、需无损浮点和完整整数精度、以及容器内存预算受限的批量注释。
2. **明确权衡**：在机械盘（HDD）上，针对 17 字段或 540 纯数值字段，`echtvar` 的紧凑量化归档在墙钟时间上仍有优势（HDD 瓶颈在磁盘总读量与寻道，`immkv` 保持无损精度与原始字符串使盘上体积大于量化归档）。
3. **文本语义**：`immkv` 输出由 typed record 渲染得到的规范化文本（例如 `1.14200e+03` 规范化为 `1142`），数值语义精确一致，不追求源 INFO 文本逐字节复刻。

### 1.4 从 `immkv/test/` 走向独立 CLI 工具 `immkv_anno`

目前 `/home/tian/projects/immkv/test/` 中的 `test/annotate`、`test/buildfull`、`test/buildnarrow` 已验证了端到端流水线性能，但定位仅限于受控对比实验工具，无法直接作为面向用户的注释 CLI 使用：

- 建库工具硬编码了 gnomAD sites 文件命名规则；
- `test/annotate` 只支持单个库、依赖手工脚本生成的 `fields.tsv`、不向输出 VCF 注入 `##INFO` 声明、不做输出键撞名检查、不支持普通非 bgzf 的 `.vcf.gz`；
- 缺少库元信息查看（`info`）和单点快速排查（`get`）工具；
- `immkv` 仓库本身有清晰的边界约束——它是一个可被 `annoplex` 等项目直接引入的纯存储引擎库，应用层 CLI 逻辑不应进入 `immkv` 的公开 API。

因此，在独立仓库 `/home/tian/projects/immkv_anno` 中构建面向终端用户的变异注释 CLI 工具 `immkv_anno` 成为自然演进。

### 1.5 相对 2026-11-07 早期立项备忘的演进

`immkv` 仓库本地归档的 `docs/handoff/2026-11-07.md` 曾记录过一份早期立项备忘。当时 `v003` 尚未落地；经过 `v0.0.3`–`v0.0.7` 的引擎演进与本轮逐项设计评审，v1 方案做了如下收敛：

| 主题 | 2026-11-07 早期备忘 | 本设计（v1 定稿） | 演进原因 |
|---|---|---|---|
| 库元数据 | `build` 另写 `.vcf.header` + `manifest.json`；支持 `--raw-database-metadata` | 直接复用 `immkv.BuildFromVCFs` 已落地的 `chrN.manifest` + `vcf.immkv.header` + `immkv.ReadSchema` | `v003` 已将元数据纳入引擎建库产物，消除重复维护 |
| 单库 vs 多库 | v1 仅单库 | v1 支持单库与多库联合注释，统一走 `anno.json` | 日常注释常同时挂 gnomAD + ClinVar + dbNSFP；统一 JSON 避免多套命令行语法 |
| `build` 选项 | 带 `-p` 前缀、`-f @file`、`-t`、`--chrom` | 纯命令行：`-o`、`[-f 逗号列表]`、`[--pack-kb]`、`<输入VCF>...`；落盘不加前缀、无 `-t` | 前缀统一由 `anno.json` 管理以便复用同一大库；`-t` 由 `BuildFromVCFs` 默认 `GOMAXPROCS/2` 托管，保持 `immkv` 零改动；去掉 `@file` 保持单一写法 |
| `anno` 选项 | `-i` 支持 stdin、`-o` 默认 stdout、`-l` 压缩级别、`-b` 批大小、`-d`/`-f`/`-p` | `-c`/`-i`/`-o`/`-O` 全部必填且不支持 `-`；`--compress-level` 无短选项；`-t` 默认 `1`；保留 `--dry-run`；无 `annotate` 别名 | 库与字段全进 `anno.json`；显式必填路径与输出格式杜绝漏参卡死或刷屏；默认单线程降低误占满磁盘风险 |
| `get` 入口 | 未定具体参数 | `get -c <anno.json> -q <chr:pos[:ref:alt]> [--json]` | 复用同一份 `anno.json`，直接验算单点多库输出 |

---

## 2. 定位、两仓分工与 v1 边界

### 2.1 两仓职责边界

| 仓库 | 定位 | 负责内容 | 约束 |
|---|---|---|---|
| `/home/tian/projects/immkv` | 底层存储引擎 Go 库 | 键流、值帧、列存、manifest、`BuildFromVCFs`、`OpenStreaming`/`GetBatch`、`OpenEager`、v003 record 编解码 | **v1 期间零改动**；保持纯 Go + 可选 CGO zstd，`CGO_ENABLED=0` 始终可构建；不引入 `htslib` 或应用层 CLI 语义 |
| `/home/tian/projects/immkv_anno` | 面向终端用户的变异注释 CLI 工具 | `build`/`anno`/`info`/`get` 四子命令、`anno.json` 解析与校验、VCF/gzip/bgzf 读写、`##INFO` 注入与撞名拒绝、多库联合查询 | 纯 Go 单二进制（不引 `htslib`，支持 `CGO_ENABLED=0`，CGO 开启时自动继承 `immkv` 的 libzstd 解码加速） |

### 2.2 v1 明确不做项与后续演进

v1 明确**不做**以下功能，以保证交付边界清晰与代码简洁：

1. **不做原生 BCF 读写**：不引入 CGO `htslib`。需要处理 BCF 时由上游或下游经 `bcftools view` 转为 VCF/VCF.gz 衔接。
2. **不做行级条件过滤与表达式引擎**：`anno` 只做列级字段选择，保留全部输入变异行，不丢弃任何记录。需要按注释值筛除变异行时，在下游接入 `bcftools view -i`。
3. **不做 BED/GFF 区间注释**：区间库能力留待 v2（`immkv.DB.Scan` / `GetPrefix` 已提供基础原语）。
4. **不做外部排序**：建库源 VCF 与查询 VCF 均须预排序；查询 VCF 的坐标倒序由 `anno` 自行逐行校验并报错退出（见 §5.4 第 1 条），引擎不会替 `anno` 发现输入文件的乱序。
5. **不做多套等价 CLI 写法**：`build` 不设 `build.json`、不支持 `-f @file`、不提供 `--force` 和 `-t`；`anno` 不设 `-d`/`-f`/`-p`、不支持省略 `-i`/`-o`/`-O`、不识别 `-`、不暴露 `-b`、不设 `annotate` 别名。
6. **不改动 `/home/tian/projects/immkv` 源码**。

v2 预留演进方向：行级条件过滤（结构化条件或表达式）、BED/GFF 区间库支持、以及视实际需要评估的 BCF 接入方案。

---

## 3. 技术选型与 `immkv` 引擎复用清单

### 3.1 依赖规划

`immkv_anno` 保持极简纯 Go 依赖集：

| 依赖 | 用途 | 备注 |
|---|---|---|
| `github.com/viktorxia/immkv` | 核心建库、流式批查、点查、schema/manifest 读取与 record 解码 | 本地离线/受限网络开发期在 `go.mod` 中用 `replace github.com/viktorxia/immkv => ../immkv`；发版时切至正式 tag（如 `v0.0.8`） |
| `github.com/biogo/hts/bgzf` | bgzf 读取与并行 bgzf 写出（`NewReader` / `NewWriterLevel`） | 纯 Go 实现，与 `immkv` 已引入的同一版本对齐 |
| Go 标准库 `compress/gzip` | 普通非 bgzf `.vcf.gz` 读取回退 | 与 bgzf 共享按魔数探测逻辑 |
| Go 标准库 `encoding/json`、`flag`、`bufio`、`os` | JSON 配置解析、CLI 旗标、流式缓冲 I/O | 零第三方 CLI 框架与配置库依赖 |

构建约束：与 `immkv` 保持一致，`go build ./...` 与 `go test ./...` 在默认配置和 `CGO_ENABLED=0` 下均必须通过。

### 3.2 复用的 `immkv` 公开 API 锚点

下表列出 `immkv_anno` 直接调用的 `immkv` 公开符号（基线 `/home/tian/projects/immkv` `v0.0.8`，全部行号已按 `bdf748e` 用 `grep -n` 校正）：

| `immkv` 公开符号 | 源码位置 | 在 `immkv_anno` 中的使用 |
|---|---|---|
| `immkv.BuildFromVCFs` / `immkv.BuildOptions` | `ingest.go:135` / `immkv.go:97` | `build` 子命令建库（`prefix` 固定传 `""`） |
| `immkv.OpenStreaming` / `immkv.StreamOptions` / `(*StreamDB).GetBatch` / `immkv.ErrUnsorted` | `stream.go:50,161,27` / `immkv.go:103` | `anno` 多库流式查询，通过 `StreamOptions.Fields` 透传每库选列触发列存跳读 |
| `immkv.OpenEager` / `(*DB).Get` / `(*DB).GetPrefix` | `shard.go:696,709,718` | `get` 子命令精确点查与位置前缀查 |
| `immkv.ReadSchema` / `immkv.ReadManifest` / `immkv.Manifest` | `manifest.go:170,149,35` | 启动期 schema 校验、`info` 汇总分片统计、`anno`/`get` 元数据解析 |
| `immkv.Schema` / `immkv.Field` / `immkv.FieldType` | `schema.go:65,58,13` | 字段类型（`TypeInteger`/`TypeFloat`/`TypeString`/`TypeFlag`）与 `Number` 判定 |
| `immkv.NewTrustedRecord` / `immkv.NewRecord` / `(Record).Values` | `record.go:50,35,110` | `anno` 热路径用 `NewTrustedRecord` 零预扫遍历；`get` 低频点查用 `NewRecord` 全量校验 |
| `immkv.ChromID` / `immkv.ChromName` / `immkv.VarKey` / `immkv.PosKey` | `key.go:15,35,50,62` | 染色体规范编码、批查建键、单点查询键构造、遍历 `chr1..chrM` 分片 |

---

## 4. 四个子命令与 `anno.json` 完整规格

统一 CLI 入口为 `immkv_anno <subcommand> [flags] [args]`，支持 `immkv_anno -h`、`immkv_anno <subcommand> -h` 与 `immkv_anno version`。不设未列出的别名子命令。

### 4.1 子命令 `build`

将源 VCF 构建为 `immkv` v003 基因组库目录（每条染色体产 `chrN.keys`、`chrN.vals`、`chrN.col`、`chrN.manifest`，库根目录产 `vcf.raw.header`、`vcf.immkv.header`）。

#### 命令行语法

```bash
immkv_anno build -o <输出目录> [-f <字段1,字段2>] [--pack-kb <N>] <输入VCF>...
```

#### 选项规格

| 选项 | 必填 | 默认值 | 含义与约束 |
|---|---|---|---|
| `-o <输出目录>` | 是 | — | 输出库目录路径。目标目录必须不存在（含空目录），已存在直接报错退出；不提供 `--force`。 |
| `<输入VCF>...` | 是 | — | 一个或多个源 VCF 文件路径。以 `.gz`/`.bgz` 结尾的按 bgzf 读取，其余后缀按纯文本读取（引擎 `openVCF` 按后缀决定，不看内容）；文件内容必须与后缀匹配，不匹配由「输入预检」报错；不支持 stdin。 |
| `-f <字段列表>` | 否 | 省略（全量） | 仅支持逗号分隔的 INFO 字段名（如 `-f AF,AN,AC`），不支持 `@文件`；省略时收录源 VCF 全部 `##INFO` 字段。 |
| `--pack-kb <N>` | 否 | `0`（默认打包） | 值帧模式：省略或 `0` = 默认 64KB 打包模式（`BuildOptions.PackTarget = 0`）；`-1` = 每值成帧 + 构建期训练 zstd 字典（`PackTarget = -1`）；正整数 `N` = 打包目标大小 `N * 1024` 字节。小于 `-1` 报错；`N * 1024` 超出 `int` 范围同样按参数错误报错（退出码 `2`）。 |

#### 输入与构建契约

1. **两种合法输入形态（与 `immkv.BuildFromVCFs` 一致；约束的对象都是「可建库行」，跳过规则见本条末尾）**：
   - **单文件**：可含单条或多条染色体；同一染色体的可建库行必须连续一块、不得再次出现，块内 `POS` 升序（同 `CHROM+POS` 内 `REF`/`ALT` 顺序任意）。
   - **多文件**：每个文件的可建库行只能属于一条染色体——文件内第一条数据行的 `CHROM` 必须是已知 contig，它决定该文件的染色体，之后再出现其他染色体的可建库行即报错；跨文件染色体不得重复，文件内 `POS` 升序；所有文件的 `##fileformat` 与全部 `##INFO` 声明（含声明顺序）必须完全一致；每个文件至少要有一条数据行。
   - **引擎跳过的行**（单文件、多文件都一样，见 `ingest.go` 的 `addLine`）：`CHROM` 不是 `immkv.ChromID` 认可的 contig、`REF` 为 `.`、或 ALT 列里没有任何可建库 ALT 的行。可建库 ALT 指非空、不以 `<`、`*`、`.` 开头且不含 `[`、`]` 的 ALT。被跳过的行不入库、不参与染色体归属与连续性校验、引擎也不计数，所以 `build` 不报告它们；一条记录里有几个可建库 ALT，就写成几条库记录。
2. **输入预检**：调用 `immkv.BuildFromVCFs` 之前，`build` 先对每个输入文件预检（探测逻辑复用 §5.1）。预检全部在创建 `-o` 目录之前完成，失败不留任何产物。预检项：
   - **内容与后缀匹配**：引擎 `openVCF` 只按后缀选读取方式，所以内容是 bgzf 的文件必须以 `.gz` 或 `.bgz` 结尾，否则引擎会把它当纯文本读；反过来，以 `.gz`/`.bgz` 结尾的文件内容必须是 bgzf——普通（非 bgzip）gzip 报「建库源 `.vcf.gz` 必须用 `bgzip` 压缩」，既不是 bgzf 也不是普通 gzip 的内容报「文件名以 .gz/.bgz 结尾但内容不是 BGZF」；
   - **BCF 拒绝**：遇到 `BCF\x02\x02`（未压缩，或 gzip 解压后的首 5 字节）明确报「v1 不支持 BCF，请先用 `bcftools view` 转为 VCF」，不预检时 BCF 会被引擎当纯文本读、只表现为难懂的错误；
   - **BGZF 截断**：bgzf 文件用 `bgzf.HasEOF` 检查文件尾的 EOF 标记块，缺失即报「BGZF 文件缺少 EOF 标记块，文件可能被截断」。这一项不能省：引擎的 bgzf 读取器在「下一块的块头已读完、块体完全缺失」时把截断当成正常结束（见 §5.1 第 5 条），不检查就会把不完整的源文件静默建成不完整的库。
3. **大文件优先调度**：多文件模式下，`build` 在调用 `immkv.BuildFromVCFs` 前按文件字节数降序排列输入路径，使大染色体最先占用 worker 槽位，减少长尾等待；并发度沿用引擎默认（`runtime.GOMAXPROCS(0) / 2`），不提供 `-t` 旗标（如需限制建库 CPU/内存峰值可通过环境变量 `GOMAXPROCS` 控制）。
4. **落盘字段名与顺序**：`build` 固定以 `prefix = ""` 调用 `immkv.BuildFromVCFs`，库内字段名保持源 `##INFO` ID 原名（前缀与别名统一在 `anno.json` 中配置）。`-f` 仅做选择，库内 schema 顺序与位图位号始终按源 VCF `##INFO` 声明顺序；`-f` 中出现空名、重复名或源头未声明字段时报错。
5. **`-o` 目录的生命周期**：`immkv.BuildFromVCFs` 一开始就创建 `-o` 目录（上级目录不存在时一并创建），构建期间直接往里写；**只有 `build` 成功返回后，该目录才是一套完整、可打开的库**，构建期间不要打开或使用它。并发安全靠「`-o` 必须不存在」保证：引擎用 `os.Mkdir` 创建目录，已存在（含空目录）即报错，两个 `build` 不可能同时写同一个 `-o`。`build` 返回错误时引擎删除本次创建的 `-o` 目录（为它新建的上级空目录会保留），清理失败则与原始错误一并报出。`build` 不做信号清理：被 `SIGINT`、`SIGTERM`、`SIGKILL` 终止或断电时，`-o` 会残留为不完整目录，需要手动删除后重建。

#### 命令行示例

```bash
# 小值库（ClinVar）：全字段 + 默认 64KB 打包模式
immkv_anno build -o /data/lib/clinvar /data/clinvar/clinvar.vcf.gz

# 宽表大值库（gnomAD）：多染色体文件 + 全字段 + 每值成帧（训练 zstd 字典）
immkv_anno build -o /data/lib/gnomad_genomes --pack-kb -1 \
    /data/gnomad/gnomad.genomes.r2.1.1.sites.*.vcf.bgz

# 窄库：仅收录指定逗号列表字段 + 默认打包模式
immkv_anno build -o /data/lib/gnomad_17 -f AF,AN,AC,nhomalt,AF_popmax \
    /data/gnomad/gnomad.genomes.r2.1.1.sites.*.vcf.bgz
```

---

### 4.2 子命令 `anno` 与 `anno.json`

读取查询 VCF，依据 `anno.json` 对一个或多个 `immkv` 库执行批量流式注释，注入 `##INFO` 头声明并写出注释后的 VCF。

#### 命令行语法

```bash
immkv_anno anno -c <anno.json> -i <输入VCF> -o <输出VCF> -O <v|z> [--compress-level <N>] [-t <N>] [--dry-run]
```

#### 选项规格

| 选项 | 必填 | 默认值 | 含义与约束 |
|---|---|---|---|
| `-c <anno.json>` | 是 | — | JSON 配置文件路径；单库与多库统一使用配置文件。 |
| `-i <输入VCF>` | 是 | — | 查询 VCF 文件路径；不可省略，不识别 `-`；按文件头魔数自动识别纯文本、bgzf、普通 gzip。 |
| `-o <输出VCF>` | 是 | — | 输出 VCF 文件路径；不可省略，不识别 `-`。目标已存在时拒绝覆盖；只有字符设备（如 `/dev/null`）与命名管道（含指向它们的软链接）直接写入（见 §5.6）。 |
| `-O <v\|z>` | 是 | — | 输出格式：`v` 为纯文本 VCF，`z` 为 bgzf 压缩 VCF；不可省略，不按 `-o` 后缀推断。 |
| `--compress-level <N>` | 否 | `1`（仅 `-O z`） | bgzf 压缩级别，无短选项，合法范围 `1–9`；当 `-O v` 时传入 `--compress-level` 直接报参数错误。 |
| `-t <N>` | 否 | `1` | 并发线程数（须为正整数）；控制每个库的 `StreamOptions.Threads`、格式化 worker 数及 `-O z` 的 bgzf 写出并发度。`-t` 不是进程总线程数：bgzf 读取器的并行解压 goroutine 数取 `GOMAXPROCS`，引擎的 `io_uring` 驱动与 Go 运行时自身的线程都不受 `-t` 控制。 |
| `--dry-run` | 否 | `false` | 仅执行配置解析、库校验、输入 VCF 表头读取、三类输出键冲突检测（只对照表头声明的 `##INFO` ID，不查数据行）并向 stderr 打印执行计划摘要，不扫描数据行也不创建 `-o` 文件，但仍执行 `-o` 目标检查（已存在时同样报错）。 |

固定内部参数（不开放命令行选项）：批大小 `batch = 4096` 行、窗口硬上限 `16384` 行、在途窗口预算 `2t + 2` 个（见 §5.4）；不设 `annotate` 别名。

#### `anno.json` 配置规范

JSON 解析启用严格模式，以下情况一律报错退出（退出码 `2`）：未知键（`json.Decoder.DisallowUnknownFields`）；同一对象内出现重复键（标准库默认让后出现的覆盖先出现的）；键名大小写与规定不一致（如 `Databases`，标准库默认忽略大小写匹配，这里要求精确匹配）；任何位置出现 `null` 值（可选键想省略就直接不写）；首个 JSON 值之后还有非空白内容。

```json
{
  "databases": [
    {
      "path": "/data/lib/gnomad_genomes",
      "prefix": "gnomad",
      "fields": ["AF", "AN", "AC", "nhomalt", "AF_popmax"],
      "aliases": {
        "AF": "gnomad_af"
      }
    },
    {
      "path": "/data/lib/clinvar",
      "prefix": "clinvar"
    }
  ]
}
```

| 键 | 类型 | 必填 | 含义与校验规则 |
|---|---|---|---|
| `databases` | `[]object` | 是 | 非空数组；数组顺序决定各库注释字段段在输出 `##INFO` 头与每行 INFO 列中的先后顺序。 |
| `databases[].path` | `string` | 是 | `build -o` 产出的库目录路径（非空，可为绝对路径或相对当前工作目录路径）。 |
| `databases[].prefix` | `string` | 否 | 统一前缀；非空时不得包含 `;`、`=`、空白或逗号，也不得以 `_` 开头或结尾（下划线由程序自动拼接，写成 `gnomad_` 报错并提示去掉末尾下划线），输出键按 `<prefix>_<库内字段名>` 拼接（自动加下划线，与 `immkv.BuildFromVCFs` 一致）；省略或空字符串则不加前缀。 |
| `databases[].fields` | `[]string` | 否 | 库内字段名白名单，**数组顺序即为该库在输出中的字段顺序**；省略或空数组表示选择该库全部字段（按库内 schema 顺序）。出现空名、重复名或库 schema 中不存在的字段名即报错。 |
| `databases[].aliases` | `map[string]string` | 否 | 单字段改名映射 `{"库内字段名": "最终输出键名"}`。命中 `aliases` 的字段直接使用映射值作为最终输出键名，**不再叠加 `prefix`**。映射源名必须存在于库 schema 且在已选字段集内（若 `fields` 非空则须在 `fields` 内）；映射目标名不得为空，不得为 `.`（VCF 的缺失占位符），且不得包含 `;`、`=`、空白或逗号。 |

#### 最终输出键名解析优先级

对 `databases[k]` 中选中的每个库内字段 `f`：

1. 若 `aliases[f]` 存在 → 最终输出键 = `aliases[f]`；
2. 否则若 `prefix != ""` → 最终输出键 = `prefix + "_" + f`；
3. 否则 → 最终输出键 = `f`。

不论键名来自哪一步，每个最终输出键再统一校验一次：不得为空、不得为 `.`，不得包含 `;`、`=`、空白或逗号。

#### 命令行示例

```bash
# 单线程输出 bgzf 压缩 VCF（默认压缩级别 1）
immkv_anno anno -c anno.json -i sample1.vcf.gz -o sample1.anno.vcf.gz -O z

# 4 线程、压缩级别 3 输出 bgzf
immkv_anno anno -c anno.json -i sample1.vcf.gz -o sample1.anno.vcf.gz -O z --compress-level 3 -t 4

# 输出纯文本 VCF
immkv_anno anno -c anno.json -i sample1.vcf.gz -o sample1.anno.vcf -O v -t 4

# 仅校验配置、库元数据与输入 VCF 头冲突（不写输出）
immkv_anno anno -c anno.json -i sample1.vcf.gz -o sample1.anno.vcf.gz -O z --dry-run
```

---

### 4.3 子命令 `info`

读取指定 `immkv` 库目录下所有存在分片的 `chrN.manifest`（`chr1`–`chr22`、`chrX`、`chrY`、`chrM`）并校验一致性，展示库级概览、分染色体统计与完整字段表。

#### 命令行语法

```bash
immkv_anno info [--json] <库目录>
```

#### 选项规格

| 选项 | 必填 | 默认值 | 含义 |
|---|---|---|---|
| `<库目录>` | 是 | — | `build -o` 产出的库目录路径。 |
| `--json` | 否 | `false` | 输出结构化 JSON 供脚本解析；省略则输出人可读完整三段文本。 |

#### 输出格式

人可读模式默认完整输出三段，不做截断：

```text
library      /data/lib/gnomad_genomes
format       immkv-v003
build_id     5f0c...e2
schema_hash  3f9a...c2
bin_width    1000000
fields       568 (Integer: 368, Float: 172, String: 16, Flag: 12)
shards       24

chrom   records      keys_bytes    vals_bytes     col_bytes
chr1    ...          ...           ...            ...
...
total   ...          ...           ...            ...

column  name         type          number
0       AC           Integer       A
1       AN           Integer       1
2       AF           Float         A
...
```

`--json` 模式输出单个 JSON 对象（字段与人可读三段一一对应）：

```json
{
  "library": "/data/lib/gnomad_genomes",
  "format": "immkv-v003",
  "version": 3,
  "build_id": "5f0c...e2",
  "schema_hash": "3f9a...c2",
  "bin_width": 1000000,
  "total_records": 229900000,
  "total_keys_bytes": 0,
  "total_vals_bytes": 0,
  "total_col_bytes": 0,
  "field_counts": { "Integer": 368, "Float": 172, "String": 16, "Flag": 12 },
  "shards": [
    {
      "chrom": "chr1",
      "records": 0,
      "keys_bytes": 0,
      "vals_bytes": 0,
      "col_bytes": 0,
      "non_finite_floats": 0
    }
  ],
  "fields": [
    { "column": 0, "name": "AC", "type": "Integer", "number": "A" }
  ]
}
```

校验行为：`info` 与 `anno`、`get` 共用 §5.2 第 1 条的库校验——分片四个文件齐全、全部分片的 `schema_hash` 与 `build_id` 一致（通过 `immkv.ReadManifest` 逐分片读取）、`vcf.immkv.header` 存在且与 schema 字段一致；至少要有 1 个分片；任一项不满足直接报错退出。

`--json` 是聚合视图：`shards[]` 里每一项对应一个分片的 `immkv.Manifest`，`records` 对应 `Manifest.RecordCount`（manifest 文件内的键名是 `record_count`），`keys_bytes`/`vals_bytes`/`col_bytes`/`non_finite_floats` 同理取自 `Manifest` 的对应字段；`total_*` 是各分片求和。

---

### 4.4 子命令 `get`

基于点查句柄 `immkv.OpenEager`，使用与 `anno` 相同的 `anno.json` 对单个位点执行精确点查或位置前缀查询，用于快速抽检与配置验算。

#### 命令行语法

```bash
immkv_anno get -c <anno.json> -q <chr:pos[:ref:alt]> [--json]
```

#### 选项规格

| 选项 | 必填 | 默认值 | 含义与约束 |
|---|---|---|---|
| `-c <anno.json>` | 是 | — | 复用 `anno.json`，按相同的库顺序、前缀、选列与别名输出。 |
| `-q <位点>` | 是 | — | 两种形态：① 精确点查 `chr:pos:ref:alt`（4 段，调用各库 `DB.Get(VarKey)`）；② 位置前缀查 `chr:pos`（2 段，调用各库 `DB.GetPrefix(PosKey)` 列出该坐标下全部 `REF>ALT`）。染色体拼写遵循 `immkv.ChromID`（`1`–`22`、`chr1`–`chr22`、`CHR1`、`X`/`Y`/`M`/`MT` 均支持，`Chr1` 等不支持并报错）；`pos` 须为正 `uint32`；`alt` 段不得含逗号——库里每条记录只有一个 ALT，`C,T` 这样的整体键永远不命中，所以按参数错误报错（退出码 `2`）。 |
| `--json` | 否 | `false` | 以 JSON 数组输出命中记录；省略则输出人可读文本。 |

#### 多库归并与输出格式

- **共用的启动期检查**：`get` 与 `anno` 走同一套库校验（§5.2 第 1 条）和同一套单库内、跨库输出键撞名检查（§5.3 第 1、2 类），任一失败同样退出码 `1`；因此 `--json` 的 `info` 对象不会出现重复键，也不会丢值。
- **精确点查（`chr:pos:ref:alt`）**：对 `anno.json` 中每个库执行 `DB.Get(immkv.VarKey(cid, pos, ref, alt))`，按 `databases` 顺序和各库 `fields` 顺序拼接最终输出键值。
- **位置前缀查（`chr:pos`）**：分两步。第一步对每个库执行 `DB.GetPrefix(immkv.PosKey(cid, pos), ...)` 收集该位点全部 `REF>ALT`：`immkv` 没有公开的键解码函数，必须在回调里自行解码——键的编码是 `[cid][pos 大端 u32][ref][0x00][alt]`，在 `k[5:]` 中定位第一个 `0x00`，其前为 REF、其后为 ALT，两者都必须非空，否则按库损坏报错；回调拿到的 `k`、`v` 切片只保证到下一次查询前有效，必须在回调内立即拷贝或解码。第二步把各库汇总的 `REF>ALT` 集合按 `(REF, ALT)` 字节序排序，对每个 `REF>ALT` 再调各库 `DB.Get`，按精确点查的同一规则合并输出。库内重复键因此自动取排序后的第一条，与精确点查语义一致。
- **人可读输出**（每条命中一行）：
  ```text
  A>G	gnomad_af=0.2531;gnomad_AN=28000;clinvar_CLNSIG=Benign
  ```
- **`--json` 输出**：
  ```json
  [
    {
      "chrom": "chr1",
      "pos": 1000,
      "ref": "A",
      "alt": "G",
      "info": {
        "gnomad_af": 0.2531,
        "gnomad_AN": 28000,
        "clinvar_CLNSIG": "Benign"
      }
    }
  ]
  ```
  注：`--json` 中 Flag 字段值为 `true`，数组字段为 JSON 数组（缺失元素为 `null`），确保结构化消费清晰无歧义。
- **未命中行为**：人可读模式 stdout 为空、stderr 打印 `no hit`；`--json` 模式 stdout 输出 `[]`、stderr 打印 `no hit`；未命中返回退出码 `0`（不是运行错误）。
- **点查缓存预算**：`OpenEager` 的 `cacheMB` 固定传 `0`（不建 LRU，零额外分配），两种查询形态都一样。这是固定取值，不是测量结论：`get` 是单次短命进程，没有针对 `cacheMB` 做过对比测量。位置前缀查也不保证只读 1 个微块——同一坐标的记录数超过一个微块的容量（64 条）或正好跨微块边界时要读多个微块；第二阶段对各 `REF>ALT` 的 `Get` 还会重读第一阶段读过的键流与值帧。`cacheMB` 本身会先被染色体数均分、再被每个分片的 16 个 LRU 分片均分（`shard.go` 的 `openShardSet` 与 `newLRU`），传 `16` 这样的「小值」时，24 条染色体的库上每个 LRU 分片只剩约 43 KB，连一个默认 64KB 的打包帧都装不下。

---

## 5. 核心运行语义、并发与性能设计

### 5.1 输入格式探测与读取

`anno` 打开 `-i` 文件后先按文件内容魔数决定解压路径，不依赖文件名后缀。探测与解压必须共用同一个缓冲读，按下述步骤组装（`build` 的输入预检复用同一套逻辑）：

1. **外层探测（压缩态文件头）**：`rawBr := bufio.NewReaderSize(f, 1<<20)`，用 `rawBr.Peek(...)` 查看文件头，不消费数据。
   - 前 5 字节为 `BCF\x02\x02` → 未压缩的 BCF，拒绝；
   - 前 3 字节为 `0x1f 0x8b 0x08` → gzip 流，进一步区分 bgzf 与普通 gzip：gzip 头固定 10 字节（`ID1`、`ID2`、`CM`、`FLG`、`MTIME[4]`、`XFL`、`OS`）；若 `FLG & 0x04 != 0`（`FEXTRA`），第 11–12 字节是小端 `XLEN`，再 `Peek(12 + XLEN)` 读出整个 extra 区，按 RFC 1952 的子字段结构（`SI1`、`SI2`、小端 `SLEN`、子字段数据）逐个子字段步进，存在 `SI1 == 'B' && SI2 == 'C' && SLEN == 2` 即判定为 bgzf；不得在 extra 区里对 `BC` 做简单的子串匹配；
   - 其余 → 纯文本。
2. **解压器必须接收缓冲读**：bgzf 走 `bgzf.NewReader(rawBr, 0)`（`0` 表示用 `GOMAXPROCS` 路并行解压），普通 gzip 走 `compress/gzip` 的 `gzip.NewReader(rawBr)`。`Peek` 已经把文件前若干 KB 读进了 `rawBr` 的缓冲区，此时如果把底层文件句柄 `f` 传给解压器，解压会从文件中间开始而立即失败。
3. **内层探测（解压态）**：对解压后的 `io.Reader` 再包一层 `vcfBr := bufio.NewReaderSize(decomp, 1<<20)`，`vcfBr.Peek(5)` 为 `BCF\x02\x02` 即拒绝；压缩态的 BCF 只有解压后才能看到魔数，只查外层拦不住。
4. **交给行读取器**：纯文本路径把 `rawBr` 交给 `bufio.Scanner`，压缩路径把 `vcfBr` 交给 `bufio.Scanner`。
5. **截断检测**：bgzf 文件在打开时用 `bgzf.HasEOF(f)` 检查文件末尾 28 字节的 BGZF EOF 标记块，缺失即报「BGZF 文件缺少 EOF 标记块，文件可能被截断」，退出码 `1`，不创建输出。这个块是 SAM 规范定义的文件结束标记（`bgzf.HasEOF` 的文档说明），`bgzip`、`bcftools` 这类 htslib 工具都会写，`immkv_anno anno -O z` 的输出也以它结尾（`github.com/biogo/hts/bgzf` 的 `Writer.Close` 写入），所以以它为准不会误伤正常文件。不能只靠读取器自己报错：该读取器的 `readLimited` 直接透传 `io.ReadFull` 的返回值，「下一块的 gzip 头已读完、块体完全缺失」时拿到的是 `io.EOF`，会被当成正常结束；块体只缺一部分时才会返回 `io.ErrUnexpectedEOF`。普通 gzip 不需要额外检查，标准库 `compress/gzip` 自己会报 `io.ErrUnexpectedEOF` 或 `gzip.ErrChecksum`，同样退出码 `1`。读取错误都发生在发布输出之前（§5.6），不会留下半截的 `<out>`。

两种 BCF 拒绝都明确提示 v1 不支持 BCF，请先用 `bcftools view` 转为 VCF/VCF.gz。

单行读取：`bufio.Scanner` 初始缓冲 64 KB，单行上限 64 MB（与 `immkv` 建库路径的单行上限 `maxIngestLine` 对齐，行长在 16–64 MB 的 VCF 能建库也能注释）；遇超长行直接报错，不静默截断。行结束符统一规范化：`bufio.ScanLines` 会去掉行尾的 `\r`，`anno` 输出的每一行都以 `\n` 结尾，输入末行没有换行符时输出补上 `\n`；所以 §5.5 的「原样输出」指行内容（不含行结束符）不变。

### 5.2 库元数据依赖与 `##INFO` 头注入

1. **库校验（`anno`、`get`、`info` 共用同一套，任一项不满足即退出码 `1`）**：打开 `anno.json` 中的每个库时必须全部通过：
   - **分片文件齐全**：每个 `chrN.keys`（N 取 `1`–`22`、`X`、`Y`、`M`）都必须同时有 `chrN.vals`、`chrN.col`、`chrN.manifest`。整条染色体的分片不存在（连 `chrN.keys` 都没有）不算错误，查到该染色体按未命中处理；一个分片都没有的目录报错。
   - **分片之间配对**：用 `immkv.ReadManifest` 逐个读取分片 manifest，全部分片的 `build_id` 与 `schema_hash` 必须一致，再通过 `immkv.ReadSchema(dir)` 取权威 `immkv.Schema`（字段名、类型、`Number`）。这一步必须由 `immkv_anno` 自己做：`immkv.ReadSchema` 只比较分片之间的 `schema_hash`；`immkv.OpenEager` 只看 `chrN.keys`/`chrN.vals` 是否存在；`immkv.OpenStreaming` 只检查各染色体列存的 `build_id` 彼此一致——都不核对 manifest 与记录序文件是否来自同一次构建，把两次构建的分片混放进同一目录时引擎会照常查询。
   - **元数据头存在**：存在 `<lib>/vcf.immkv.header`（由 `immkv.BuildFromVCFs` 写出），从中解析各字段原始 `##INFO=<ID=...,Number=...,Type=...,Description="...">` 声明行；拒绝打开由底层 `immkv.Create` 单独构建、缺少元数据头的库。
   - **字段一致**：`vcf.immkv.header` 声明的字段集合必须与 `ReadSchema` 给出的 schema 一致。
   - **`##INFO` 行解析**：`vcf.immkv.header` 与输入 VCF 的 `##INFO` 行都按 `ingest.go` 中 `parseInfoLine` 的扫描逻辑解析（`immkv` 不导出这个函数）：属性按双引号之外的逗号切分，`Description` 里的逗号与转义引号 `\"` 不得影响切分，`ID=` 不要求是第一个属性。
   - **`ID=` 改写**：把源 `##INFO` 行里 `ID` 属性的值替换为最终输出键名，其余属性逐字节保留。定位 `ID` 属性必须用上面这套引号感知的切分，只替换切分后属性名恰为 `ID` 的那一段的值。不能照搬 `ingest.go` 的 `prefixInfoLine`：它按字节查找 `,ID=`，不跟踪引号，排在 `ID` 前面的属性值里一旦出现 `,ID=` 就会改错位置。
   - **输入表头**：输入 VCF 在遇到首条数据行之前或 EOF 之前没有出现 `#CHROM` 行（空文件、只有 `##` 行）→ 报格式错误，退出码 `1`；`--dry-run` 同样报错。
2. **`##INFO` 声明注入**：
   - `anno` 保留输入 VCF 的全部原有表头行（`##` 行内容不变，行结束符按 §5.1 规范化为 `\n`）；
   - 在输出 `#CHROM` 行之前，按 `anno.json` 的 `databases` 顺序及各库选中字段顺序，逐条注入对应输出键的 `##INFO` 声明；
   - 注入行由源 `vcf.immkv.header` 对应 `##INFO` 行改写 `ID=` 属性为最终输出键名生成，完整保留 `Number`、`Type`、`Description` 与其他源属性。

### 5.3 输出键冲突硬拒绝

冲突检查分两步。

**第一步（启动期，只看表头）**：在读完输入 VCF 表头（遇到 `#CHROM` 行）之后、扫描首条变异数据行之前，`anno` 与 `get` 一次性完成以下三类检查：

1. **单库内部冲突**：同一库内不同源字段经 `prefix` / `aliases` 映射后产生相同输出键名。
2. **跨库冲突**：`databases` 中不同库产生相同输出键名。
3. **与输入表头冲突**（仅 `anno`）：任一输出键名与输入 VCF 表头已声明的 `##INFO` ID 重名。

任一冲突发生时，收集并点名列出全部冲突键名及其来源库，立即返回错误退出（退出码 `1`），不创建或写入输出文件。

**第二步（运行期，逐行，仅 `anno`）**：表头里没声明、却出现在数据行 INFO 列里的同名键，第一步查不出来；不加检查就会在同一行里写出两个同名字段。所以 `anno` 在主线程读完每一行数据时，把该行 INFO 列按 `;` 切开、取每段第一个 `=` 之前的键名，与最终输出键集合比对；命中即报错退出（退出码 `1`），错误信息含行号与键名。这项检查只依赖配置与输入，与该行是否命中库无关。`--dry-run` 不扫描数据行，所以只承诺表头检查。

这里的「只追加、永不覆盖」指的是向输入行的 INFO 列追加字段、不覆盖输入 VCF 已有的 INFO 键；`-o` 文件本身的覆盖规则见 §5.6。

### 5.4 多库流式流水线与并发预算

`anno` 复用 `/home/tian/projects/immkv/test/annotate/main.go` 经 88.5 亿次字段比较（按校验器口径 0 差异）验证的三级流水线，并扩展为多库版本；相对 `test/annotate` 新增了窗口硬上限与在途窗口预算（见下方第 1、3 条）：

```text
[主 goroutine]
  读 VCF 行（逐行校验坐标顺序与 INFO 键冲突）→ 攒窗（坐标推进处满 4096 行切窗，硬上限 16384 行）
  → 每行用整列 ALT 生成 1 个 VarKey 并排序
  → 取得在途名额，对每个挂载库依次调用 sdb[k].GetBatch(sortedKeys)
  → 投递 window 至 jobs channel
        │
        ▼
[-t 个格式化 worker]（复用 per-worker fmtScratch 与输出 buffer 池）
  每行对每个库使用 immkv.NewTrustedRecord 解码命中字段
  → 按 §5.5 把命中字段拼入输出行
  → 投递有序片段至 resCh
        │
        ▼
[collector goroutine]
  按 window.idx 保序写入（-O v 走 4MB bufio.Writer；-O z 走 bgzf.NewWriterLevel），写完归还窗口的在途名额
```

关键工程约束：

1. **键的生成、批切窗、批内排序与输入顺序校验**：
   - **键的生成**：每个 `CHROM` 是已知 contig 的数据行，用整列 `ALT` 生成一个 `immkv.VarKey`，一行一个键；多 ALT 行因此永远不命中（§5.5）；
   - **软切窗**：窗口攒到 4096 行后，在 `(chrom, pos)` 严格大于窗口末行的行之前切窗，让同坐标的多行尽量落在同一批内；
   - **硬上限**：窗口达到 16384 行时，即使坐标没有推进也在行边界强制切窗。4096 只是切窗阈值，不是上限——同坐标的多行，或坐标不推进的未知 contig 行，会让单个窗口一直变大。在行边界切窗不影响正确性：`(*StreamDB).GetBatch` 只要求单次调用内键升序、不跨调用保存游标，且一行只有一个键，不存在一个键被切到两个窗口的问题；
   - **批内排序**：批内对所有 `VarKey` 按字节序排序后送入 `GetBatch`；
   - **输入顺序由 `anno` 自己逐行校验**：`(*StreamDB).GetBatch` 只检查单次调用内相邻键是否升序，也不跨调用保存游标（`stream.go:161`）；而上一条的批内排序会把窗口内的任何乱序排成合法升序，所以引擎发现不了输入文件的乱序。主线程读行时维护上一条已识别 contig 数据行的 `(lastChromID, lastPos)`，遇到 `cid < lastChromID`（染色体回退，含字典序 `chr10` 排在 `chr2` 之前、`MT` 排在首位）或 `cid == lastChromID && pos < lastPos`（同染色体 `POS` 倒序）立即报错退出；错误满足 `errors.Is(err, immkv.ErrUnsorted)`，信息含出错行号与前后两个坐标，并提示用 `bcftools sort` 按自然序重排；
   - 未知 contig 的行不参与顺序校验（不更新 `lastChromID`/`lastPos`），随当前窗口透传。
2. **多库并发调度与低端 NVMe 队深保护**：
   - 根据 `immkv/README.md` FAQ 的结论（证据等级 B，见 §1.3）：单句柄 `Threads` 收益上限约 `4`；且多进程/多句柄同时高队列深度并发读同一块无 DRAM 低端 NVMe 会导致整体带宽塌陷。
   - 因此，v1 在单个批窗口内对 `databases[0..K-1]` **顺序调用 `GetBatch`**，每个库句柄均以 `StreamOptions{Threads: t, Fields: selectedFields}` 打开（其中 `selectedFields` 为该库 `anno.json` 选中字段，全选时传 `nil` 等价于引擎全选）。这样无论挂载 1 个库还是 5 个库，同一时刻最多只有一个 `io_uring` 环处于活跃提交状态，避免 NVMe 队列深度随库数线性膨胀，同时仍保持每库按列投影与列存跳读加速。
   - 格式化阶段由 `-t` 个 worker 并行处理整批窗口，与主线程的下一批 `GetBatch` 形成流水线重叠。
3. **在途窗口预算与批结果内存生命周期**：
   - **在途窗口预算**：有界 channel 不等于有界内存。`test/annotate` 的 collector 会把先完成的乱序结果不断搬进 `pending`，首窗慢时后续窗口的结果可以无限堆积。`immkv_anno` 改为从提交到按序写出共用一个预算：主线程在发起一个窗口的 `GetBatch` 之前先取一个在途名额（查询结果从这时起才占内存），collector 按序写完这个窗口（或因出错丢弃它）才归还名额；名额总数 `2t + 2`，主线程拿不到名额就不再发起下一次查询。这样同时存活的窗口（各带一批 `GetBatch` 结果和一份输出缓冲）最多 `2t + 2` 个，`pending` 里最多存这么多，`jobs` 与 `resCh` 的通道容量保持在有界范围内。
   - **批结果归本次调用所有**：`immkv` v003 契约保证 `GetBatch` 返回的 `[][]byte` 归该次调用所有、不会被后续调用覆盖，因此多库批结果可直接挂在 `window` 对象上交给 worker，不再额外做一次 `arena` 拷贝（相对旧 `test/annotate` 少一次大块内存复制），窗口写出完成后由 GC 回收；`test/annotate/main.go` 里「Engine values are only valid until the next query」的注释是早期遗留，与 `stream.go` 的 `GetBatch` 注释及 `immkv/README.md` Contracts 一节的现行契约不符。去掉 `arena` 拷贝后仍要做一步切片头层面的逆置换：`GetBatch` 结果按排序后的键序返回，需按 `order` 写回 `byFlat[db][order[i]] = vals[i]`，只移动切片头、不拷贝 record 字节。
   - **输出缓冲**：每个窗口的输出缓冲在 worker 里按行长与命中值长度预留，大小随窗口硬上限有界，不另设上限；单行长度受 §5.1 的 64 MB 上限约束。
4. **输出压缩**：
   - `-O z` 使用 `bgzf.NewWriterLevel(file, compressLevel, t)`（默认 `compressLevel = 1`），兼顾写出吞吐与标准 bgzf 兼容。`bgzf.NewWriterLevel` 返回 `(*bgzf.Writer, error)`（与 `test/annotate` 用的 `bgzf.NewWriter` 签名不同），创建失败与 `Close` 返回的错误都必须检查。

### 5.5 单行注释规则、规范化渲染与完整性边界

**多 ALT 行不注释（用户拍板，re2）**。`anno` 对每个数据行用整列 `ALT` 建一个键：`REF` 为 `A`、`ALT` 列为 `C` 时查 `A>C`；`ALT` 列为 `C,T` 时把 `C,T` 整体当作 ALT 去查。库里每条记录只有一个 ALT（`immkv.BuildFromVCFs` 对源 VCF 的每个可建库 ALT 各写一条记录），所以 `C,T` 这样的整体键永远不命中，多 ALT 行原样输出、拿不到任何注释。v1 不把 ALT 拆开逐个查库，也就不存在「一行命中多条记录时字段怎么合并」的问题（re1 的合并规则已全部删除，`Number=1` 的值被拼成 `X=1,2`、未置位的 Flag 被写成 `FLAG=,` 这两类与表头不符的输出随之消失）。需要注释多 ALT 行时，先执行 `bcftools norm -m -any` 拆成每行一个 ALT。`anno` 在结束统计里单列「多 ALT 行数」，大于 0 时在 stderr 给出这条提示（§5.6）。

单行格式化规则（与 `test/annotate/main.go` 在单 ALT 行上的语义一致，已知差异列在本节末尾）：

1. **不改动 INFO 的情况**：以下四类行整行原样输出（行内容不变，行结束符按 §5.1 规范化为 `\n`）——未知 contig 的行（`immkv.ChromID` 返回 `false`，不建键）、多 ALT 行、所有库都未命中的行、命中了但没有生成任何注释字段的行。输出行数始终等于输入行数。
   - 「命中了但没有注释字段」是真实存在的情况：位图全 0 的空记录是合法记录（`docs/v003-format.md` §4.1），按字段投影后也可能没有任何选中字段有值（`projection.go` 的 `appendRecord` 保留完整位图）。所以改写 INFO 的判定条件是「实际生成了至少一个注释字段」，而不是「在至少一个库有命中」；否则会无端去掉原来的 `.` 或留下尾分号。
2. **原有 INFO 列保留**（实际生成了注释字段时才进入这一条）：
   - 原 INFO 列为空串（相邻两个 TAB，`len(info) == 0`）或单个 `.` 时，不输出原 INFO 与前导 `;`，直接写入注释段（`immkv` 建库路径同样把这两种都视为空 INFO；`test/annotate` 对空串会写出前导 `;`，`immkv_anno` 不沿用）；
   - 否则原 INFO 原样保留并追加 `;`，随后写入各库注释段。
   - 数据行少于 8 列（TAB 不足 7 个）按格式错误报错。
3. **跨库拼接顺序**：按 `anno.json` 中 `databases` 的顺序，依次输出生成了注释字段的库段，各字段段以 `;` 连接。
4. **单库内的字段输出**：该行在该库命中一条记录时，按该库选中字段的顺序遍历，只输出这条记录里有值的字段：
   - Flag 字段：记录里有该字段就输出裸键 `key`，没有就不输出；
   - 其余字段：输出 `key=` 加规范化渲染的值（见第 5 条）。
   - 记录里没有的字段不输出，也不补 `.`。
   - 每条命中的库记录对应单个 ALT，所以 `Number=A` 的字段在输出行上恰好一个值、`Number=R`/`G` 的数组长度对应单 ALT 行的等位基因数，都与 §5.2 注入的 `##INFO` 声明一致。
5. **Typed 值规范化渲染**：
   - `TypeInteger`：十进制整数（`strconv.AppendInt`）；
   - `TypeFloat`：`strconv.AppendFloat(..., 'g', -1, 64)`；
   - `TypeString`：原始字节透传；
   - `TypeFlag`：无 payload；
   - 数组字段（`TypeInteger` / `TypeFloat` 且 `Number` 为 `R`/`G`/`.`）：元素逗号拼接，缺失元素与空数组写 `.`。
6. **`NewTrustedRecord` 完整性边界**：
   - `anno` 的格式化 worker 对每条命中记录统一使用 `immkv.NewTrustedRecord(schema, raw)`，全选字段时也不改用 `NewRecord`，与 `test/annotate` 及 `immkv` `v0.0.7` 的实测是同一代码路径（省掉每条记录的全量预校验）。
   - 引擎契约（`record.go` 中 `NewTrustedRecord` 的注释、`immkv/README.md` API 一节）：带字段投影或列存装配的 `GetBatch` 结果已由引擎校验；**全选字段且走记录序**时返回的原始字节未经 typed 校验（`stream.go` 只在选中列数少于 schema 字段数时创建投影），其完整性靠 `Values()` 边读边校验。`anno.json` 里省略 `fields` 就是全选，所以这是最常见的路径。
   - 因此 worker 遍历 `record.Values()` 时**必须遍历到底，严禁提前 `break`**：结尾的「多余字节」检查只在遍历正常结束时执行。
   - **坏记录的处理（用户已拍板）**：`Values()` 检测到结构损坏（payload 截断、长度越界、float 为 NaN/Inf、尾部多余字节这一类）时直接 panic，`anno` 不做 `recover`，进程打印 Go 堆栈后以退出码 `2` 结束；此时本次创建的 `<out>.tmp.<pid>` 不走清理路径，可能残留在磁盘上，需要人工删除。完整遍历 `Values()` 保证的是不静默产出结构上损坏的值；它发现不了仍然能合法解码的损坏值（例如 Float 的 8 个字节或 String 的字节内容被改写），这类完整性只能由构建期校验与运维期巡检保证。
   - `get` 是低频点查路径，使用 `immkv.NewRecord(schema, raw)`，把坏数据作为普通错误返回（退出码 `1`）。

**与 `test/annotate/main.go` 的已知差异**（子任务 4 对账时单列）：

| 场景 | `test/annotate` | `immkv_anno` |
|---|---|---|
| 多 ALT 行（ALT 列含逗号） | 拆开 ALT 逐个查库，命中后按合并规则写入 | 整列 ALT 当一个键，不命中，原样输出 |
| 命中但没有任何注释字段 | 仍改写 INFO（去掉 `.` 或留下尾分号） | 不改 INFO，整行原样输出 |
| INFO 列为空串且有注释字段 | 写出前导 `;` | 不写前导 `;` |

### 5.6 错误处理、原子落盘与退出码

- **退出码**：
  - `0`：执行成功（含 `get` 未命中与 `anno --dry-run` 校验通过）；
  - `1`：运行期错误——文件不存在或不可读、I/O 失败、输入截断（bgzf 缺 EOF 标记块，或读取器报 `io.ErrUnexpectedEOF`/`gzip.ErrChecksum`）、库校验失败（魔数或 manifest 损坏，分片文件缺失，`build_id`、`schema_hash` 不一致，缺 `vcf.immkv.header`）、`-o` 目标不可用（已存在、目录、socket、悬空软链接）、`<out>.tmp.<pid>` 已存在、文件系统不支持硬链接发布、输入 VCF 格式错误（缺 `#CHROM` 行、少于 8 列、坐标乱序、数据行 INFO 键与输出键撞名）、三类输出键冲突、BCF 拒绝、`build` 的输入预检失败或引擎建库失败、`get` 中 `NewRecord` 校验失败等；
  - `2`：命令行参数缺失或非法（含 `get -q` 的 ALT 段带逗号、`--pack-kb` 换算溢出）、`anno.json` 语法或结构校验失败（含重复键、键名大小写不符、`null`、尾随内容）；以及**未捕获的 panic**——`anno` 解码到结构损坏的库记录（见 §5.5 第 6 条），stderr 带 Go 堆栈。
- **输出文件处理**（读完输入表头、开始读数据行之前先判断 `-o` 目标；`--dry-run` 同样执行这项检查，但不写任何内容）。目标只有下面两类可写，其余一律拒绝，目录明确属于拒绝的一类：
  1. **目标不存在**（`os.Lstat(out)` 报不存在）：在同一目录以 `O_WRONLY|O_CREATE|O_EXCL` 创建 `<out>.tmp.<pid>` 写入；全部写完后 `Sync`、`Close`，再用 `os.Link(tmp, out)` 发布，发布成功后删除临时文件。用硬链接而不是 `os.Rename` 发布，是因为 `os.Rename` 会替换已存在的目标——开始时查到「不存在」挡不住另一个 `anno` 在发布前创建了同名文件，两个 `anno` 并行写同一路径时后发布者就会覆盖先发布者；`os.Link` 在目标已存在时原子地失败，正好是「不覆盖」。`os.Link` 失败分两种，都退出码 `1` 并先删除本次的临时文件：目标是「已存在」（提示换输出路径），或是文件系统不支持硬链接（提示换到支持硬链接的目录）。`O_EXCL` 创建临时文件本身失败时（例如上次 panic 残留了同名文件）同样退出码 `1`，但不删除那个文件——它不属于本次运行。
  2. **目标是字符设备或 FIFO**（用 `os.Stat(out)` 跟随软链接后判断，指向 `/dev/null` 的软链接也算）：直接以 `O_WRONLY` 打开写入，不建临时文件、不 `Sync`、不发布；打开后再用返回句柄的 `Stat()` 复核它确实是字符设备或 FIFO，不是就关闭并报错退出 `1`（防检查与打开之间被替换）。`immkv` 冷缓存基准的计时轮正是把输出做成指向 `/dev/null` 的软链接，这条路径必须成立。FIFO 在读端打开之前，`O_WRONLY` 打开会一直阻塞。
  3. **其余一律拒绝**：已存在的普通文件（含指向普通文件的软链接）、目录、socket、块设备、悬空软链接，报错退出 `1`，不覆盖用户已有文件（与 `build -o` 一致，不提供 `--force`）。
  判断目标类型必须用 `os.Stat`（跟随软链接），不能按路径字面量或用 `os.Lstat` 判断：用 `os.Lstat` 时，指向 `/dev/null` 的软链接会被当成「已存在的其他类型」而拒绝，基准的计时轮就没法跑。
- **中断清理与发布时机**：进程订阅 `SIGINT` 与 `SIGTERM`；收到信号或走任意错误路径（含写入失败、bgzf `Close` 失败、`os.Link` 发布失败）时，先关闭并删除本次成功创建的 `<out>.tmp.<pid>` 再退出（被信号中断的退出码为 `130`/`143`）。`<out>` 只在全部数据写完且发布成功之后才出现，所以任何失败都不会留下半截的 `<out>`。未捕获的 panic 不走这条清理路径（见退出码 `2`）。
- **stdout / stderr 分离**：`info` 与 `get` 的结构化结果写 stdout；`build`、`anno`（含 `--dry-run` 摘要）以及所有错误与告警一律写 stderr。`anno` 结束后在 stderr 输出行数、命中率、多 ALT 行数与耗时统计；多 ALT 行数大于 0 时附一行提示：这些行没有被注释，需要注释时先用 `bcftools norm -m -any` 拆分。

---

## 6. 仓库目录规划与 4 步实施路线

### 6.1 目标目录结构（`/home/tian/projects/immkv_anno`）

```text
immkv_anno/
├── LICENSE
├── README.md
├── AGENTS.md
├── .gitignore
├── go.mod
├── go.sum
├── docs/
│   ├── v1-design.md            # 设计原稿（2026-12-03）
│   ├── v1-design-review.md     # 独立审核报告
│   ├── v1-design-re1.md        # 按审核报告修订的版本
│   ├── v1-design-re1-review.md # 复审报告
│   └── v1-design-re2.md        # 本文档（按复审报告修订）
├── cmd/
│   └── immkv_anno/
│       └── main.go             # 子命令分发与退出码处理
└── internal/
    ├── config/
    │   ├── anno.go             # anno.json 解析、严格校验、键名解析
    │   └── anno_test.go
    ├── meta/
    │   ├── meta.go             # 库校验（分片文件齐全、build_id/schema_hash 一致）、ReadSchema 与 vcf.immkv.header 解析、##INFO 改写
    │   └── meta_test.go
    ├── vcfio/
    │   ├── reader.go           # 魔数探测（纯文本 / bgzf / 普通 gzip / BCF 拒绝）、BGZF EOF 标记检查
    │   ├── writer.go           # -O v / -O z + --compress-level、-o 目标判断、临时文件、硬链接发布与中断清理
    │   └── vcfio_test.go
    ├── anno/
    │   ├── engine.go           # 多库流式三级流水线、批切窗与在途窗口预算、多库 GetBatch、冲突检查
    │   ├── format.go           # fmtScratch、NewTrustedRecord 渲染、单行注释拼接
    │   ├── query.go            # get 单点/前缀多库点查与归并
    │   └── anno_test.go
    └── cmd/
        ├── build.go            # build 子命令
        ├── anno.go             # anno 子命令（含 --dry-run）
        ├── info.go             # info 子命令（文本 + --json）
        ├── get.go              # get 子命令（文本 + --json）
        └── cmd_test.go         # 端到端集成测试
```

### 6.2 四步顺序实施子任务与验收标准

后续开工时按以下 4 个子任务顺序推进，每完成一项独立验证后向用户汇报再进入下一项：

#### 子任务 1：仓骨架、配置层与库元数据层
- **交付**：`go.mod`（开发期 `replace` 指向 `../immkv`）、`.gitignore`、`cmd/immkv_anno/main.go` 入口骨架、`internal/config`、`internal/meta` 及单元测试。
- **验收**：
  - 默认与 `CGO_ENABLED=0` 均通过 `go build ./...` 和 `go test ./...`；
  - 单测覆盖 `anno.json` 未知键、重复键、键名大小写不符、`null`、尾随内容均被拒绝，空 `databases`、`prefix` + `aliases` 优先级、非法字段名、`prefix` 首尾下划线拒绝、`aliases` 目标名为 `.` 拒绝、单库/跨库键碰撞；库校验覆盖分片缺 `.col`/`.manifest`、缺 `vcf.immkv.header`、`vcf.immkv.header` 与 schema 字段不一致、多 shard `schema_hash`/`build_id` 不一致均拒跑；`##INFO` 行的 `Description` 里含 `,ID=` 时只改真正的 `ID` 属性。

#### 子任务 2：`build`、`info`、`get` 三个基础子命令
- **交付**：`internal/cmd/build.go`、`info.go`、`get.go`、`internal/anno/query.go` 及单元测试。
- **验收**：
  - `build` 验证单文件多染色体、多文件可建库行跨染色体报错、多文件按体积降序调度、被引擎跳过的行不入库、`-o` 已存在拒跑、失败后 `-o` 被清理、`-f` 逗号筛选、`--pack-kb`（`0` / `-1` / 正整数 / `<-1` 报错 / 换算溢出报错）、落盘无前缀、BCF、非 bgzip gzip、后缀与内容不匹配、截断的 BGZF（缺块体的末块、缺 EOF 标记块）输入被明确报错且不留产物；
  - `info` 验证人可读三段与 `--json` 一致性；
  - `get` 验证 `chr:pos:ref:alt` 精确点查、`chr:pos` 前缀查（含键解码与重复键取第一条）、多库按 `anno.json` 归并、`--json`、未命中 stderr `no hit` 且退出码 `0`；混入另一次构建的分片报错、整条染色体分片缺失按未命中、已有分片缺文件报错、`get` 下单库内或跨库输出键撞名报错、`-q` 的 ALT 段带逗号报参数错误。

#### 子任务 3：`anno` 多库流式注释核心
- **交付**：`internal/vcfio`、`internal/anno/engine.go`、`internal/anno/format.go`、`internal/cmd/anno.go` 及单元测试。
- **验收**：
  - 验证 `-c`/`-i`/`-o`/`-O` 任一缺失或传 `-` 即报退出码 `2`，`-O v` 传 `--compress-level` 报错；
  - 验证纯文本、bgzf、普通 gzip 输入自动识别，未压缩与压缩态 BCF 都被明确拒绝，gzip 头被 `Peek` 预读后解压仍能读到完整首行；
  - 验证截断输入：合法 bgzf 前缀后接「块头完整、块体缺失」的末块，以及缺少 EOF 标记块的文件，都报退出码 `1` 且不发布输出；截断的普通 gzip 同样退出码 `1`；
  - 验证 `--dry-run` 校验头冲突与 `-o` 目标且不创建输出文件；
  - 验证输入缺 `#CHROM` 行、少于 8 列的行、空 INFO 与 `.` INFO 的处理，`\r\n` 输入的输出为 `\n`；
  - 验证 `-o` 的各项目标：不存在的路径走临时文件加 `os.Link` 发布；两个 `anno` 并发写同一路径时后发布者报错退出 `1` 且先发布者的文件未被改动；`/dev/null` 与指向它的软链接直接写入，软链接不被替换；已存在的普通文件、悬空软链接、目录、socket 被拒绝；`<out>.tmp.<pid>` 已存在时报错且该文件未被删除；写入失败与 bgzf `Close` 失败时不发布输出、删除本次临时文件；
  - 验证 `SIGINT`/`SIGTERM` 中断后不残留本次创建的 `<out>.tmp.<pid>`；
  - 验证单库与多库输出顺序、`##INFO` 声明注入与三类键冲突硬拒绝；数据行 INFO 里出现表头未声明的同名键时报错并带行号，`--dry-run` 不检查数据行；
  - 验证单 ALT 命中行只输出记录里有值的字段、Flag 仅在置位时输出裸键；多 ALT 行原样输出并计入统计；命中但无注释字段的行、未知 contig 行原样输出；输入乱序由 `anno` 报错且 `errors.Is(err, immkv.ErrUnsorted)`；`-O v`/`-O z` 与 `--compress-level` 写出，`-O z` 的输出以 BGZF EOF 标记块结尾；
  - 验证超过 4096 行的同坐标组在 16384 行处被切开且输出逐字节正确；在途窗口数（已提交未写出）不超过 `2t + 2`；
  - 验证全选字段库走记录序时，解码到人为造成结构损坏的记录会 panic 且退出码 `2`。

#### 子任务 4：端到端对账测试与仓库文档
- **交付**：`internal/cmd/cmd_test.go` 端到端回归套件、`/home/tian/projects/immkv_anno/README.md` 与 `AGENTS.md`。
- **验收**：
  - 在真实或合成 VCF 上将 `immkv_anno anno`（单库）与 `/home/tian/projects/immkv/test/annotate` 的数据行逐行逐字段对账（按校验器口径 0 差异）；对账用的查询 VCF 须已拆分（每行单 ALT），§5.5 末尾列出的三类已知差异（多 ALT 行、命中但无注释字段的行、空 INFO 列）在对账时单列；
  - 默认与 `CGO_ENABLED=0` 双环境全量 `go build ./...` / `go test ./...` 通过；
  - 文档完整覆盖安装、四个子命令用法、`anno.json` 示例与 `immkv` 兼容矩阵。
