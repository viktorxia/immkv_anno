# immkv_anno

基于 [immkv](https://github.com/viktorxia/immkv) 的注释（annotation）项目。immkv 是构建一次、不可变、排序 KV 存储引擎。

## 快速开始

运行 `./build.sh` 后，可在 `bin/immkv_anno` 找到程序。以下示例从 VCF 建库，检查库信息，然后查询和注释：

```sh
bin/immkv_anno build -o reference.lib -f AF,AN reference.vcf.gz
bin/immkv_anno info --json reference.lib
```

示例中的 `reference.vcf.gz` 须为 BGZF。查询 VCF 和参考库须使用同一参考组装和一致的等位基因表示。`anno.json` 示例：

```json
{"databases":[{"path":"reference.lib","prefix":"ref","fields":["AF","AN"]}]}
```

```sh
bin/immkv_anno get -c anno.json -q chr1:1000 --json
bin/immkv_anno anno -c anno.json -i query.vcf.gz -o annotated.vcf.gz -O z -t 4 --dry-run
bin/immkv_anno anno -c anno.json -i query.vcf.gz -o annotated.vcf.gz -O z -t 4
```

查询坐标须按染色体自然顺序和位置排序。多 ALT 查询行原样输出，如需注释请先拆成单 ALT。`-O v` 输出纯文本，`-O z` 输出 BGZF；已有普通文件不会被覆盖。完整行为见 [v1 设计文档](docs/v1-design-re3.md)。

## 许可证

本项目采用 [PolyForm Noncommercial License 1.0.0](LICENSE)，详见 `LICENSE`。

Copyright (c) 2026 Tian Xia.
