#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

flags=(-timeout 10m)
if [[ ${1:-} == -race ]]; then
    flags+=(-race)
    shift
fi
group=${1:-all}
if (( $# > 1 )) || [[ ! $group =~ ^(all|daemon-a|daemon-b|other)$ ]]; then
    echo 'Usage: hack/test-go.sh [-race] [all|daemon-a|daemon-b|other]' >&2
    exit 2
fi

# CI divides eight processes between two runners, regardless of their CPU counts.
shards=8
if [[ $group == all ]]; then
    cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)
    if (( cpus < 8 )); then shards=4; fi
    shards=${KONTORA_DAEMON_SHARDS:-$shards}
    if [[ ! $shards =~ ^([1-9]|1[0-6])$ ]]; then
        echo 'KONTORA_DAEMON_SHARDS must be between 1 and 16' >&2
        exit 2
    fi
fi

daemon=$(go list ./internal/daemon)

other=()
if [[ $group == all || $group == other ]]; then
    packages=$(go list ./...)
    while IFS= read -r pkg; do
        if [[ -n $pkg && $pkg != "$daemon" ]]; then
            other+=("$pkg")
        fi
    done <<< "$packages"
    if [[ $group == other ]]; then
        exec go test "${flags[@]}" "${other[@]}"
    fi
fi

listed=$(go test "${flags[@]}" -list '^(Test|Example|Fuzz)' "$daemon")

# Separate processes let daemon tests set environment variables without racing.
patterns=()
count=0
while IFS= read -r name; do
    case $name in
        Test*|Example*|Fuzz*)
            shard=$((count % shards))
            patterns[shard]=${patterns[shard]:+${patterns[shard]}|}$name
            count=$((count + 1))
            ;;
    esac
done <<< "$listed"
if (( count == 0 )); then
    echo 'No daemon tests found' >&2
    exit 1
fi

pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true; wait; exit 130' INT
trap 'kill "${pids[@]}" 2>/dev/null || true; wait; exit 143' TERM
for shard in "${!patterns[@]}"; do
    if [[ $group == daemon-a && $shard -ge 4 || $group == daemon-b && $shard -lt 4 ]]; then
        continue
    fi
    go test "${flags[@]}" -run "^(${patterns[shard]})$" "$daemon" &
    pids+=("$!")
done
if (( ${#other[@]} )); then
    go test "${flags[@]}" "${other[@]}" &
    pids+=("$!")
fi

status=0
for pid in "${pids[@]}"; do
    wait "$pid" || status=$?
done
exit "$status"
