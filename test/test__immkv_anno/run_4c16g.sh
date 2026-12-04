#!/usr/bin/env bash
set -e
umask 022

# -------------------------------------------------------------------------------------------------
# 在任何目录启动，都从脚本旁边读取四份 JSON 配置。
cd "$(dirname "$0")"
[[ $EUID == 0 ]] || { echo '请用 sudo bash run_4c16g.sh 启动。' >&2; exit 1; }

# -------------------------------------------------------------------------------------------------
ssd_dir=/home/tian/immkv_test_nvme/test__immkv_anno__4c16g__gnomad_genomes/
hdd_dir=/mnt/data6t/tian/immkv_test_hdd/test__immkv_anno__4c16g__gnomad_genomes/
immkv_anno=${ssd_dir}/preparation/immkv_anno

ssd_result_dir=${ssd_dir}/results
hdd_result_dir=${hdd_dir}/results

ssd_input=/home/tian/immkv_test_nvme/test/17_fields/query/hg001.decomp.vcf.gz
hdd_input=/mnt/data6t/tian/immkv_test_hdd/test/17_fields/query/hg001.decomp.vcf.gz

test_name_ssd=test__immkv_anno__4c16g__ssd__na12878-gnomad_genomes
test_name_hdd=test__immkv_anno__4c16g__hdd__na12878-gnomad_genomes

systemd_run=(systemd-run --wait --pipe -p MemoryMax=16G -p MemorySwapMax=0 --setenv=LC_ALL=C --setenv=GOMAXPROCS=4 taskset -c 0-3 /usr/bin/time -v)
cold_start() { sync && echo 3 > /proc/sys/vm/drop_caches && date -Is; }

# -------------------------------------------------------------------------------------------------
sha256sum --check --quiet "${ssd_dir}/preparation/inputs.sha256"

# 两次测试不能同时清缓存或写结果。
exec 9> "${ssd_dir}/run.lock"
flock -n 9 || { echo '已有测试在运行。' >&2; exit 1; }

# -------------------------------------------------------------------------------------------------
# 只清理本次要写的目录，保留 results 下的其他文件。
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-17_fields__r1"
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-17_fields__r2"
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-17_fields__r3"
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-all_fields__r1"
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-all_fields__r2"
rm -rf --one-file-system -- "$ssd_result_dir/${test_name_ssd}-all_fields__r3"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-17_fields__r1"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-17_fields__r2"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-17_fields__r3"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-all_fields__r1"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-all_fields__r2"
rm -rf --one-file-system -- "$hdd_result_dir/${test_name_hdd}-all_fields__r3"
mkdir -p "$ssd_result_dir" "$hdd_result_dir"
echo "SSD 结果：$ssd_result_dir"
echo "HDD 结果：$hdd_result_dir"

# -------------------------------------------------------------------------------------------------
# dry-run
"$immkv_anno" anno -c ssd-17.json  -i "$ssd_input" -o /dev/null -O z -t 4 --dry-run
"$immkv_anno" anno -c ssd-all.json -i "$ssd_input" -o /dev/null -O z -t 4 --dry-run
"$immkv_anno" anno -c hdd-17.json  -i "$hdd_input" -o /dev/null -O z -t 4 --dry-run
"$immkv_anno" anno -c hdd-all.json -i "$hdd_input" -o /dev/null -O z -t 4 --dry-run

# -------------------------------------------------------------------------------------------------
# 每轮先等磁盘写完，再清整机缓存。计时只计注释、压缩和写成品的时间。
# systemd 限制内存为 16 GiB，禁用交换空间；taskset 限定 CPU 0–3。

