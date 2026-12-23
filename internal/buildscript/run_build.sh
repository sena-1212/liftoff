# build: 처리기에 든 build 스크립트를 이 셸에서 실행한다. 처리기가 없으면 소스를 받기 전에 실패로 끝낸다.
liftoff_dir=$(cat -- "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null) || liftoff_dir=""
if liftoff_script=$("$liftoff_dir/helper" script build 2>/dev/null) && [[ -n "$liftoff_script" ]]; then
    eval "$liftoff_script"
else
    LIFTOFF_LOG_HELPER_FAILURE=$(cat -- "$liftoff_dir/failure" 2>/dev/null) || LIFTOFF_LOG_HELPER_FAILURE=not_prepared
    LIFTOFF_FAILURE=$(printf '%s' "could not prepare the build helper" | base64 -w 0)
    export LIFTOFF_LOG_HELPER_FAILURE LIFTOFF_FAILURE LIFTOFF_RESULT=failed
fi
