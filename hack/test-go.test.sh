#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp/bin"
export PATH="$tmp/bin:$PATH"
export TEST_LOG_DIR="$tmp"
export KONTORA_DAEMON_SHARDS=4

cat > "$tmp/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
    'list ./internal/daemon')
        echo 'example.com/project/internal/daemon'
        ;;
    'list ./...')
        printf '%s\n' example.com/project/cmd example.com/project/internal/daemon example.com/project/internal/web
        ;;
    'test -timeout 10m'*' -list ^(Test|Example|Fuzz) example.com/project/internal/daemon')
        if [[ ${DISCOVERY_FAILURE:-} ]]; then
            exit 27
        fi
        if [[ ! ${EMPTY_LIST:-} ]]; then
            printf '%s\n' TestFoo TestFoobar ExampleFoo FuzzFoo TestLast TestEnd
        fi
        printf 'ok\texample.com/project/internal/daemon\t0.01s\n'
        ;;
    'test -timeout 10m'*)
        printf '%s\n' "$*" > "$TEST_LOG_DIR/call-$$"
        if [[ ${FAIL_DAEMON:-} && $* == *'^(ExampleFoo)$'* ]]; then
            exit 13
        fi
        if [[ ${FAIL_OTHER:-} && $* == *'example.com/project/cmd example.com/project/internal/web' ]]; then
            exit 17
        fi
        ;;
    *)
        echo "unexpected go invocation: $*" >&2
        exit 99
        ;;
esac
GO
chmod +x "$tmp/bin/go"

status=0
./hack/test-go.sh -race || status=$?
[[ $status == 0 ]]
LC_ALL=C sort "$tmp"/call-* > "$tmp/actual"
diff -u - "$tmp/actual" <<'EXPECTED'
test -timeout 10m -race -run ^(ExampleFoo)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(FuzzFoo)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestFoobar|TestEnd)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestFoo|TestLast)$ example.com/project/internal/daemon
test -timeout 10m -race example.com/project/cmd example.com/project/internal/web
EXPECTED

shopt -s nullglob
rm -f -- "$tmp"/call-*
for group in daemon-a daemon-b other; do
    ./hack/test-go.sh -race "$group"
done
LC_ALL=C sort "$tmp"/call-* > "$tmp/ci"
diff -u - "$tmp/ci" <<'EXPECTED'
test -timeout 10m -race -run ^(ExampleFoo)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(FuzzFoo)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestEnd)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestFoo)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestFoobar)$ example.com/project/internal/daemon
test -timeout 10m -race -run ^(TestLast)$ example.com/project/internal/daemon
test -timeout 10m -race example.com/project/cmd example.com/project/internal/web
EXPECTED

rm -f -- "$tmp"/call-*
KONTORA_DAEMON_SHARDS=8 ./hack/test-go.sh -race
LC_ALL=C sort "$tmp"/call-* > "$tmp/local"
diff -u "$tmp/ci" "$tmp/local"

for failure in FAIL_DAEMON:13:5 FAIL_OTHER:17:5 DISCOVERY_FAILURE:27:0 EMPTY_LIST:1:0; do
    IFS=: read -r mode want_status want_calls <<< "$failure"
    rm -f -- "$tmp"/call-*
    status=0
    env "$mode=1" ./hack/test-go.sh > "$tmp/out" 2>&1 || status=$?
    calls=("$tmp"/call-*)
    if [[ $status != "$want_status" || ${#calls[@]} != "$want_calls" ]]; then
        echo "$mode: expected status $want_status and $want_calls test commands, got $status and ${#calls[@]}" >&2
        exit 1
    fi
done
grep -Fxq 'No daemon tests found' "$tmp/out"

for invalid in 0 17 abc; do
    status=0
    KONTORA_DAEMON_SHARDS=$invalid ./hack/test-go.sh > "$tmp/out" 2>&1 || status=$?
    [[ $status == 2 ]]
done
