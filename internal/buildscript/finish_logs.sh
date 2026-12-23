# post_build: 남은 로그와 끝 표시를 보내게 하고(최대 10초) 로그 폴더를 지운다. 실패해도 빌드 결과에 영향이 없다.
# 로그가 다 가지 못했으면 그 까닭만 LIFTOFF_LOG_HELPER_FAILURE로 내보낸다. build 단계가 이미 정했으면 그대로 둔다.
liftoff_log_cut=$(
    set +e
    log_dir=$(cat "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null)
    [[ -n "$log_dir" && -d "$log_dir" ]] || exit 0
    cut=""
    if [[ -x "$log_dir/helper" ]]; then
        if [[ -S "$log_dir/s.halted" ]]; then
            # 빌드 스크립트가 로그를 끊었다. 끝 표시 없이 남은 조각만 보낸다.
            timeout -k 1s 14s "$log_dir/helper" flush --socket "$log_dir/s.halted" > /dev/null 2>&1
            cut=log_halted
        elif [[ -S "$log_dir/s" ]]; then
            cut=$(timeout -k 1s 14s "$log_dir/helper" flush --socket "$log_dir/s" 2>/dev/null) || cut=serve_unresponsive
        else
            # pre_build가 전송 프로세스를 띄우지 못했다.
            cut=serve_missing
        fi
        [[ -n "$cut" || ! -e "$log_dir/token-missing" ]] || cut=token_missing
    fi
    rm -rf -- "$log_dir" "${TMPDIR:-/tmp}/liftoff-build-log"
    printf '%s' "$cut"
) || true
if [[ -z "${LIFTOFF_LOG_HELPER_FAILURE:-}" && -n "$liftoff_log_cut" ]]; then
    export LIFTOFF_LOG_HELPER_FAILURE="$liftoff_log_cut"
fi
unset liftoff_log_cut
