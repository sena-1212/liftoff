# post_build: 전송 프로세스가 남은 로그와 끝 표시를 보내게 하고(최대 10초) 로그 폴더를 지운다. 이 단계는 빌드 사용량 구간
# 밖이고(buildTiming), 무엇이 실패해도 빌드 결과에 영향이 없다. build 단계와 같은 셸일 수도 있어 subshell에서 한다.
# 전송 프로세스가 멈춰 있었다면 다시 돌 때 소켓이 없는 것을 보고 끝 표시 없이 남은 조각을 보낸 뒤 끝난다.
(
    set +e
    log_dir=$(cat "${TMPDIR:-/tmp}/liftoff-build-log" 2>/dev/null)
    [[ -n "$log_dir" && -d "$log_dir" ]] || exit 0
    # 빌드 스크립트가 로그를 끊었으면(s.halted) 끝 표시 없이 남은 조각만 보낸다.
    for socket in "$log_dir/s" "$log_dir/s.halted"; do
        if [[ -x "$log_dir/helper" && -S "$socket" ]]; then
            timeout -k 1s 14s "$log_dir/helper" flush --socket "$socket" > /dev/null 2>&1
            break
        fi
    done
    rm -rf -- "$log_dir" "${TMPDIR:-/tmp}/liftoff-build-log"
) || true
