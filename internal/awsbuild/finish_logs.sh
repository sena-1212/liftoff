# post_build 명령: build 단계가 남긴 로그 폴더에서 저장된 위치부터 남은 줄과 끝 표시를 직접 보낸다(최대 약 10초).
# build 단계의 배경 전송기가 살아 있는지에 기대지 않는다. 이 단계의 시간은 빌드 사용량에서 빼고(buildTiming), 무엇이
# 실패해도 빌드 결과에 영향이 없다. build 단계와 같은 셸에서 돌 수도 있어 subshell에서 한다.
(
    set +e
    log_dir=$(cat "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null)
    [[ -n "$log_dir" && -d "$log_dir" ]] || exit 0
    log_deadline=$(( SECONDS + 8 ))
    log_send
    read -r _ _ seq sent_stage _ < "$log_dir/state"
    log_deadline=$(( SECONDS + 2 ))
    log_post "$sent_stage" "$seq" 1 /dev/null
    rm -rf -- "$log_dir" "${TMPDIR:-/tmp}/liftoff-build-log"
) || true
