#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

flags=(-timeout 10m)
if [[ ${1:-} == -race ]]; then
    flags+=(-race)
    shift
fi
if (( $# != 0 )); then
    echo 'Usage: hack/test-go.sh [-race]' >&2
    exit 2
fi

daemon=$(go list ./internal/daemon)
packages=$(go list ./...)
listed=$(go test "${flags[@]}" -list '^(Test|Example|Fuzz)' "$daemon")

# Separate processes let daemon tests set environment variables without racing.
patterns=()
count=0
while IFS= read -r name; do
    case $name in
        Test*|Example*|Fuzz*)
            shard=$((count % 4))
            patterns[shard]=${patterns[shard]:+${patterns[shard]}|}$name
            count=$((count + 1))
            ;;
    esac
done <<< "$listed"
if (( count == 0 )); then
    echo 'No daemon tests found' >&2
    exit 1
fi

other=()
while IFS= read -r pkg; do
    if [[ -n $pkg && $pkg != "$daemon" ]]; then
        other+=("$pkg")
    fi
done <<< "$packages"

pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true; wait; exit 130' INT
trap 'kill "${pids[@]}" 2>/dev/null || true; wait; exit 143' TERM
for pattern in "${patterns[@]}"; do
    go test "${flags[@]}" -run "^($pattern)$" "$daemon" &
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
