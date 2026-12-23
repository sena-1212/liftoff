# post_build: 전송 프로세스가 남은 로그와 끝 표시를 보내게 하고(최대 10초) 로그 폴더를 지운다. 이 단계는 빌드 사용량 구간
# 밖이고(buildTiming), 무엇이 실패해도 빌드 결과에 영향이 없다. build 단계와 같은 셸일 수도 있어 subshell에서 한다.
# 전송 프로세스가 멈춰 있었다면 다시 돌 때 소켓이 없는 것을 보고 끝 표시 없이 남은 조각을 보낸 뒤 끝난다.
# 로그가 서버에 다 가지 못했으면(토큰을 받지 못함, 전송 프로세스가 없거나 죽었거나 멈춤, 로그를 끊음, 줄을 버림, 보내지 못함) 분류 단어만
# LIFTOFF_LOG_HELPER_FAILURE로 내보내 서버가 경고를 남기게 한다. build 단계가 이미 정했으면 그대로 둔다. 출력은 내보내지 않는다.
liftoff_log_cut=$(
    set +e
    log_dir=$(cat "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null)
    [[ -n "$log_dir" && -d "$log_dir" ]] || exit 0
    cut=""
    if [[ -x "$log_dir/helper" ]]; then
        if [[ -S "$log_dir/s.halted" ]]; then
            # 빌드 스크립트가 로그를 끊었다. 끝 표시 없이 남은 조각만 보낸다(전송 프로세스는 이미 끝났을 수 있다).
            timeout -k 1s 14s "$log_dir/helper" flush --socket "$log_dir/s.halted" > /dev/null 2>&1
            cut=log_halted
        elif [[ -S "$log_dir/s" ]]; then
            cut=$(timeout -k 1s 14s "$log_dir/helper" flush --socket "$log_dir/s" 2>/dev/null) || cut=serve_unresponsive
        else
            # pre_build가 전송 프로세스를 띄우지 못했다(소켓을 지움).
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