mkdir "$ssd_result_dir/${test_name_ssd}-17_fields__r1"
mkdir "$ssd_result_dir/${test_name_ssd}-17_fields__r2"
mkdir "$ssd_result_dir/${test_name_ssd}-17_fields__r3"
mkdir "$ssd_result_dir/${test_name_ssd}-all_fields__r1"
mkdir "$ssd_result_dir/${test_name_ssd}-all_fields__r2"
mkdir "$ssd_result_dir/${test_name_ssd}-all_fields__r3"
mkdir "$hdd_result_dir/${test_name_hdd}-17_fields__r1"
mkdir "$hdd_result_dir/${test_name_hdd}-17_fields__r2"
mkdir "$hdd_result_dir/${test_name_hdd}-17_fields__r3"
mkdir "$hdd_result_dir/${test_name_hdd}-all_fields__r1"
mkdir "$hdd_result_dir/${test_name_hdd}-all_fields__r2"
mkdir "$hdd_result_dir/${test_name_hdd}-all_fields__r3"

cold_start > "$ssd_result_dir/${test_name_ssd}-17_fields__r1/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-17.json"  -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-17_fields__r1/annotated.vcf.gz"  </dev/null >> "$ssd_result_dir/${test_name_ssd}-17_fields__r1/run.log"  2>&1 || exit 1
cold_start > "$ssd_result_dir/${test_name_ssd}-17_fields__r2/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-17.json"  -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-17_fields__r2/annotated.vcf.gz"  </dev/null >> "$ssd_result_dir/${test_name_ssd}-17_fields__r2/run.log"  2>&1 || exit 1
cold_start > "$ssd_result_dir/${test_name_ssd}-17_fields__r3/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-17.json"  -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-17_fields__r3/annotated.vcf.gz"  </dev/null >> "$ssd_result_dir/${test_name_ssd}-17_fields__r3/run.log"  2>&1 || exit 1
cold_start > "$ssd_result_dir/${test_name_ssd}-all_fields__r1/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-all.json" -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-all_fields__r1/annotated.vcf.gz" </dev/null >> "$ssd_result_dir/${test_name_ssd}-all_fields__r1/run.log" 2>&1 || exit 1
cold_start > "$ssd_result_dir/${test_name_ssd}-all_fields__r2/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-all.json" -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-all_fields__r2/annotated.vcf.gz" </dev/null >> "$ssd_result_dir/${test_name_ssd}-all_fields__r2/run.log" 2>&1 || exit 1
cold_start > "$ssd_result_dir/${test_name_ssd}-all_fields__r3/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/ssd-all.json" -i "$ssd_input" -O z --compress-level 1 -t 4 -o "$ssd_result_dir/${test_name_ssd}-all_fields__r3/annotated.vcf.gz" </dev/null >> "$ssd_result_dir/${test_name_ssd}-all_fields__r3/run.log" 2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-17_fields__r1/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-17.json"  -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-17_fields__r1/annotated.vcf.gz"  </dev/null >> "$hdd_result_dir/${test_name_hdd}-17_fields__r1/run.log"  2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-17_fields__r2/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-17.json"  -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-17_fields__r2/annotated.vcf.gz"  </dev/null >> "$hdd_result_dir/${test_name_hdd}-17_fields__r2/run.log"  2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-17_fields__r3/run.log"  && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-17.json"  -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-17_fields__r3/annotated.vcf.gz"  </dev/null >> "$hdd_result_dir/${test_name_hdd}-17_fields__r3/run.log"  2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-all_fields__r1/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-all.json" -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-all_fields__r1/annotated.vcf.gz" </dev/null >> "$hdd_result_dir/${test_name_hdd}-all_fields__r1/run.log" 2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-all_fields__r2/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-all.json" -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-all_fields__r2/annotated.vcf.gz" </dev/null >> "$hdd_result_dir/${test_name_hdd}-all_fields__r2/run.log" 2>&1 || exit 1
cold_start > "$hdd_result_dir/${test_name_hdd}-all_fields__r3/run.log" && "${systemd_run[@]}" "$immkv_anno" anno -c "$PWD/hdd-all.json" -i "$hdd_input" -O z --compress-level 1 -t 4 -o "$hdd_result_dir/${test_name_hdd}-all_fields__r3/annotated.vcf.gz" </dev/null >> "$hdd_result_dir/${test_name_hdd}-all_fields__r3/run.log" 2>&1 || exit 1

echo '12 轮测试完成。'
