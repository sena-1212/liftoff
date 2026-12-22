# post_build 명령: build 단계가 받은 로그 처리기로 남은 로그와 끝 표시를 보내고(최대 약 10초) 로그 폴더를 지운다.
# build 단계와 다른 셸이어도 되게 상태는 로그 폴더에서 읽는다. 이 단계의 시간은 빌드 사용량에서 빼고(buildTiming),
# 무엇이 실패해도 빌드 결과에 영향이 없다. build 단계와 같은 셸일 수도 있어 subshell에서 한다.
(
    set +e
    log_dir=$(cat "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null)
    [[ -n "$log_dir" && -d "$log_dir" ]] || exit 0
    [[ ! -x "$log_dir/helper" ]] || timeout -k 1s 15s "$log_dir/helper" flush --dir "$log_dir" > /dev/null 2>&1
    rm -rf -- "$log_dir" "${TMPDIR:-/tmp}/liftoff-build-log"
) || true
