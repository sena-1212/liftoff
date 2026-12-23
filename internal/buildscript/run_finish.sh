# post_build: 처리기에 든 finish 스크립트를 실행하고 폴더를 지운다. 실패해도 빌드 결과에 영향이 없다.
liftoff_dir=$(cat -- "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null) || liftoff_dir=""
if liftoff_script=$("$liftoff_dir/helper" script finish 2>/dev/null); then
    eval "$liftoff_script"
fi
[[ -z "$liftoff_dir" ]] || rm -rf -- "$liftoff_dir" "${TMPDIR:-/tmp}/liftoff-build-log" || true
