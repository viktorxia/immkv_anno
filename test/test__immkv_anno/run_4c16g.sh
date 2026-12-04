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
immkv_anno=$PWD/../../bin/immkv_anno-4c16g-timing

ssd_result_dir=${ssd_dir}/results
hdd_result_dir=${hdd_dir}/results

ssd_input=/home/tian/immkv_test_nvme/test/17_fields/query/hg001.decomp.vcf.gz
hdd_input=/mnt/data6t/tian/immkv_test_hdd/test/17_fields/query/hg001.decomp.vcf.gz

test_name_ssd=test__immkv_anno__4c16g__ssd__na12878-gnomad_genomes
test_name_hdd=test__immkv_anno__4c16g__hdd__na12878-gnomad_genomes

systemd_run=(systemd-run --wait --pipe -p MemoryMax=16G -p MemorySwapMax=0 --setenv=LC_ALL=C --setenv=GOMAXPROCS=4 taskset -c 0-3 /usr/bin/time -v)
cold_start() { sync && echo 3 > /proc/sys/vm/drop_caches && date -Is; }

# -------------------------------------------------------------------------------------------------
command -v iostat stdbuf >/dev/null
ssd_device=$(findmnt -n -o SOURCE --target "$ssd_dir")
hdd_device=$(findmnt -n -o SOURCE --target "$hdd_dir")
ssd_disk=$(lsblk -ndo PKNAME "$ssd_device")
hdd_disk=$(lsblk -ndo PKNAME "$hdd_device")
ssd_disk=${ssd_disk:-${ssd_device##*/}}
hdd_disk=${hdd_disk:-${hdd_device##*/}}

# 两次测试不能同时清缓存或写结果。
exec 9> "${ssd_dir}/run.lock"
flock -n 9 || { echo '已有测试在运行。' >&2; exit 1; }

# -------------------------------------------------------------------------------------------------
# 同一批次在两块盘上使用相同的目录名。
batch=timing-$(date +%Y%m%dT%H%M%S)-$$
ssd_result_dir=$ssd_result_dir/$batch
hdd_result_dir=$hdd_result_dir/$batch
mkdir -p "$ssd_result_dir" "$hdd_result_dir"
echo "SSD 结果：$ssd_result_dir"
echo "HDD 结果：$hdd_result_dir"

# -------------------------------------------------------------------------------------------------
# dry-run
"$immkv_anno" anno -c ssd-17.json  -i "$ssd_input" -o /dev/null -O z -t 4 --timing --dry-run
"$immkv_anno" anno -c ssd-all.json -i "$ssd_input" -o /dev/null -O z -t 4 --timing --dry-run
"$immkv_anno" anno -c hdd-17.json  -i "$hdd_input" -o /dev/null -O z -t 4 --timing --dry-run
"$immkv_anno" anno -c hdd-all.json -i "$hdd_input" -o /dev/null -O z -t 4 --timing --dry-run

# -------------------------------------------------------------------------------------------------
# 每轮先等磁盘写完，再清整机缓存。计时只计注释、压缩和写成品的时间。
# systemd 限制内存为 16 GiB，禁用交换空间；taskset 限定 CPU 0–3。

monitor_pid=
unit=
stop_monitor() {
    if [[ -n $monitor_pid ]]; then
        kill "$monitor_pid" 2>/dev/null || true
        wait "$monitor_pid" 2>/dev/null || true
        monitor_pid=
    fi
}
cleanup() {
    if [[ -n $unit ]]; then systemctl stop "$unit" 2>/dev/null || true; fi
    stop_monitor
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

run_round() {
    local config=$1 input=$2 disk=$3 round_dir=$4 log=$4/run.log
    echo "${round_dir##*/}"
    mkdir "$round_dir"
    cold_start > "$log" 2>&1
    LC_ALL=C S_TIME_FORMAT=ISO stdbuf -oL iostat -dxy -t "$disk" 1 >> "$log" 2>&1 9>&- &
    monitor_pid=$!
    unit=immkv-anno-$batch-$config-${round_dir##*__}.service
    "${systemd_run[0]}" --unit="$unit" "${systemd_run[@]:1}" "$immkv_anno" anno -c "$PWD/$config" -i "$input" -O z --compress-level 1 -t 4 --timing -o "$round_dir/annotated.vcf.gz" </dev/null >> "$log" 2>&1 9>&- &
    wait "$!"
    unit=
    stop_monitor
    stat -c 'output_bytes=%s' "$round_dir/annotated.vcf.gz" >> "$log"
}

# -------------------------------------------------------------------------------------------------
# SSD：17 字段
run_round ssd-17.json  "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-17_fields__r1"
run_round ssd-17.json  "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-17_fields__r2"
run_round ssd-17.json  "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-17_fields__r3"

# SSD：全字段
run_round ssd-all.json "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-all_fields__r1"
run_round ssd-all.json "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-all_fields__r2"
run_round ssd-all.json "$ssd_input" "$ssd_disk" "$ssd_result_dir/${test_name_ssd}-all_fields__r3"

# HDD：17 字段
run_round hdd-17.json  "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-17_fields__r1"
run_round hdd-17.json  "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-17_fields__r2"
run_round hdd-17.json  "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-17_fields__r3"

# HDD：全字段
run_round hdd-all.json "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-all_fields__r1"
run_round hdd-all.json "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-all_fields__r2"
run_round hdd-all.json "$hdd_input" "$hdd_disk" "$hdd_result_dir/${test_name_hdd}-all_fields__r3"

echo '12 轮测试完成。'
